package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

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

// Retention returns the latest retention record, nil when there has been none, and the latest
// record the size cap caused in each chain, lowest level first. When a cut's HistoryFrom is later
// than its chain's Retention.Period allows, the UI must tell the user the size cap shortened
// that chain's history.
func (r *Reader) Retention(ctx context.Context) (latest *event.RetentionRecord, cuts []event.RetentionRecord, err error) {
	latest, cuts, err = r.ix.Retention(ctx)
	slices.SortStableFunc(cuts, func(a, b event.RetentionRecord) int {
		return slices.Index(chains, a.Chain) - slices.Index(chains, b.Chain)
	})
	return latest, cuts, err
}

// Sessions returns the summaries of the sessions f selects, the latest started first.
func (r *Reader) Sessions(ctx context.Context, f index.SessionFilter) ([]event.SessionRecord, error) {
	return r.ix.Sessions(ctx, f)
}

// Pauses returns the pauses that overlap from through to, oldest first.
func (r *Reader) Pauses(ctx context.Context, from, to time.Time) ([]index.Pause, error) {
	return r.ix.Pauses(ctx, from, to)
}

// LatestSession returns the ID of the session that started last, or index.ErrNoSessions.
func (r *Reader) LatestSession(ctx context.Context) (string, error) {
	return r.ix.LatestSession(ctx)
}

// Count counts the events q's filters select, per level and per agent, model or session.
func (r *Reader) Count(ctx context.Context, q index.Query, by index.GroupBy) ([]index.Group, error) {
	return r.ix.Count(ctx, q, by)
}

// CountStoredAfter counts the events at minLevel or above stored after the Follow cursor after, or that
// happened later than since.
func (r *Reader) CountStoredAfter(ctx context.Context, minLevel event.Level, after int64, since time.Time) (int, error) {
	return r.ix.CountInserted(ctx, minLevel, after, since)
}

// Newest returns the time of the latest event, zero when there is none.
func (r *Reader) Newest(ctx context.Context) (time.Time, error) {
	return r.ix.Newest(ctx)
}

// Stats returns the counts, the time span and the chain head the index holds.
func (r *Reader) Stats(ctx context.Context) (index.Stats, error) {
	return r.ix.Stats(ctx)
}

// Events returns the page of events q selects, with each event's full record from the segments.
func (r *Reader) Events(ctx context.Context, q index.Query) (Page, error) {
	rows, err := r.ix.Query(ctx, q)
	if err != nil {
		return Page{}, err
	}
	page := Page{}
	if page.Events, err = r.records(rows); err != nil {
		return Page{}, err
	}
	if q.Limit > 0 && len(rows) == q.Limit {
		page.Next = &rows[len(rows)-1]
	}
	return page, nil
}

// followTries is how often Follow reads again when retention removes a segment under it: the
// index no longer lists the rows of a removed segment, so the second read succeeds.
const followTries = 2

// Follow returns the events q's filters select among those indexed after cursor, in the order
// they were indexed, and the cursor to pass next time. A cursor of 0 starts at the first event.
// A Reader that is Immutable never sees new events, so a caller following them reopens it.
func (r *Reader) Follow(ctx context.Context, q index.Query, cursor int64) ([]*event.Event, int64, error) {
	last, err := r.ix.MaxRowid(ctx)
	if err != nil || last == cursor {
		return nil, cursor, err
	}
	if last < cursor {
		// Retention removed every row and new ones were numbered from 1 again.
		cursor = 0
	}
	var events []*event.Event
	for range followTries {
		var rows []index.Row
		if rows, err = r.ix.Inserted(ctx, q, cursor, last); err != nil {
			return nil, cursor, err
		}
		if events, err = r.records(rows); !errors.Is(err, ErrRemoved) {
			break
		}
	}
	if err != nil {
		return nil, cursor, err
	}
	return events, last, nil
}

// Cursor returns the Follow cursor after every event indexed so far.
func (r *Reader) Cursor(ctx context.Context) (int64, error) {
	return r.ix.MaxRowid(ctx)
}

// Immutable reports whether the Reader was opened while no writer ran, so it cannot see later
// writes.
func (r *Reader) Immutable() bool {
	return r.ix.Immutable()
}

// Event returns the event whose ID is id or ends with it. It returns ErrNoEvent when no event
// matches, and an *AmbiguousIDError when more than one does.
func (r *Reader) Event(ctx context.Context, id string) (*event.Event, error) {
	rows, err := r.ix.FindID(ctx, id)
	if err != nil {
		return nil, err
	}
	switch len(rows) {
	case 0:
		return nil, fmt.Errorf("%w: %s", ErrNoEvent, id)
	case 1:
		evs, err := r.records(rows)
		if err != nil {
			return nil, err
		}
		return evs[0], nil
	}
	return nil, newAmbiguousIDError(id, rows)
}

func newAmbiguousIDError(id string, rows []index.Row) *AmbiguousIDError {
	amb := &AmbiguousIDError{ID: id}
	for _, row := range rows {
		amb.Matches = append(amb.Matches, row.ID)
	}
	return amb
}

// EventsByID reads the events with the given IDs in one pass over the segments. The result has an
// entry per ID, nil for one that is no longer stored, since retention removes old events.
func (r *Reader) EventsByID(ctx context.Context, ids []string) ([]*event.Event, error) {
	var rows []index.Row
	at := make([]int, 0, len(ids))
	for i, id := range ids {
		found, err := r.ix.FindID(ctx, id)
		if err != nil {
			return nil, err
		}
		if len(found) > 1 {
			return nil, newAmbiguousIDError(id, found)
		}
		if len(found) == 1 {
			rows = append(rows, found[0])
			at = append(at, i)
		}
	}
	evs, err := r.records(rows)
	if err != nil {
		return nil, err
	}
	out := make([]*event.Event, len(ids))
	for i, ev := range evs {
		out[at[i]] = ev
	}
	return out, nil
}

// ErrNoEvent is returned by Reader.Event when no event has the ID asked for.
var ErrNoEvent = errors.New("no event has this ID")

// AmbiguousIDError is returned by Reader.Event when an ID suffix ends more than one event ID.
type AmbiguousIDError struct {
	ID string
	// Matches holds up to 10 of the IDs it ends.
	Matches []string
}

func (e *AmbiguousIDError) Error() string {
	return fmt.Sprintf("%s ends more than one event ID: %s", e.ID, strings.Join(e.Matches, ", "))
}

// records reads the full record of each row from the segments.
func (r *Reader) records(rows []index.Row) ([]*event.Event, error) {
	locs := make([]segment.Location, len(rows))
	for i, row := range rows {
		locs[i] = segment.Location{Segment: row.Segment, Offset: row.Offset}
	}
	lines, err := r.segments.Read(locs)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %w", ErrRemoved, err)
	}
	if err != nil {
		return nil, err
	}

	events := make([]*event.Event, len(rows))
	for i, line := range lines {
		ev := &event.Event{}
		if err := json.Unmarshal(line, ev); err != nil {
			return nil, fmt.Errorf("decode record of event %s: %w", rows[i].ID, err)
		}
		if ev.ID != rows[i].ID {
			return nil, fmt.Errorf("%w: row of event %s points at record %s", ErrIndexMismatch, rows[i].ID, ev.ID)
		}
		events[i] = ev
	}
	return events, nil
}
