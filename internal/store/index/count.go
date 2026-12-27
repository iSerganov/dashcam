package index

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

// GroupBy names what Count groups events by, for dashcam query --group-by.
type GroupBy int

// The groupings of dashcam query --group-by.
const (
	GroupAgent GroupBy = iota
	GroupModel
	GroupSession
)

// Group is the per-level count of the events of one agent, model or session. Only the fields of
// the grouping are set; an empty one stands for events with no agent, model or session.
type Group struct {
	Agent    string
	Provider string
	Model    string
	Session  string
	// Sessions is how many sessions the group's events come from.
	Sessions int
	Events   event.LevelCounts
}

// Count counts the events q's filters select, per level and per agent, model or session. q's
// order and paging are ignored. Groups come with the most events first, then in key order.
func (ix *Index) Count(ctx context.Context, q Query, by GroupBy) ([]Group, error) {
	query, args := countSQL(q, by)
	rows, err := ix.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("count events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	groups := map[Group]*event.LevelCounts{}
	for rows.Next() {
		var key [2]sql.NullString
		var level event.Level
		var n int
		if err := rows.Scan(&key[0], &key[1], &level, &n); err != nil {
			return nil, fmt.Errorf("read event count: %w", err)
		}
		g := groupOf(by, key[0].String, key[1].String)
		if groups[g] == nil {
			groups[g] = &event.LevelCounts{}
		}
		groups[g].Add(level, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count events: %w", err)
	}

	sessions, err := ix.countSessions(ctx, q, by)
	if err != nil {
		return nil, err
	}
	out := make([]Group, 0, len(groups))
	for g, counts := range groups {
		g.Sessions = sessions[g]
		g.Events = *counts
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b Group) int {
		return cmp.Or(cmp.Compare(b.Events.Total, a.Events.Total),
			cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Provider, b.Provider),
			cmp.Compare(a.Model, b.Model), cmp.Compare(a.Session, b.Session))
	})
	return out, nil
}

// countSessions counts the distinct sessions of each group. Per-level counts cannot be summed
// into it, since a session has events at several levels, so it is a query of its own.
func (ix *Index) countSessions(ctx context.Context, q Query, by GroupBy) (map[Group]int, error) {
	query, args := groupSQL(q, by, "COUNT(DISTINCT session_id)", "")
	rows, err := ix.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("count sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := map[Group]int{}
	for rows.Next() {
		var key [2]sql.NullString
		var n int
		if err := rows.Scan(&key[0], &key[1], &n); err != nil {
			return nil, fmt.Errorf("read session count: %w", err)
		}
		out[groupOf(by, key[0].String, key[1].String)] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count sessions: %w", err)
	}
	return out, nil
}

// countSQL counts q's events per group and level.
func countSQL(q Query, by GroupBy) (string, []any) {
	return groupSQL(q, by, "level, SUM(COALESCE(count, 1))", ", level")
}

// groupSQL selects the group's two key columns and then what, grouped by the key and then by.
func groupSQL(q Query, by GroupBy, what, then string) (string, []any) {
	// Every grouping selects two key columns, so one Scan reads them all. The key columns lead
	// the indexes Gate 0 chose, so those indexes cover the count.
	keys := map[GroupBy]struct{ columns, values string }{
		GroupAgent:   {"agent", valueOf("agent") + ", NULL"},
		GroupModel:   {"provider, model", valueOf("provider") + ", " + valueOf("model")},
		GroupSession: {"session_id", valueOf("session_id") + ", NULL"},
	}[by]
	where, args := q.filters()
	var b strings.Builder
	b.WriteString("SELECT " + keys.values + ", " + what + " FROM events")
	if len(where) > 0 {
		b.WriteString(" WHERE " + strings.Join(where, " AND "))
	}
	b.WriteString(" GROUP BY " + keys.columns + then)
	return b.String(), args
}

// CountInserted counts the events at minLevel or above inserted after the rowid after, or that
// happened later than since. SQLite gives new rows the rowids of removed ones when retention
// removed the last rows, and since finds the events in those. Merged repeats all count.
func (ix *Index) CountInserted(ctx context.Context, minLevel event.Level, after int64, since time.Time) (int, error) {
	var n int
	if err := ix.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(COALESCE(count, 1)), 0) FROM events WHERE level >= ? AND (rowid > ? OR ts > ?)`,
		int(minLevel), after, since.UnixNano()).Scan(&n); err != nil {
		return 0, fmt.Errorf("count inserted events: %w", err)
	}
	return n, nil
}

// Newest returns the time of the latest event, zero when there is none.
func (ix *Index) Newest(ctx context.Context) (time.Time, error) {
	var newest sql.NullInt64
	if err := ix.db.QueryRowContext(ctx, "SELECT MAX(ts) FROM events").Scan(&newest); err != nil {
		return time.Time{}, fmt.Errorf("find newest event: %w", err)
	}
	if !newest.Valid {
		return time.Time{}, nil
	}
	return time.Unix(0, newest.Int64).UTC(), nil
}

// Stats is what the index holds, for dashcam status.
type Stats struct {
	// Events is the number of stored events, Observed the number they stand for: an event that
	// merged repeats counts for all of them.
	Events, Observed, Sessions int
	// Oldest and Newest are the earliest and latest event times; zero when there is no event.
	Oldest, Newest time.Time
	// Head is the hash of the main chain's last record indexed.
	Head string
}

// Stats counts the events and sessions, finds the oldest and newest event, and reads the head.
func (ix *Index) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	var oldest, newest sql.NullInt64
	if err := ix.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM events), (SELECT COALESCE(SUM(COALESCE(count, 1)), 0) FROM events),
		(SELECT COUNT(*) FROM sessions), (SELECT MIN(ts) FROM events), (SELECT MAX(ts) FROM events)`).Scan(&st.Events, &st.Observed, &st.Sessions, &oldest, &newest); err != nil {
		return Stats{}, fmt.Errorf("read index stats: %w", err)
	}
	if oldest.Valid {
		st.Oldest, st.Newest = time.Unix(0, oldest.Int64).UTC(), time.Unix(0, newest.Int64).UTC()
	}
	head, err := ix.Head(ctx, "")
	st.Head = head.Hash
	return st, err
}

func groupOf(by GroupBy, first, second string) Group {
	switch by {
	case GroupAgent:
		return Group{Agent: first}
	case GroupModel:
		return Group{Provider: first, Model: second}
	case GroupSession:
		return Group{Session: first}
	}
	return Group{}
}

// SessionFilter selects sessions for dashcam sessions. A zero field does not filter.
type SessionFilter struct {
	// Since keeps sessions that started at or after it.
	Since time.Time
	Agent string
	// Limit is the number of sessions; 0 returns all.
	Limit int
}

// Sessions returns the summaries of the sessions f selects, the latest started first. Only the
// fields the sessions table holds are set: ID, agent, models, workspace, start, end, worst score,
// event counts and network totals.
func (ix *Index) Sessions(ctx context.Context, f SessionFilter) ([]event.SessionRecord, error) {
	var where []string
	var args []any
	if !f.Since.IsZero() {
		where, args = append(where, "started_at >= ?"), append(args, f.Since.UnixNano())
	}
	if f.Agent != "" {
		where, args = append(where, "agent = ?"), append(args, f.Agent)
	}
	var b strings.Builder
	b.WriteString(`SELECT id, agent, agent_version, agent_vendor, models, workspace,
		started_at, ended_at, worst_score, counts, net FROM sessions`)
	if len(where) > 0 {
		b.WriteString(" WHERE " + strings.Join(where, " AND "))
	}
	b.WriteString(" ORDER BY started_at DESC")
	if f.Limit > 0 {
		b.WriteString(" LIMIT ?")
		args = append(args, f.Limit)
	}
	rows, err := ix.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []event.SessionRecord
	for rows.Next() {
		rec, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	return out, nil
}

// FirstOpenSession returns the first segment that holds the last record of a session with no end, or
// "" when every session ended.
func (ix *Index) FirstOpenSession(ctx context.Context) (string, error) {
	var name sql.NullString
	err := ix.db.QueryRowContext(ctx, `SELECT min(segments.name) FROM sessions
		JOIN segments ON segments.id = sessions.segment WHERE sessions.ended_at IS NULL`).Scan(&name)
	if err != nil {
		return "", fmt.Errorf("find open sessions: %w", err)
	}
	return name.String, nil
}

func scanSession(rows *sql.Rows) (event.SessionRecord, error) {
	var rec event.SessionRecord
	var version, vendor, models, workspace, counts, net sql.NullString
	var started int64
	var ended sql.NullInt64
	if err := rows.Scan(&rec.ID, &rec.Agent.Name, &version, &vendor, &models, &workspace,
		&started, &ended, &rec.WorstScore, &counts, &net); err != nil {
		return rec, fmt.Errorf("read session row: %w", err)
	}
	rec.RecordType = event.RecordTypeSession
	rec.Agent.Version, rec.Agent.Vendor, rec.Workspace = version.String, vendor.String, workspace.String
	rec.Started = time.Unix(0, started).UTC()
	if ended.Valid {
		rec.Ended = time.Unix(0, ended.Int64).UTC()
	}
	for _, col := range []struct {
		raw  sql.NullString
		into any
	}{{models, &rec.Models}, {counts, &rec.Events}, {net, &rec.Net}} {
		if !col.raw.Valid {
			continue
		}
		if err := json.Unmarshal([]byte(col.raw.String), col.into); err != nil {
			return rec, fmt.Errorf("decode session %s: %w", rec.ID, err)
		}
	}
	return rec, nil
}
