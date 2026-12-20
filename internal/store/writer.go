package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

// Writer records into the store: each batch goes to the segments of its chains first, then into
// the index. dashcamd writes with it. It is not safe for concurrent use.
type Writer struct {
	chains map[string]*segment.Writer
	ix     *index.Index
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
	w := &Writer{chains: map[string]*segment.Writer{}}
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

// Append writes recs to the segments, then indexes the events and the session records among
// them. A summary record is written to the segments and not indexed. If indexing fails, the
// records are already safe in the segments, and the next OpenWriter indexes them. It takes only
// events, session records and summary records: retention records are written by Retain, which
// removes what they say it removed.
func (w *Writer) Append(ctx context.Context, recs ...chain.Record) error {
	for i, rec := range recs {
		switch rec.(type) {
		case *event.Event, *event.SessionRecord, *event.SummaryRecord:
		default:
			return fmt.Errorf("record %d: Append takes events, session records and summary records, not %T", i, rec)
		}
	}
	return w.append(ctx, recs...)
}

// Hosts returns up to limit of the distinct hosts the stored network events reached, so that
// dashcamd knows which hosts are not new.
func (w *Writer) Hosts(ctx context.Context, limit int) ([]string, error) {
	return w.ix.Hosts(ctx, limit)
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

// append writes each record to the chain chainOf names.
func (w *Writer) append(ctx context.Context, recs ...chain.Record) error {
	for _, c := range chains {
		var in []chain.Record
		for _, rec := range recs {
			if chainOf(rec) == c {
				in = append(in, rec)
			}
		}
		if len(in) > 0 {
			if err := w.appendTo(ctx, c, in...); err != nil {
				return err
			}
		}
	}
	return nil
}

// appendTo writes recs to chain c, then indexes them.
func (w *Writer) appendTo(ctx context.Context, c string, recs ...chain.Record) error {
	segments := w.chains[c]
	locs, err := segments.Append(recs...)
	if err != nil {
		return err
	}
	var entries []index.Entry
	for i, rec := range recs {
		name := index.SegmentName(c, locs[i].Segment)
		var err error
		switch r := rec.(type) {
		case *event.Event:
			entries = append(entries, index.Entry{Event: r, Segment: name, Offset: locs[i].Offset})
		case *event.SessionRecord:
			err = w.ix.UpsertSession(ctx, r, name)
		case *event.RetentionRecord:
			err = w.ix.SetRetention(ctx, r, name)
		}
		if err != nil {
			return err
		}
	}
	return w.ix.InsertEvents(ctx, c, entries, segments.Head())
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
	// A chain's events are indexed in write order, so only records after its last indexed event
	// can be missing. Session summaries after it may be indexed already, and upserting one again
	// changes nothing.
	last, ok, err := ix.LastRow(ctx, c)
	if err != nil {
		return err
	}
	from := segment.Location{}
	if ok {
		from = segment.Location{Segment: last.Segment, Offset: last.Offset}
	}
	x := &indexer{ix: ix, chain: c}
	seenLast := !ok
	err = scanChain(dataDir, c, from, func(loc segment.Location, line []byte) error {
		if seenLast {
			return x.add(ctx, loc, line)
		}
		seenLast = true
		var rec struct {
			ID string `json:"id"`
		}
		if loc != from || json.Unmarshal(line, &rec) != nil || rec.ID != last.ID {
			return fmt.Errorf("%w: the record of event %s is not at %s offset %d", ErrIndexMismatch, last.ID, from.Segment, from.Offset)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !seenLast {
		return fmt.Errorf("%w: the segments end before event %s", ErrIndexMismatch, last.ID)
	}
	return x.flush(ctx)
}
