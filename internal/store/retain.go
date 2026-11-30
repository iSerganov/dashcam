package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

// errInvalidRetention is returned by Retain for a period or a cap that is not positive, which
// would remove every closed segment.
var errInvalidRetention = errors.New("retention period and size cap must be positive")

// Retention is how much history the store keeps: segments that ended more than MaxAge ago go,
// and the oldest go too while the segments and the index's pages in use take more than MaxBytes.
type Retention struct {
	MaxAge   time.Duration
	MaxBytes int64
}

// DefaultRetention keeps 14 days of history, within 20 GB.
var DefaultRetention = Retention{MaxAge: 14 * 24 * time.Hour, MaxBytes: 20 << 30}

// Retain removes the oldest closed segments that ended more than r.MaxAge before now, then more
// of the oldest while the store is over r.MaxBytes. It never removes the newest segment, which
// Append writes to. A segment's end is segment.Info.Ended.
//
// Before anything is removed, a retention record goes into the chain and the index. It says what
// went, where the kept chain now starts, and whether the size cap removed history younger than
// r.MaxAge, which the UI must tell the user. Retain first finishes the latest retention, so what
// a crash kept it from removing goes on the next call. Retain returns the record, and false when
// nothing was old or over the cap.
func (w *Writer) Retain(ctx context.Context, now time.Time, r Retention) (event.RetentionRecord, bool, error) {
	if r.MaxAge <= 0 || r.MaxBytes <= 0 {
		return event.RetentionRecord{}, false, fmt.Errorf("%w: %v, %d bytes", errInvalidRetention, r.MaxAge, r.MaxBytes)
	}
	if err := w.finish(ctx); err != nil {
		return event.RetentionRecord{}, false, err
	}
	rec, ok, err := w.record(ctx, now, r)
	if err != nil || !ok {
		return event.RetentionRecord{}, false, err
	}
	if err := w.drop(ctx, rec.Through); err != nil {
		return event.RetentionRecord{}, false, err
	}
	return rec, true, nil
}

func (w *Writer) record(ctx context.Context, now time.Time, r Retention) (event.RetentionRecord, bool, error) {
	segments, err := w.segments.Segments()
	if err != nil {
		return event.RetentionRecord{}, false, err
	}
	size, err := w.ix.Size(ctx)
	if err != nil {
		return event.RetentionRecord{}, false, err
	}
	rec, ok := pick(segments, size, now, r)
	if !ok {
		return event.RetentionRecord{}, false, nil
	}
	if rec.Anchor, err = w.segments.AnchorAfter(rec.Through); err != nil {
		return event.RetentionRecord{}, false, err
	}
	if err := w.append(ctx, &rec); err != nil {
		return event.RetentionRecord{}, false, err
	}
	return rec, true, nil
}

// pick goes through the closed segments oldest first, adding each to rec until one is neither
// past r.MaxAge nor needed to bring size under r.MaxBytes. size starts as the index's.
func pick(segments []segment.Info, size int64, now time.Time, r Retention) (event.RetentionRecord, bool) {
	for _, seg := range segments {
		size += seg.Size
	}
	rec := event.RetentionRecord{RecordType: event.RecordTypeRetention, Time: now}
	for _, seg := range segments[:max(len(segments)-1, 0)] {
		old := now.Sub(seg.Ended) > r.MaxAge
		if !old && size <= r.MaxBytes {
			break
		}
		rec.BySize = rec.BySize || !old
		rec.Segments++
		rec.Bytes += seg.Size
		rec.Through, rec.HistoryFrom = seg.Name, seg.Ended
		size -= seg.Size
	}
	return rec, rec.Segments > 0
}

func (w *Writer) finish(ctx context.Context) error {
	latest, _, err := w.ix.Retention(ctx)
	if err != nil || latest == nil {
		return err
	}
	return w.drop(ctx, latest.Through)
}

func (w *Writer) drop(ctx context.Context, through string) error {
	if err := w.ix.Forget(ctx, through); err != nil {
		return err
	}
	return w.segments.Remove(through)
}
