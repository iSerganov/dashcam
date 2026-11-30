package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

// Errors that Reader.Events wraps.
var (
	// ErrIndexMismatch is returned when an index row points at a record that is not its event,
	// which means the index no longer matches the segments and must be rebuilt.
	ErrIndexMismatch = errors.New("index does not match the segments")
	// ErrRemoved is returned when retention removed a segment after the index pointed at it.
	// Reading the page again returns the events still kept.
	ErrRemoved = errors.New("a segment was removed by retention while the page was read")
)

// Reader answers queries with full records: the index finds the events, and the segments hold
// them. It only reads, so dashcam can use it while dashcamd writes, and an admin can use it on a
// store they cannot write.
type Reader struct {
	ix       *index.Index
	segments *segment.Reader
}

// Page is one page of events, and where the next page starts.
type Page struct {
	Events []*event.Event
	// Next is the index.Query.After of the next page, or nil when this page is the last.
	Next *index.Row
}

// OpenReader opens the store in dataDir for reading.
func OpenReader(ctx context.Context, dataDir string) (*Reader, error) {
	ix, err := index.OpenReadOnly(ctx, IndexPath(dataDir))
	if err != nil {
		return nil, err
	}
	segments, err := segment.NewReader(EventsDir(dataDir))
	if err != nil {
		return nil, errors.Join(err, ix.Close())
	}
	return &Reader{ix: ix, segments: segments}, nil
}

// Close releases the index and the segments.
func (r *Reader) Close() error {
	return errors.Join(r.ix.Close(), r.segments.Close())
}

// Retention returns the latest retention record, and the latest one the size cap caused; each is
// nil when there has been none. When bySize is not nil and its HistoryFrom is later than the
// retention period allows, the UI must tell the user the size cap shortened the history.
func (r *Reader) Retention(ctx context.Context) (latest, bySize *event.RetentionRecord, err error) {
	return r.ix.Retention(ctx)
}

// Sessions returns the summaries of the sessions f selects, the latest started first.
func (r *Reader) Sessions(ctx context.Context, f index.SessionFilter) ([]event.SessionRecord, error) {
	return r.ix.Sessions(ctx, f)
}

// LatestSession returns the ID of the session that started last, or index.ErrNoSessions.
func (r *Reader) LatestSession(ctx context.Context) (string, error) {
	return r.ix.LatestSession(ctx)
}

// Events returns the page of events q selects, with each event's full record from the segments.
func (r *Reader) Events(ctx context.Context, q index.Query) (Page, error) {
	rows, err := r.ix.Query(ctx, q)
	if err != nil {
		return Page{}, err
	}
	locs := make([]segment.Location, len(rows))
	for i, row := range rows {
		locs[i] = segment.Location{Segment: row.Segment, Offset: row.Offset}
	}
	lines, err := r.segments.Read(locs)
	if errors.Is(err, fs.ErrNotExist) {
		return Page{}, fmt.Errorf("%w: %w", ErrRemoved, err)
	}
	if err != nil {
		return Page{}, err
	}

	page := Page{Events: make([]*event.Event, len(rows))}
	for i, line := range lines {
		ev := &event.Event{}
		if err := json.Unmarshal(line, ev); err != nil {
			return Page{}, fmt.Errorf("decode record of event %s: %w", rows[i].ID, err)
		}
		if ev.ID != rows[i].ID {
			return Page{}, fmt.Errorf("%w: row of event %s points at record %s", ErrIndexMismatch, rows[i].ID, ev.ID)
		}
		page.Events[i] = ev
	}
	if q.Limit > 0 && len(rows) == q.Limit {
		page.Next = &rows[len(rows)-1]
	}
	return page, nil
}
