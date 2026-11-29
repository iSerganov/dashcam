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
// it touches. Inside a compressed segment that pass decompresses up to the last offset asked.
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
	stream, done, err := plainStream(file, compressed)
	if err != nil {
		return fmt.Errorf("segment %s: %w", name, err)
	}
	defer done()

	lines := bufio.NewReaderSize(stream, 64<<10)
	var pos int64
	for _, loc := range locs {
		if err := seek(lines, file, compressed, loc.Offset-pos); err != nil {
			return fmt.Errorf("%w: %s offset %d", ErrNoRecord, name, loc.Offset)
		}
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return fmt.Errorf("%w: %s offset %d", ErrNoRecord, name, loc.Offset)
		}
		pos = loc.Offset + int64(len(line))
		found[loc] = line[:len(line)-1]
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

func seek(lines *bufio.Reader, file *os.File, compressed bool, skip int64) error {
	// A compressed segment can only be read forward, so the bytes in between are decompressed and
	// discarded. A plain one seeks past them, counting what the buffer already read ahead.
	if compressed {
		_, err := lines.Discard(int(skip))
		return err
	}
	if _, err := file.Seek(skip-int64(lines.Buffered()), io.SeekCurrent); err != nil {
		return err
	}
	lines.Reset(file)
	return nil
}
