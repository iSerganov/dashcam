package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

// errInvalidRetention is returned by Retain for a period or a cap that is not positive, which
// would remove every closed segment.
var errInvalidRetention = errors.New("retention period and size cap must be positive")

// Retention is how much history the store keeps: segments that ended more than MaxAge ago go,
// and the oldest go too while the segments of every chain and the index's pages in use take more
// than MaxBytes.
type Retention struct {
	MaxAge   time.Duration
	MaxBytes int64
}

// DefaultRetention keeps 14 days of history, within 20 GB.
var DefaultRetention = Retention{MaxAge: 14 * 24 * time.Hour, MaxBytes: 20 << 30}

// Retain removes, in each chain, the closed segments that ended more than r.MaxAge before now.
// While the store is still over r.MaxBytes, it removes more of the oldest, from the lowest level's
// chain up, so the main chain loses history last. It never removes a chain's newest segment,
// which Append writes to. A segment's end is segment.Info.Ended.
//
// Before a chain's segments are removed, a retention record goes into that chain and the index.
// It says what went, where the kept chain now starts, and whether the size cap removed history
// younger than r.MaxAge, which the UI must tell the user. Retain first finishes each chain's
// latest retention, so what a crash kept it from removing goes on the next call. Retain returns
// the records it wrote, lowest level first; none when nothing was old or over the cap.
func (w *Writer) Retain(ctx context.Context, now time.Time, r Retention) ([]event.RetentionRecord, error) {
	if r.MaxAge <= 0 || r.MaxBytes <= 0 {
		return nil, fmt.Errorf("%w: %v, %d bytes", errInvalidRetention, r.MaxAge, r.MaxBytes)
	}
	if err := w.finish(ctx); err != nil {
		return nil, err
	}
	size, segments, err := w.size(ctx)
	if err != nil {
		return nil, err
	}
	var recs []event.RetentionRecord
	for _, c := range chains {
		rec, ok := pick(segments[c], &size, now, r)
		if !ok {
			continue
		}
		if err := w.retainChain(ctx, c, &rec); err != nil {
			return nil, err
		}
		recs = append(recs, rec)
	}
	return recs, nil
}

// size returns what the store takes, the index's pages in use and every chain's segments, and
// the segments of each chain.
func (w *Writer) size(ctx context.Context) (int64, map[string][]segment.Info, error) {
	size, err := w.ix.Size(ctx)
	if err != nil {
		return 0, nil, err
	}
	segments := map[string][]segment.Info{}
	for _, c := range chains {
		if segments[c], err = w.chains[c].Segments(); err != nil {
			return 0, nil, err
		}
		for _, seg := range segments[c] {
			size += seg.Size
		}
	}
	return size, segments, nil
}

// retainChain writes rec into chain c, then removes the segments it names.
func (w *Writer) retainChain(ctx context.Context, c string, rec *event.RetentionRecord) error {
	if err := w.record(ctx, c, rec); err != nil {
		return err
	}
	return w.drop(ctx, c, rec.Through)
}

// record sets where chain c starts once rec's segments are gone, and writes rec into c.
func (w *Writer) record(ctx context.Context, c string, rec *event.RetentionRecord) error {
	var err error
	if rec.Anchor, err = w.chains[c].AnchorAfter(rec.Through); err != nil {
		return err
	}
	return w.appendTo(ctx, c, rec)
}

// pick goes through a chain's closed segments oldest first, adding each to rec until one is
// neither past r.MaxAge nor needed to bring size, the whole store's, under r.MaxBytes. It takes
// what it adds off size.
func pick(segments []segment.Info, size *int64, now time.Time, r Retention) (event.RetentionRecord, bool) {
	rec := event.RetentionRecord{RecordType: event.RecordTypeRetention, Time: now}
	for _, seg := range segments[:max(len(segments)-1, 0)] {
		old := now.Sub(seg.Ended) > r.MaxAge
		if !old && *size <= r.MaxBytes {
			break
		}
		rec.BySize = rec.BySize || !old
		rec.Segments++
		rec.Bytes += seg.Size
		rec.Through, rec.HistoryFrom = seg.Name, seg.Ended
		*size -= seg.Size
	}
	return rec, rec.Segments > 0
}

func (w *Writer) finish(ctx context.Context) error {
	for _, c := range chains {
		latest, ok, err := w.ix.RetentionOf(ctx, c)
		if err != nil {
			return err
		}
		if ok {
			if err := w.drop(ctx, c, latest.Through); err != nil {
				return err
			}
		}
	}
	return nil
}

// drop forgets, then removes, the segments of chain c through segment through.
func (w *Writer) drop(ctx context.Context, c, through string) error {
	if err := w.ix.Forget(ctx, index.SegmentName(c, through)); err != nil {
		return err
	}
	return w.chains[c].Remove(through)
}
