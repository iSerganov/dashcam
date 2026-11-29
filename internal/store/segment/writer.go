// Package segment keeps the store's record of truth: hash-chained NDJSON lines in one segment
// file per UTC hour, named events-YYYYMMDDHH.ndjson.
package segment

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/iSerganov/dashcam/internal/store/chain"
)

const (
	namePrefix = "events-"
	plainExt   = ".ndjson"
	hourLayout = "2006010215"
	dirMode    = 0o750
	fileMode   = 0o640
	maxLineLen = 1 << 20
)

// ErrPartialLine is returned by Open when the newest segment does not end with a newline.
var ErrPartialLine = errors.New("segment ends with a partial line")

// Location is where a record's line starts: its segment file name and byte offset.
type Location struct {
	Segment string
	Offset  int64
}

// Writer appends records to the segment of the current UTC hour, and starts a new segment when
// the hour changes. A clock that steps back keeps writing to the newest segment, so segment
// names always sort in write order. It is not safe for concurrent use: dashcamd has one writer.
type Writer struct {
	root   *os.Root
	now    func() time.Time
	prev   string
	err    error
	newest string
	file   *os.File
	name   string
	size   int64
}

// Open opens the store in dir, creating dir if needed. now picks the segment of each batch.
// The chain continues from the last line of the newest segment, or starts at chain.Genesis in
// an empty store.
func Open(dir string, now func() time.Time) (*Writer, error) {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, fmt.Errorf("create store %s: %w", dir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open store %s: %w", dir, err)
	}
	names, err := segments(dir)
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	prev, err := lastHash(root, names)
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	w := &Writer{root: root, now: now, prev: prev}
	if len(names) > 0 {
		w.newest = names[len(names)-1]
	}
	return w, nil
}

// Append seals recs into the chain and writes them to the current segment in one write, so a
// killed process loses at most the batch it was writing. It returns where each line starts.
func (w *Writer) Append(recs ...chain.Record) ([]Location, error) {
	if w.err != nil {
		return nil, w.err
	}
	if len(recs) == 0 {
		return nil, nil
	}
	if err := w.useSegment(segmentName(w.now())); err != nil {
		return nil, err
	}

	sealer := chain.NewSealer(w.prev)
	var batch, line []byte
	locs := make([]Location, len(recs))
	for i, rec := range recs {
		var err error
		if line, err = sealer.Seal(rec); err != nil {
			return nil, fmt.Errorf("seal record %d: %w", i, err)
		}
		locs[i] = Location{Segment: w.name, Offset: w.size + int64(len(batch))}
		batch = append(batch, line...)
	}
	prev, err := chain.HashOf(line)
	if err != nil {
		return nil, err
	}

	if _, err := w.file.Write(batch); err != nil {
		// Part of the batch may be in the file now, and appending after it would break the chain.
		w.err = fmt.Errorf("write segment %s: %w", w.name, err)
		return nil, w.err
	}
	w.size += int64(len(batch))
	w.prev = prev
	return locs, nil
}

// Close flushes the current segment to disk and closes it and the store.
func (w *Writer) Close() error {
	return errors.Join(w.closeSegment(), w.root.Close())
}

func (w *Writer) useSegment(name string) error {
	name = max(name, w.newest)
	if name == w.name {
		return nil
	}
	if err := w.closeSegment(); err != nil {
		return err
	}
	f, err := w.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_APPEND, fileMode)
	if err != nil {
		return fmt.Errorf("open segment: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		return errors.Join(fmt.Errorf("stat segment %s: %w", name, err), f.Close())
	}
	w.file, w.name, w.size, w.newest = f, name, info.Size(), name
	return nil
}

func (w *Writer) closeSegment() error {
	if w.file == nil {
		return nil
	}
	f := w.file
	w.file, w.name, w.size = nil, "", 0
	if err := f.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync segment: %w", err), f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close segment: %w", err)
	}
	return nil
}

func segmentName(t time.Time) string {
	return namePrefix + t.UTC().Format(hourLayout) + plainExt
}

func segments(dir string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, namePrefix+"*"+plainExt))
	if err != nil {
		return nil, fmt.Errorf("list segments: %w", err)
	}
	names := make([]string, len(paths))
	for i, p := range paths {
		names[i] = filepath.Base(p)
	}
	slices.Sort(names)
	return names, nil
}

func lastHash(root *os.Root, names []string) (string, error) {
	for _, name := range slices.Backward(names) {
		line, err := lastLine(root, name)
		if err != nil {
			return "", fmt.Errorf("segment %s: %w", name, err)
		}
		if line != nil {
			return chain.HashOf(line)
		}
	}
	return chain.Genesis, nil
}

func lastLine(root *os.Root, name string) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() == 0 {
		return nil, nil
	}

	tail := make([]byte, min(info.Size(), maxLineLen+1))
	if _, err := f.ReadAt(tail, info.Size()-int64(len(tail))); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if tail[len(tail)-1] != '\n' {
		return nil, ErrPartialLine
	}
	tail = tail[:len(tail)-1]
	start := bytes.LastIndexByte(tail, '\n') + 1
	if start == 0 && int64(len(tail)+1) < info.Size() {
		return nil, fmt.Errorf("last line is longer than %d bytes", maxLineLen)
	}
	return tail[start:], nil
}
