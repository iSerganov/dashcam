package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

// errInvalidRetention is returned by Retain for a period or a cap that is not positive, which
// would remove every closed segment.
var errInvalidRetention = errors.New("retention periods and size cap must be positive")

// Retention is how much history the store keeps: each chain's segments that ended more than its
// Period ago go, and the oldest go too while the segments of every chain and the index's pages
// in use take more than MaxBytes.
type Retention struct {
	// MaxAge is how long the main chain keeps CRITICAL events and the session records.
	MaxAge time.Duration
	// LevelAge is how long the events of each level below CRITICAL are kept, indexed by level. A
	// zero period keeps the level as long as MaxAge.
	LevelAge [event.LevelCritical]time.Duration
	MaxBytes int64
}

// DefaultRetention keeps INFO and LOW events 24 hours, MEDIUM 7 days, and HIGH and CRITICAL
// events and the sessions 14 days, within 2.5 GiB.
var DefaultRetention = Retention{
	MaxAge:   14 * 24 * time.Hour,
	LevelAge: [event.LevelCritical]time.Duration{24 * time.Hour, 24 * time.Hour, 7 * 24 * time.Hour, 14 * 24 * time.Hour},
	MaxBytes: 5 << 29,
}

// Period returns how long chain c keeps its records: its level's period, never longer than
// MaxAge, since a level's events must not outlive the session records that describe them.
func (r Retention) Period(c string) time.Duration {
	if i := slices.Index(chains, c); i >= 0 && i < len(r.LevelAge) && r.LevelAge[i] > 0 {
		return min(r.LevelAge[i], r.MaxAge)
	}
	return r.MaxAge
}

func (r Retention) valid() bool {
	return r.MaxAge > 0 && r.MaxBytes > 0 && !slices.ContainsFunc(r.LevelAge[:], func(d time.Duration) bool { return d < 0 })
}

// Retain removes, in each chain, the closed segments that ended more than r.Period of the chain
// before now. While the store is still over r.MaxBytes, it removes more of the oldest, from the
// lowest level's chain up, so the main chain loses history last. It never removes a chain's
// newest segment, which Append writes to. A segment's end is segment.Info.Ended.
//
// Before any segment is removed, Retain writes a retention record into each chain it removes
// segments from, and indexes them all in one transaction that also forgets the removed
// segments' rows. A record says what went, where the kept chain now starts, and whether the size
// cap removed history younger than the chain's period, which the UI must tell the user. Retain first
// finishes each chain's latest retention, so what a crash kept it from removing goes on the next
// call. Retain returns the records it wrote, lowest level first; none when nothing was old or
// over the cap.
func (w *Writer) Retain(ctx context.Context, now time.Time, r Retention) ([]event.RetentionRecord, error) {
	if !r.valid() {
		return nil, fmt.Errorf("%w: %v, levels %v, %d bytes", errInvalidRetention, r.MaxAge, r.LevelAge, r.MaxBytes)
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
	b := budget{size: size, limit: r.MaxBytes}
	if b.over() {
		if b.index, err = w.ix.SegmentSizes(ctx); err != nil {
			return nil, err
		}
	}
	// What every chain removes by age counts first, so the cap does not cut a low level's history
	// that a higher level's expired segments would make room for.
	for _, c := range chains {
		for _, seg := range expired(segments[c], now, r.Period(c)) {
			b.remove(c, seg)
		}
	}
	var recs []*event.RetentionRecord
	for _, c := range chains {
		rec, ok := pick(c, segments[c], &b, now, r.Period(c))
		if !ok {
			continue
		}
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

// budget follows the store's size as segments are picked for removal.
type budget struct {
	size, limit int64
	// index is about how much of the index each segment takes, set when the store is over limit.
	index map[string]int64
}

func (b *budget) over() bool {
	return b.size > b.limit
}

// remove takes off what removing seg of chain c frees: its file, and its events' part of the index.
// The index can be far larger than the files, so without it no removal would seem to be enough.
func (b *budget) remove(c string, seg segment.Info) {
	b.size -= seg.Size + b.index[index.SegmentName(c, seg.Name)]
}

// pick goes through chain c's closed segments oldest first, adding to rec the expired ones, then
// more while b, which already leaves out every chain's expired segments, is over its limit.
func pick(c string, segments []segment.Info, b *budget, now time.Time, period time.Duration) (event.RetentionRecord, bool) {
	rec := event.RetentionRecord{RecordType: event.RecordTypeRetention, Time: now, Chain: c}
	old := len(expired(segments, now, period))
	for i, seg := range closed(segments) {
		if i >= old {
			if !b.over() {
				break
			}
			rec.BySize = true
			b.remove(c, seg)
		}
		rec.Segments++
		rec.Bytes += seg.Size
		rec.Through, rec.HistoryFrom = seg.Name, seg.Ended
	}
	return rec, rec.Segments > 0
}

// expired returns the closed segments, oldest first, that ended more than period before now.
func expired(segments []segment.Info, now time.Time, period time.Duration) []segment.Info {
	segments = closed(segments)
	for i, seg := range segments {
		if now.Sub(seg.Ended) <= period {
			return segments[:i]
		}
	}
	return segments
}

// closed returns every segment but the newest, which Append writes to.
func closed(segments []segment.Info) []segment.Info {
	return segments[:max(len(segments)-1, 0)]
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
