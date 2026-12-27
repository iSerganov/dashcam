package segment

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"sort"

	"github.com/klauspost/compress/zstd"
)

// ErrNoRecord is returned by Reader.Read for a location that holds no complete line.
var ErrNoRecord = errors.New("no record at location")

// Reader reads records at the locations the index points to. A Location names the plain segment,
// and Reader also finds it after the segment was compressed. It only reads, so it is safe to use
// while a Writer appends to the same store.
type Reader struct {
	root *os.Root
}

// NewReader returns a Reader on the store in dir.
func NewReader(dir string) (*Reader, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open store %s: %w", dir, err)
	}
	return &Reader{root: root}, nil
}

// Close releases the store.
func (r *Reader) Close() error {
	return r.root.Close()
}

// Read returns the lines at locs, newline excluded, in the order of locs. It reads each segment
// once, in ascending offset order, so a page of records costs at most one pass over each segment
// it touches. Of a compressed segment that pass decompresses only the frames that hold the records.
func (r *Reader) Read(locs []Location) ([][]byte, error) {
	sorted := slices.Clone(locs)
	slices.SortFunc(sorted, func(a, b Location) int {
		return cmp.Or(cmp.Compare(a.Segment, b.Segment), cmp.Compare(a.Offset, b.Offset))
	})
	sorted = slices.Compact(sorted)

	found := make(map[Location][]byte, len(sorted))
	for start := 0; start < len(sorted); {
		end := start + 1
		for end < len(sorted) && sorted[end].Segment == sorted[start].Segment {
			end++
		}
		if err := r.readSegment(sorted[start:end], found); err != nil {
			return nil, err
		}
		start = end
	}

	lines := make([][]byte, len(locs))
	for i, loc := range locs {
		lines[i] = found[loc]
	}
	return lines, nil
}

func (r *Reader) readSegment(locs []Location, found map[Location][]byte) error {
	name := locs[0].Segment
	file, compressed, err := r.open(name)
	if err != nil {
		return fmt.Errorf("segment %s: %w", name, err)
	}
	defer func() { _ = file.Close() }()
	lines := &lineReader{file: file, lines: bufio.NewReaderSize(file, 64<<10)}
	if compressed {
		if err := lines.decompress(); err != nil {
			return fmt.Errorf("segment %s: %w", name, err)
		}
		defer lines.dec.Close()
	}
	for _, loc := range locs {
		line, err := lines.at(loc.Offset)
		if err != nil {
			return fmt.Errorf("%w: %s offset %d", ErrNoRecord, name, loc.Offset)
		}
		found[loc] = line
	}
	return nil
}

func (r *Reader) open(name string) (*os.File, bool, error) {
	file, err := r.root.Open(name)
	// Compression renames the zstd copy into place before it removes the plain file, so one of
	// the two always exists.
	if errors.Is(err, fs.ErrNotExist) {
		file, err = r.root.Open(name + zstExt)
		return file, true, err
	}
	return file, false, err
}

// lineReader reads lines of one segment at ascending offsets.
type lineReader struct {
	file  *os.File
	lines *bufio.Reader
	// pos is the offset in the plain segment that lines is at.
	pos int64
	// dec decompresses file, nil for a plain segment. frames are where it can start, nil when the
	// segment has no seek table.
	dec    *zstd.Decoder
	frames []frame
}

// decompress makes l read a compressed segment.
func (l *lineReader) decompress() error {
	var err error
	if l.frames, err = readFrames(l.file); err != nil {
		return err
	}
	if l.dec, err = newDecoder(l.file); err != nil {
		return err
	}
	l.lines.Reset(l.dec)
	return nil
}

// at returns the line at offset, newline excluded.
func (l *lineReader) at(offset int64) ([]byte, error) {
	if err := l.seek(offset); err != nil {
		return nil, err
	}
	line, err := l.lines.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	l.pos = offset + int64(len(line))
	return line[:len(line)-1], nil
}

func (l *lineReader) seek(offset int64) error {
	if l.dec == nil {
		// Seeking past the bytes in between counts what the buffer already read ahead.
		if _, err := l.file.Seek(offset-l.pos-int64(l.lines.Buffered()), io.SeekCurrent); err != nil {
			return err
		}
		l.lines.Reset(l.file)
		return nil
	}
	after := sort.Search(len(l.frames), func(i int) bool { return l.frames[i].plain > offset })
	if after > 0 && l.frames[after-1].plain > l.pos {
		if err := l.startAt(l.frames[after-1]); err != nil {
			return err
		}
	}
	// Inside a frame a compressed segment can only be read forward.
	_, err := l.lines.Discard(int(offset - l.pos))
	return err
}

func (l *lineReader) startAt(f frame) error {
	if _, err := l.file.Seek(f.compressed, io.SeekStart); err != nil {
		return err
	}
	if err := l.dec.Reset(l.file); err != nil {
		return err
	}
	l.lines.Reset(l.dec)
	l.pos = f.plain
	return nil
}
