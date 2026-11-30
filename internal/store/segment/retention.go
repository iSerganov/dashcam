package segment

import (
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/iSerganov/dashcam/internal/store/chain"
)

// ErrNewestSegment is returned by Remove for the newest segment, which the Writer appends to.
var ErrNewestSegment = errors.New("the newest segment cannot be removed")

// Info describes a segment on disk.
type Info struct {
	// Name is the plain segment name, as in a Location.
	Name string
	// Size is the file's size on disk, compressed or not.
	Size int64
	// Modified is when the file last changed: for a closed segment, about when it was closed.
	Modified time.Time
}

// Segments returns every segment in write order. The last one is the newest, which Append
// writes to; all the others are closed.
func (w *Writer) Segments() ([]Info, error) {
	files, _, err := listSegments(w.root)
	if err != nil {
		return nil, err
	}
	infos := make([]Info, len(files))
	for i, f := range files {
		st, err := w.root.Stat(f.fileName())
		if err != nil {
			return nil, fmt.Errorf("segment %s: %w", f.fileName(), err)
		}
		infos[i] = Info{Name: f.id.name(), Size: st.Size(), Modified: st.ModTime()}
	}
	return infos, nil
}

// LastHash returns the hash of the last record in the segment name: the hash the first record
// of the next segment links to.
func (w *Writer) LastHash(name string) (string, error) {
	f, err := w.closedFile(name)
	if err != nil {
		return "", err
	}
	line, err := lastCompressedLine(w.root, f)
	if err != nil {
		return "", fmt.Errorf("segment %s: %w", f.fileName(), err)
	}
	if line == nil {
		return "", fmt.Errorf("segment %s holds no record", f.fileName())
	}
	return chain.HashOf(line)
}

// Remove deletes the closed segment name from the store.
func (w *Writer) Remove(name string) error {
	f, err := w.closedFile(name)
	if err != nil {
		return err
	}
	if err := w.root.Remove(f.fileName()); err != nil {
		return fmt.Errorf("remove segment: %w", err)
	}
	return syncDir(w.root)
}

func (w *Writer) closedFile(name string) (segmentFile, error) {
	files, _, err := listSegments(w.root)
	if err != nil {
		return segmentFile{}, err
	}
	for i, f := range files {
		if f.id.name() != name {
			continue
		}
		if i == len(files)-1 {
			return segmentFile{}, fmt.Errorf("%w: %s", ErrNewestSegment, name)
		}
		return f, nil
	}
	return segmentFile{}, fmt.Errorf("segment %s: %w", name, fs.ErrNotExist)
}
