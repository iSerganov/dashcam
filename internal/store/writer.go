package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

// Writer records into the store: each batch goes to the segments of its chains first, then into
// the index. dashcamd writes with it. It is not safe for concurrent use.
type Writer struct {
	dataDir string
	chains  map[string]*segment.Writer
	ix      *index.Index
	now     func() time.Time
	// synced is when syncChains last ran, and written the chains appended to since.
	synced  time.Time
	written map[string]bool
}

// OpenWriter opens the store in dataDir for writing, creating it and its chains if needed; now
// picks the segment of each batch. It holds each chain's lock, so a second writer fails with
// segment.ErrLocked.
//
// It first brings the index level with the segments. A missing index, an index of another schema
// version, or one whose last event of a chain is not where the chain holds it is rebuilt. Records
// written after a chain's last indexed event, as when dashcamd stopped between the two writes, are
// indexed.
func OpenWriter(ctx context.Context, dataDir string, now func() time.Time) (*Writer, error) {
	w := &Writer{dataDir: dataDir, chains: map[string]*segment.Writer{}, now: now, written: map[string]bool{}}
	for _, c := range chains {
		segments, err := segment.Open(chainDir(dataDir, c), now)
		if err != nil {
			return nil, errors.Join(err, w.closeChains())
		}
		w.chains[c] = segments
	}
	ix, err := openIndex(ctx, dataDir)
	if err != nil {
		return nil, errors.Join(err, w.closeChains())
	}
	w.ix = ix
	return w, nil
}

// Append writes recs to the segments, then indexes the events, session records and pause records
// among them. A summary record is written to the segments and not indexed. If indexing fails, the
// records are already safe in the segments, and the next OpenWriter indexes them. It takes every
// record but retention records, which are written by Retain, which removes what they say it
// removed.
func (w *Writer) Append(ctx context.Context, recs ...chain.Record) error {
	for i, rec := range recs {
		switch rec.(type) {
		case *event.Event, *event.SessionRecord, *event.SummaryRecord, *event.PauseRecord:
		default:
			return fmt.Errorf("record %d: Append takes events, session, summary and pause records, not %T", i, rec)
		}
	}
	return w.append(ctx, recs...)
}

// Hosts returns up to limit of the distinct hosts the stored network events reached, so that
// dashcamd knows which hosts are not new.
func (w *Writer) Hosts(ctx context.Context, limit int) ([]string, error) {
	return w.ix.Hosts(ctx, limit)
}

// OpenPause returns the pause that no record has ended, and false when there is none.
func (w *Writer) OpenPause(ctx context.Context) (index.Pause, bool, error) {
	return w.ix.OpenPause(ctx)
}

// OpenSessions returns the last record of each session that has no end, the earliest started first.
// The records come from the segments, since the index keeps only some of their fields.
func (w *Writer) OpenSessions(ctx context.Context) ([]*event.SessionRecord, error) {
	first, err := w.ix.FirstOpenSession(ctx)
	if err != nil || first == "" {
		return nil, err
	}
	last := map[string]*event.SessionRecord{}
	err = scanChain(w.dataDir, mainChain, segment.Location{Segment: first}, func(_ segment.Location, line []byte) error {
		if rec, ok := decode(line).(*event.SessionRecord); ok {
			last[rec.ID] = rec
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read open sessions: %w", err)
	}
	maps.DeleteFunc(last, func(_ string, rec *event.SessionRecord) bool { return !rec.Ended.IsZero() })
	return slices.SortedFunc(maps.Values(last), func(a, b *event.SessionRecord) int {
		return cmp.Or(a.Started.Compare(b.Started), cmp.Compare(a.ID, b.ID))
	}), nil
}

// Close closes the index and the segments, and releases the store.
func (w *Writer) Close() error {
	return errors.Join(w.ix.Close(), w.closeChains())
}

func (w *Writer) closeChains() error {
	errs := make([]error, 0, len(w.chains))
	for _, segments := range w.chains {
		errs = append(errs, segments.Close())
	}
	return errors.Join(errs...)
}

// append writes each record to the chain chainOf names, each chain's records in one write, then
// indexes all of them in one transaction. When a chain's write fails, the records already written
// to the chains before it are still indexed.
func (w *Writer) append(ctx context.Context, recs ...chain.Record) error {
	byChain := map[string][]chain.Record{}
	for _, rec := range recs {
		c := chainOf(rec)
		byChain[c] = append(byChain[c], rec)
	}
	if err := w.syncChains(); err != nil {
		return err
	}
	b := index.Batch{Heads: map[string]index.Head{}}
	var err error
	for _, c := range chains {
		if len(byChain[c]) > 0 {
			if err = w.appendTo(c, byChain[c], &b); err != nil {
				break
			}
		}
	}
	if len(b.Heads) == 0 {
		return err
	}
	return errors.Join(err, w.ix.Write(ctx, b))
}

// syncChains syncs every chain once segment.SyncEvery has passed since the last time, before
// each chain's Append would sync it on its own. Each chain's segment would then flush the
// drive's cache; here only the last chain written to does, after the others passed their data to
// the drive, so the chains cost one flush, as one chain did.
func (w *Writer) syncChains() error {
	now := w.now()
	if since := now.Sub(w.synced); since >= 0 && since < segment.SyncEvery {
		return nil
	}
	var full *segment.Writer
	for _, c := range chains {
		if w.written[c] {
			full = w.chains[c]
		}
	}
	for _, c := range chains {
		if segments := w.chains[c]; segments != full {
			if err := segments.Sync(false); err != nil {
				return err
			}
		}
	}
	if full != nil {
		if err := full.Sync(true); err != nil {
			return err
		}
	}
	w.synced, w.written = now, map[string]bool{}
	return nil
}

// appendTo writes recs to chain c, and adds them and the chain's new head to b.
func (w *Writer) appendTo(c string, recs []chain.Record, b *index.Batch) error {
	segments := w.chains[c]
	locs, err := segments.Append(recs...)
	if err != nil {
		return err
	}
	w.written[c] = true
	for i, rec := range recs {
		locs[i].Segment = index.SegmentName(c, locs[i].Segment)
		addRecord(b, rec, locs[i])
	}
	last := locs[len(locs)-1]
	b.Heads[c] = index.Head{Hash: segments.Head(), Segment: last.Segment, Offset: last.Offset}
	return nil
}

func openIndex(ctx context.Context, dataDir string) (*index.Index, error) {
	if _, err := os.Stat(IndexPath(dataDir)); errors.Is(err, fs.ErrNotExist) {
		return rebuildAndOpen(ctx, dataDir)
	}
	ix, err := index.Open(ctx, IndexPath(dataDir))
	if errors.Is(err, index.ErrSchemaVersion) {
		return rebuildAndOpen(ctx, dataDir)
	}
	if err != nil {
		return nil, err
	}
	err = catchUp(ctx, ix, dataDir)
	if errors.Is(err, ErrIndexMismatch) {
		if err := ix.Close(); err != nil {
			return nil, err
		}
		return rebuildAndOpen(ctx, dataDir)
	}
	if err != nil {
		return nil, errors.Join(err, ix.Close())
	}
	return ix, nil
}

func rebuildAndOpen(ctx context.Context, dataDir string) (*index.Index, error) {
	if _, err := Rebuild(ctx, dataDir); err != nil {
		return nil, err
	}
	return index.Open(ctx, IndexPath(dataDir))
}

func catchUp(ctx context.Context, ix *index.Index, dataDir string) error {
	for _, c := range chains {
		if err := catchUpChain(ctx, ix, dataDir, c); err != nil {
			return fmt.Errorf("chain %q: %w", c, err)
		}
	}
	return nil
}

func catchUpChain(ctx context.Context, ix *index.Index, dataDir, c string) error {
	// Only the records after the chain's head, the last record indexed, can be missing.
	head, err := ix.Head(ctx, c)
	if err != nil {
		return err
	}
	from := segment.Location{Segment: head.Segment, Offset: head.Offset}
	x := &indexer{ix: ix, chain: c, head: head, indexed: head}
	seenHead := head.Hash == ""
	err = scanChain(dataDir, c, from, func(loc segment.Location, line []byte) error {
		if seenHead {
			return x.add(ctx, loc, line)
		}
		seenHead = true
		if hash, err := chain.HashOf(line); loc != from || err != nil || hash != head.Hash {
			return fmt.Errorf("%w: the head %s is not at %s offset %d", ErrIndexMismatch, head.Hash, from.Segment, from.Offset)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !seenHead {
		return fmt.Errorf("%w: the segments end before the head %s", ErrIndexMismatch, head.Hash)
	}
	return x.flush(ctx)
}
