package segment

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/klauspost/compress/zstd"
)

const (
	zstExt = ".zst"
	tmpExt = ".tmp"
)

type segmentFile struct {
	id         segmentID
	compressed bool
}

func (f segmentFile) fileName() string {
	if f.compressed {
		return f.id.name() + zstExt
	}
	return f.id.name()
}

// Scan reads every record line in the store in dir, in write order, compressed segments included,
// and calls fn with the line's location and the line, newline excluded. It changes nothing in dir.
func Scan(dir string, fn func(loc Location, line []byte) error) error {
	return ScanFrom(dir, Location{}, fn)
}

// ScanFrom is Scan starting at from: the line at from, then every line written after it. A zero
// Location starts at the first record.
func ScanFrom(dir string, from Location, fn func(loc Location, line []byte) error) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open store %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()
	files, _, err := listSegments(root)
	if err != nil {
		return err
	}
	for _, f := range files {
		name := f.id.name()
		// Segment names sort in write order, so the segments before from's can be skipped.
		if name < from.Segment {
			continue
		}
		err := readLines(root, f, func(offset int64, line []byte) error {
			if name == from.Segment && offset < from.Offset {
				return nil
			}
			return fn(Location{Segment: name, Offset: offset}, line)
		})
		if err != nil {
			return fmt.Errorf("segment %s: %w", f.fileName(), err)
		}
	}
	return nil
}

func listSegments(root *os.Root) ([]segmentFile, []string, error) {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, nil, fmt.Errorf("list segments: %w", err)
	}
	var files []segmentFile
	var leftovers []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		f, ok := parseName(e.Name())
		if !ok {
			continue
		}
		// fs.ReadDir sorts by name, so a plain segment comes right before its compressed copy. Both
		// exist only when a crash came between the rename and the removal: the copy is complete.
		if n := len(files); n > 0 && files[n-1].id == f.id {
			leftovers = append(leftovers, files[n-1].fileName())
			files[n-1] = f
			continue
		}
		files = append(files, f)
	}
	return files, leftovers, nil
}

func finishCompression(root *os.Root) ([]segmentFile, error) {
	files, leftovers, err := listSegments(root)
	if err != nil {
		return nil, err
	}
	for _, name := range leftovers {
		if err := root.Remove(name); err != nil {
			return nil, fmt.Errorf("remove leftover %s: %w", name, err)
		}
	}
	// Every segment but the newest is closed, so it should have been compressed already.
	for i := range files[:max(len(files)-1, 0)] {
		if !files[i].compressed {
			if err := compress(root, files[i].id); err != nil {
				return nil, err
			}
			files[i].compressed = true
		}
	}
	return files, nil
}

func compress(root *os.Root, id segmentID) error {
	plain := id.name()
	// The copy is synced under a temp name before the rename, so a crash leaves either the plain
	// segment or a complete copy. A temp file left by a crash is truncated and reused here.
	temp := plain + zstExt + tmpExt
	if err := writeCompressed(root, plain, temp); err != nil {
		return errors.Join(fmt.Errorf("compress %s: %w", plain, err), root.Remove(temp))
	}
	if err := root.Rename(temp, plain+zstExt); err != nil {
		return fmt.Errorf("compress %s: %w", plain, err)
	}
	if err := syncDir(root); err != nil {
		return fmt.Errorf("compress %s: %w", plain, err)
	}
	if err := root.Remove(plain); err != nil {
		return fmt.Errorf("remove compressed %s: %w", plain, err)
	}
	return nil
}

func writeCompressed(root *os.Root, src, dst string) error {
	in, err := root.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := root.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fileMode)
	if err != nil {
		return err
	}
	// One encoder goroutine: compressing an hour runs once an hour, and must not take every core.
	enc, err := zstd.NewWriter(out, zstd.WithEncoderConcurrency(1))
	if err == nil {
		_, err = io.Copy(enc, in)
		err = errors.Join(err, enc.Close())
	}
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

func readLines(root *os.Root, f segmentFile, fn func(offset int64, line []byte) error) error {
	file, err := root.Open(f.fileName())
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	r, done, err := plainStream(file, f.compressed)
	if err != nil {
		return err
	}
	defer done()
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 0, 64<<10), maxLineLen+1)
	var offset int64
	for lines.Scan() {
		if err := fn(offset, lines.Bytes()); err != nil {
			return err
		}
		offset += int64(len(lines.Bytes())) + 1
	}
	return lines.Err()
}

func plainStream(file *os.File, compressed bool) (io.Reader, func(), error) {
	if !compressed {
		return file, func() {}, nil
	}
	dec, err := zstd.NewReader(file, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, nil, err
	}
	return dec, dec.Close, nil
}

var errStopReading = errors.New("stop reading")

// firstLine returns the first line of a segment, newline excluded, or nil when it has none. It
// stops reading there, so a compressed segment is decompressed only up to that line.
func firstLine(root *os.Root, f segmentFile) ([]byte, error) {
	var first []byte
	err := readLines(root, f, func(_ int64, line []byte) error {
		first = bytes.Clone(line)
		return errStopReading
	})
	if errors.Is(err, errStopReading) {
		err = nil
	}
	return first, err
}

func lastCompressedLine(root *os.Root, f segmentFile) ([]byte, error) {
	var last []byte
	err := readLines(root, f, func(_ int64, line []byte) error {
		last = append(last[:0], line...)
		return nil
	})
	return last, err
}
