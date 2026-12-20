package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/chain"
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
// Before any segment is removed, Retain writes a retention record into each chain it removes
// segments from, and indexes them all in one transaction that also forgets the removed
// segments' rows. A record says what went, where the kept chain now starts, and whether the size
// cap removed history younger than r.MaxAge, which the UI must tell the user. Retain first
// finishes each chain's latest retention, so what a crash kept it from removing goes on the next
// call. Retain returns the records it wrote, lowest level first; none when nothing was old or
// over the cap.
func (w *Writer) Retain(ctx context.Context, now time.Time, r Retention) ([]event.RetentionRecord, error) {
	if r.MaxAge <= 0 || r.MaxBytes <= 0 {
		return nil, fmt.Errorf("%w: %v, %d bytes", errInvalidRetention, r.MaxAge, r.MaxBytes)
	}
	if err := w.finish(ctx); err != nil {
		return nil, err
	}
	recs, err := w.plan(ctx, now, r)
	if err != nil || len(recs) == 0 {
		return nil, err
	}
	if err := w.record(ctx, recs); err != nil {
		return nil, err
	}
	out := make([]event.RetentionRecord, len(recs))
	for i, rec := range recs {
		if err := w.chains[rec.Chain].Remove(rec.Through); err != nil {
			return nil, err
		}
		out[i] = *rec
	}
	return out, nil
}

// plan picks the segments to remove, chain by chain from the lowest level, and returns a
// retention record for each chain that has some, with the anchor its kept segments start at.
func (w *Writer) plan(ctx context.Context, now time.Time, r Retention) ([]*event.RetentionRecord, error) {
	size, segments, err := w.size(ctx)
	if err != nil {
		return nil, err
	}
	var recs []*event.RetentionRecord
	for _, c := range chains {
		rec, ok := pick(segments[c], &size, now, r)
		if !ok {
			continue
		}
		rec.Chain = c
		if rec.Anchor, err = w.chains[c].AnchorAfter(rec.Through); err != nil {
			return nil, err
		}
		recs = append(recs, &rec)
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

// record writes recs into their chains and indexes them, then syncs those chains, so that no
// segment is removed before the record that explains its removal is on disk.
func (w *Writer) record(ctx context.Context, recs []*event.RetentionRecord) error {
	chained := make([]chain.Record, len(recs))
	for i, rec := range recs {
		chained[i] = rec
	}
	if err := w.append(ctx, chained...); err != nil {
		return err
	}
	for _, rec := range recs {
		if err := w.chains[rec.Chain].Sync(true); err != nil {
			return err
		}
	}
	return nil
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

// finish removes the segments that each chain's latest retention record removed, as a crash
// may have kept them on disk after the record was indexed, which forgot their rows.
func (w *Writer) finish(ctx context.Context) error {
	for _, c := range chains {
		latest, ok, err := w.ix.RetentionOf(ctx, c)
		if err != nil {
			return err
		}
		if ok {
			if err := w.chains[c].Remove(latest.Through); err != nil {
				return err
			}
		}
	}
	return nil
}
