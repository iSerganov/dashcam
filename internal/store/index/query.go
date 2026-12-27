package index

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

// ErrNoSessions is returned by LatestSession when the index holds no session.
var ErrNoSessions = errors.New("no sessions recorded")

// Sort orders the events a Query returns.
type Sort int

// The orders of dashcam query --sort.
const (
	// SortTime orders by event time.
	SortTime Sort = iota
	// SortLevel orders by level, then score, then time.
	SortLevel
)

// Query selects events the way dashcam query's options do. A zero field does not filter, and the
// CLI applies its own defaults (last 24 hours, LOW and above) before building a Query.
type Query struct {
	// Since and Until bound the event time; Until is exclusive.
	Since, Until time.Time
	Session      string
	Agent        string
	Provider     string
	// Model, Kind, Path and Host are globs, such as "gpt-5*", "net.*", "/Users/dev/.aws/*" or
	// "*.example.com". Host matches a network event's DNS name, else its remote address.
	Model       string
	Kind        string
	Path        string
	Host        string
	MinLevel    event.Level
	Unexplained bool
	Sort        Sort
	// Ascending returns the oldest or least severe first; the default is newest or worst first.
	Ascending bool
	// Limit is the page size; 0 means DefaultLimit. A walk over every match, as dashcam query
	// --all does, should use pages of a few thousand rows: a filter whose index does not give the
	// order, such as Agent sorted by level, sorts all its matches again for each page.
	Limit int
	// After continues from the last row of the previous page. It holds the row's SQLite rowid,
	// which a full VACUUM can renumber, so a walk must not span one.
	After *Row
}

// DefaultLimit is the page size of a Query whose Limit is 0, as for dashcam query --limit.
const DefaultLimit = 50

// Row is what the index holds about an event: enough to order and page it, and the location of
// its full record in the segments.
type Row struct {
	ID      string
	Time    time.Time
	Level   event.Level
	Score   int
	Segment string
	Offset  int64
	rowid   int64
}

// Query returns the rows of the events q selects, in q's order. Paging is by keyset: a page
// starts after the row in q.After, so pages never repeat or skip a row while inserts continue.
func (ix *Index) Query(ctx context.Context, q Query) ([]Row, error) {
	parts, err := ix.split(ctx, q)
	if err != nil {
		return nil, err
	}
	query, args := q.build(parts)
	return ix.rows(ctx, "query events", query, args...)
}

func (ix *Index) rows(ctx context.Context, what, query string, args ...any) ([]Row, error) {
	rows, err := ix.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()

	var out []Row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

const rowColumns = "rowid, id, ts, level, score, (SELECT name FROM segments WHERE segments.id = events.segment), offset"

func scanRow(row interface{ Scan(dest ...any) error }) (Row, error) {
	var r Row
	var ts int64
	if err := row.Scan(&r.rowid, &r.ID, &ts, &r.Level, &r.Score, &r.Segment, &r.Offset); err != nil {
		return Row{}, fmt.Errorf("read event row: %w", err)
	}
	r.Time = time.Unix(0, ts).UTC()
	return r, nil
}

// MaxRowid returns the rowid of the last row indexed, or 0 when there is none: the cursor that
// Inserted continues from.
func (ix *Index) MaxRowid(ctx context.Context) (int64, error) {
	var rowid int64
	if err := ix.db.QueryRowContext(ctx, "SELECT coalesce(max(rowid), 0) FROM events").Scan(&rowid); err != nil {
		return 0, fmt.Errorf("find last row: %w", err)
	}
	return rowid, nil
}

// Inserted returns the rows q's filters select among those inserted after the rowid after, up to
// and with through, in the order they were inserted. q's order and paging are ignored. Following
// rowids, not times, also returns an event older than one already returned, as a collector that
// delivers late writes it.
func (ix *Index) Inserted(ctx context.Context, q Query, after, through int64) ([]Row, error) {
	where, args := q.filters()
	where, args = append(where, "rowid > ?", "rowid <= ?"), append(args, after, through)
	return ix.rows(ctx, "follow events", "SELECT "+rowColumns+" FROM events WHERE "+
		strings.Join(where, " AND ")+" ORDER BY rowid", args...)
}

// FindID returns the rows of the events whose ID is id, or ends with it when it is shorter than
// a full ID: at most 10, so a short suffix cannot list the whole index. A suffix scans every ID.
func (ix *Index) FindID(ctx context.Context, id string) ([]Row, error) {
	cond := "id LIKE '%' || ? ESCAPE '\\'"
	if len(id) == idLength {
		cond = "id = ?"
	} else {
		id = likeEscaper.Replace(id)
	}
	return ix.rows(ctx, "find event "+id, "SELECT "+rowColumns+" FROM events WHERE "+cond+" ORDER BY id LIMIT 10", id)
}

// idLength is the length of a ULID, the ID of every event.
const idLength = 26

var likeEscaper = strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)

// Hosts returns up to limit of the distinct hosts network events reached, in no set order.
func (ix *Index) Hosts(ctx context.Context, limit int) ([]string, error) {
	rows, err := ix.db.QueryContext(ctx,
		`SELECT DISTINCT remote_host FROM events WHERE remote_host IS NOT NULL LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("read hosts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var hosts []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, fmt.Errorf("read hosts: %w", err)
		}
		hosts = append(hosts, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read hosts: %w", err)
	}
	return hosts, nil
}

// LatestSession returns the ID of the session that started last, for dashcam query --session
// latest. Of sessions that started at the same instant, it returns the one written last.
func (ix *Index) LatestSession(ctx context.Context) (string, error) {
	var id string
	err := ix.db.QueryRowContext(ctx,
		`SELECT id FROM sessions ORDER BY started_at DESC, rowid DESC LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNoSessions
	}
	if err != nil {
		return "", fmt.Errorf("find latest session: %w", err)
	}
	return id, nil
}

// maxParts is the most SELECTs that SQLite takes in one UNION ALL.
const maxParts = 500

// split returns conditions that cut the events q selects into parts that an index holds in time
// order, or nil when q is one part. SQLite merges such parts and stops at the end of the page.
// Without them it sorts every event of the session, agent or provider to find the newest few,
// since those indexes hold the level before the time, and the provider's the model as well.
func (ix *Index) split(ctx context.Context, q Query) ([]string, error) {
	if q.Sort != SortTime || q.Session == "" && q.Agent == "" && q.Provider == "" {
		return nil, nil
	}
	models := []string{""}
	if q.Session == "" && q.Agent == "" {
		var err error
		if models, err = ix.modelParts(ctx, q); err != nil {
			return nil, err
		}
	}
	var parts []string
	for level := q.MinLevel; level <= event.LevelCritical; level++ {
		for _, model := range models {
			parts = append(parts, fmt.Sprintf("%slevel = %d", model, level))
		}
	}
	if len(parts) > maxParts {
		return nil, nil
	}
	return parts, nil
}

// modelParts returns a condition for each model of q.Provider that q.Model matches, and one for
// events with no model when q.Model is empty. It seeks from one model to the next in the index,
// so its cost does not grow with the events.
func (ix *Index) modelParts(ctx context.Context, q Query) ([]string, error) {
	const provider = "provider = (SELECT id FROM strings WHERE value = ?1)"
	rows, err := ix.db.QueryContext(ctx, `
		WITH RECURSIVE models(id) AS (
			SELECT min(model) FROM events WHERE `+provider+`
			UNION ALL
			SELECT (SELECT min(model) FROM events WHERE `+provider+` AND model > models.id)
			FROM models WHERE models.id IS NOT NULL
		)
		SELECT id FROM models JOIN strings USING (id) WHERE ?2 = '' OR value GLOB ?2`, q.Provider, q.Model)
	if err != nil {
		return nil, fmt.Errorf("find models: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var parts []string
	if q.Model == "" {
		parts = append(parts, "model IS NULL AND ")
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read model: %w", err)
		}
		parts = append(parts, fmt.Sprintf("model = %d AND ", id))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("find models: %w", err)
	}
	return parts, nil
}

// build returns the SELECT for q's page, as a UNION ALL of one SELECT per part when there are any.
func (q Query) build(parts []string) (string, []any) {
	where, args := q.withoutBoundsBehindCursor().filters()
	if q.After != nil {
		cond, after := q.keyset()
		where, args = append(where, cond), append(args, after...)
	}
	sel := "SELECT " + rowColumns + " FROM events"
	if len(where) > 0 {
		sel += " WHERE " + strings.Join(where, " AND ")
	}
	var all []any
	selects := make([]string, 0, max(len(parts), 1))
	for _, part := range parts {
		selects, all = append(selects, sel+" AND "+part), append(all, args...)
	}
	if len(parts) == 0 {
		selects, all = append(selects, sel), args
	}
	limit := q.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	return strings.Join(selects, " UNION ALL ") + " ORDER BY " + q.order() + " LIMIT ?", append(all, limit)
}

func (q Query) filters() ([]string, []any) {
	var where []string
	var args []any
	add := func(cond string, arg ...any) {
		where = append(where, cond)
		args = append(args, arg...)
	}
	if !q.Since.IsZero() {
		add("ts >= ?", q.Since.UnixNano())
	}
	if !q.Until.IsZero() {
		add("ts < ?", q.Until.UnixNano())
	}
	const (
		named    = "(SELECT id FROM strings WHERE value = ?)"
		matching = "(SELECT id FROM strings WHERE value GLOB ?)"
	)
	for _, f := range []struct{ cond, value string }{
		{"session_id = " + named, q.Session}, {"agent = " + named, q.Agent}, {"provider = " + named, q.Provider},
		{"model IN " + matching, q.Model}, {"kind IN " + matching, q.Kind}, {"path GLOB ?", q.Path}, {"remote_host GLOB ?", q.Host},
	} {
		if f.value != "" {
			add(f.cond, f.value)
		}
	}
	if q.MinLevel > event.LevelInfo {
		add("level >= ?", int(q.MinLevel))
	}
	if q.Unexplained {
		add("tool_use_id IS NULL")
	}
	return where, args
}

// withoutBoundsBehindCursor drops the bound that the cursor is tighter than: Since for ascending
// time pages, Until for descending ones, and MinLevel for ascending level pages. SQLite seeks by
// one bound per side, and kept, the looser bound makes every page scan past all the earlier ones.
func (q Query) withoutBoundsBehindCursor() Query {
	switch {
	case q.After == nil:
	case q.Sort == SortTime && q.Ascending:
		q.Since = time.Time{}
	case q.Sort == SortTime:
		q.Until = time.Time{}
	case q.Ascending:
		q.MinLevel = event.LevelInfo
	}
	return q
}

func (q Query) keyset() (string, []any) {
	cmp := "<"
	if q.Ascending {
		cmp = ">"
	}
	a := q.After
	if q.Sort == SortLevel {
		return "(level, score, ts, rowid) " + cmp + " (?, ?, ?, ?)", []any{int(a.Level), a.Score, a.Time.UnixNano(), a.rowid}
	}
	return "(ts, rowid) " + cmp + " (?, ?)", []any{a.Time.UnixNano(), a.rowid}
}

func (q Query) order() string {
	// The sort keys end in rowid, which every SQLite index already ends in, so breaking ties
	// between equal times costs no extra sort.
	keys := []string{"ts", "rowid"}
	if q.Sort == SortLevel {
		keys = []string{"level", "score", "ts", "rowid"}
	}
	dir := " DESC"
	if q.Ascending {
		dir = " ASC"
	}
	return strings.Join(keys, dir+", ") + dir
}
