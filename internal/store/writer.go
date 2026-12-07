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

// Writer records into the store: each batch goes to the segments first, then into the index.
// dashcamd writes with it. It is not safe for concurrent use.
type Writer struct {
	segments *segment.Writer
	ix       *index.Index
}

// OpenWriter opens the store in dataDir for writing, creating it if needed; now picks the segment
// of each batch. It holds the store's lock, so a second writer fails with segment.ErrLocked.
//
// It first brings the index level with the segments. A missing index, an index of another schema
// version, or one whose last event is not where the segments hold it is rebuilt. Records written
// after the index's last event, as when dashcamd stopped between the two writes, are indexed.
func OpenWriter(ctx context.Context, dataDir string, now func() time.Time) (*Writer, error) {
	segments, err := segment.Open(EventsDir(dataDir), now)
	if err != nil {
		return nil, err
	}
	ix, err := openIndex(ctx, dataDir)
	if err != nil {
		return nil, errors.Join(err, segments.Close())
	}
	return &Writer{segments: segments, ix: ix}, nil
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
	return errors.Join(w.ix.Close(), w.segments.Close())
}

func (w *Writer) append(ctx context.Context, recs ...chain.Record) error {
	locs, err := w.segments.Append(recs...)
	if err != nil {
		return err
	}
	var entries []index.Entry
	for i, rec := range recs {
		var err error
		switch r := rec.(type) {
		case *event.Event:
			entries = append(entries, index.Entry{Event: r, Segment: locs[i].Segment, Offset: locs[i].Offset})
		case *event.SessionRecord:
			err = w.ix.UpsertSession(ctx, r, locs[i].Segment)
		case *event.RetentionRecord:
			err = w.ix.SetRetention(ctx, r, locs[i].Segment)
		}
		if err != nil {
			return err
		}
	}
	return w.ix.InsertEvents(ctx, entries, w.segments.Head())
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
	err = catchUp(ctx, ix, EventsDir(dataDir))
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

func catchUp(ctx context.Context, ix *index.Index, eventsDir string) error {
	// Events are indexed in write order, so only records after the last indexed event can be
	// missing. Session summaries after it may be indexed already, and upserting one again
	// changes nothing.
	last, ok, err := ix.LastRow(ctx)
	if err != nil {
		return err
	}
	from := segment.Location{}
	if ok {
		from = segment.Location{Segment: last.Segment, Offset: last.Offset}
	}
	x := &indexer{ix: ix}
	seenLast := !ok
	err = segment.ScanFrom(eventsDir, from, func(loc segment.Location, line []byte) error {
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
