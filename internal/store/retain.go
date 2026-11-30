package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

// Retention is how much history the store keeps: segments older than MaxAge go, and the oldest
// go too while the store takes more than MaxBytes on disk.
type Retention struct {
	MaxAge   time.Duration
	MaxBytes int64
}

// DefaultRetention keeps 14 days of history, within 20 GB.
var DefaultRetention = Retention{MaxAge: 14 * 24 * time.Hour, MaxBytes: 20 << 30}

// Retain removes the oldest closed segments that were closed more than r.MaxAge before now, then
// more of the oldest while the segments and the index together take more than r.MaxBytes. It
// never removes the newest segment, which Append writes to.
//
// Before anything is removed, a retention record goes into the chain and the index. It says what
// went, where the kept chain now starts, and whether the size cap removed history younger than
// r.MaxAge, which the UI must tell the user. A crash part way through leaves segments that the
// next Retain removes. Retain returns the record, and false when nothing was old or over the cap.
func (w *Writer) Retain(ctx context.Context, now time.Time, r Retention) (event.RetentionRecord, bool, error) {
	segments, err := w.segments.Segments()
	if err != nil {
		return event.RetentionRecord{}, false, err
	}
	size, err := w.diskSize(segments)
	if err != nil {
		return event.RetentionRecord{}, false, err
	}
	rec, drop := pick(segments, size, now, r)
	if len(drop) == 0 {
		return event.RetentionRecord{}, false, nil
	}
	if err := w.remove(ctx, &rec, drop); err != nil {
		return event.RetentionRecord{}, false, err
	}
	return rec, true, nil
}

func pick(segments []segment.Info, size int64, now time.Time, r Retention) (event.RetentionRecord, []string) {
	rec := event.RetentionRecord{RecordType: event.RecordTypeRetention, Time: now}
	var drop []string
	// Oldest first, and never the newest segment, which Append writes to.
	for _, seg := range segments[:max(len(segments)-1, 0)] {
		old := now.Sub(seg.Modified) > r.MaxAge
		if !old && size <= r.MaxBytes {
			break
		}
		rec.BySize = rec.BySize || !old
		rec.Segments++
		rec.Bytes += seg.Size
		rec.Through, rec.HistoryFrom = seg.Name, seg.Modified
		drop = append(drop, seg.Name)
		size -= seg.Size
	}
	return rec, drop
}

func (w *Writer) remove(ctx context.Context, rec *event.RetentionRecord, drop []string) error {
	var err error
	if rec.Anchor, err = w.segments.LastHash(rec.Through); err != nil {
		return err
	}
	// The record goes into the chain before anything is removed, so the removal is on the record
	// even if a crash stops it part way.
	if err := w.Append(ctx, rec); err != nil {
		return err
	}
	if err := w.ix.Forget(ctx, drop, rec.HistoryFrom); err != nil {
		return err
	}
	for _, name := range drop {
		if err := w.segments.Remove(name); err != nil {
			return err
		}
	}
	return nil
}

func (w *Writer) diskSize(segments []segment.Info) (int64, error) {
	var size int64
	for _, seg := range segments {
		size += seg.Size
	}
	for _, suffix := range []string{"", "-wal"} {
		st, err := os.Stat(w.indexPath + suffix)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("size of index: %w", err)
		}
		size += st.Size()
	}
	return size, nil
}
