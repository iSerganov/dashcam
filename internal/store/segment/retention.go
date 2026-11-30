package segment

import (
	"errors"
	"fmt"
	"time"

	"github.com/iSerganov/dashcam/internal/store/chain"
)

// ErrNewestSegment is returned by Remove when it would remove the newest segment, which the
// Writer appends to.
var ErrNewestSegment = errors.New("the newest segment cannot be removed")

// Info describes a segment on disk.
type Info struct {
	// Name is the plain segment name, as in a Location.
	Name string
	// Size is the file's size on disk, compressed or not.
	Size int64
	// Ended is the end of the UTC hour in the segment's name, or the file's modified time when
	// that is earlier, as when the clock ran ahead while the segment was written. Every record in
	// a closed segment was written before then. Copying the file or compressing it late, at the
	// next Open, changes its modified time but not its Ended.
	Ended time.Time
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
		hour, err := time.Parse(hourLayout, f.id.hour)
		if err != nil {
			return nil, fmt.Errorf("segment %s: %w", f.fileName(), err)
		}
		infos[i] = Info{Name: f.id.name(), Size: st.Size(), Ended: hour.Add(time.Hour)}
		if st.ModTime().Before(infos[i].Ended) {
			infos[i].Ended = st.ModTime()
		}
	}
	return infos, nil
}

// AnchorAfter returns the hash that the first record after segment name links to: where the
// chain starts once name and every segment before it are removed. It reads only the first line
// of the first later segment that holds one. When no later segment holds a record yet, it
// returns the head, which the next record appended links to.
func (w *Writer) AnchorAfter(name string) (string, error) {
	files, _, err := listSegments(w.root)
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if f.id.name() <= name {
			continue
		}
		line, err := firstLine(w.root, f)
		if err != nil {
			return "", fmt.Errorf("segment %s: %w", f.fileName(), err)
		}
		if line != nil {
			return chain.PrevOf(line)
		}
	}
	return w.prev, nil
}

// Remove deletes every closed segment whose name sorts at or before through, then syncs the
// folder once. It refuses a through that would take the newest segment.
func (w *Writer) Remove(through string) error {
	files, _, err := listSegments(w.root)
	if err != nil {
		return err
	}
	if n := len(files); n > 0 && files[n-1].id.name() <= through {
		return fmt.Errorf("%w: %s", ErrNewestSegment, files[n-1].id.name())
	}
	removed := 0
	for _, f := range files {
		if f.id.name() > through {
			break
		}
		if err := w.root.Remove(f.fileName()); err != nil {
			return fmt.Errorf("remove segment: %w", err)
		}
		removed++
	}
	if removed == 0 {
		return nil
	}
	return syncDir(w.root)
}
