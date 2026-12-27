package segment

import (
	"encoding/binary"
	"errors"
	"io"
	"os"

	"github.com/klauspost/compress/zstd"
)

// frameSize is how much of a segment one zstd frame holds. A read decompresses at most this much
// before the record it is after.
const frameSize = 1 << 20

// The seek table that ends a compressed segment, in zstd's seekable format: a skippable frame,
// which decoders pass over, that holds the two sizes of each frame and then a footer of the
// frame count, a zero byte and a magic number. Every number is a little-endian uint32.
const (
	tableMagic      = 0x184D2A5E
	footerMagic     = 0x8F92EAB1
	tableHeaderSize = 8
	tableEntrySize  = 8
	tableFooterSize = 9
)

// frame is where a zstd frame starts: in the compressed file, and in the plain segment.
type frame struct {
	compressed int64
	plain      int64
}

func newDecoder(r io.Reader) (*zstd.Decoder, error) {
	return zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
}

// writeFrames compresses in to out as frames of frameSize bytes each and a seek table.
func writeFrames(out io.Writer, in io.Reader) error {
	// One encoder goroutine: compressing an hour runs once an hour, and must not take every core.
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return err
	}
	var entries, compressed []byte
	plain := make([]byte, frameSize)
	for {
		n, err := io.ReadFull(in, plain)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return err
		}
		if n == 0 {
			break
		}
		compressed = enc.EncodeAll(plain[:n], compressed[:0])
		if _, err := out.Write(compressed); err != nil {
			return err
		}
		entries = binary.LittleEndian.AppendUint32(entries, uint32(len(compressed))) //nolint:gosec // a frame holds 1 MiB
		entries = binary.LittleEndian.AppendUint32(entries, uint32(n))               //nolint:gosec // at most frameSize
	}
	_, err = out.Write(seekTable(entries))
	return err
}

func seekTable(entries []byte) []byte {
	table := binary.LittleEndian.AppendUint32(nil, tableMagic)
	table = binary.LittleEndian.AppendUint32(table, uint32(len(entries)+tableFooterSize)) //nolint:gosec // 8 bytes a MiB
	table = append(table, entries...)
	table = binary.LittleEndian.AppendUint32(table, uint32(len(entries)/tableEntrySize)) //nolint:gosec // one a MiB
	return binary.LittleEndian.AppendUint32(append(table, 0), footerMagic)
}

// readFrames returns the frames that file's seek table lists, or nil when it has no table that
// fits the file, as a segment compressed by an earlier version: that one is read from its start.
func readFrames(file *os.File) ([]frame, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size < tableHeaderSize+tableFooterSize {
		return nil, nil
	}
	footer := make([]byte, tableFooterSize)
	if _, err := file.ReadAt(footer, size-tableFooterSize); err != nil {
		return nil, err
	}
	entriesSize := int64(binary.LittleEndian.Uint32(footer)) * tableEntrySize
	start := size - tableFooterSize - entriesSize - tableHeaderSize
	if binary.LittleEndian.Uint32(footer[5:]) != footerMagic || start < 0 {
		return nil, nil
	}
	entries := make([]byte, entriesSize)
	if _, err := file.ReadAt(entries, start+tableHeaderSize); err != nil {
		return nil, err
	}
	frames := make([]frame, 0, len(entries)/tableEntrySize)
	var next frame
	for ; len(entries) > 0; entries = entries[tableEntrySize:] {
		frames = append(frames, next)
		next.compressed += int64(binary.LittleEndian.Uint32(entries))
		next.plain += int64(binary.LittleEndian.Uint32(entries[4:]))
	}
	if next.compressed != start {
		return nil, nil
	}
	return frames, nil
}
