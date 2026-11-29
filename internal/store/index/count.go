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

	out := make([]Group, 0, len(groups))
	for g, counts := range groups {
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

func countSQL(q Query, by GroupBy) (string, []any) {
	// Every grouping selects two key columns, so one Scan reads them all. The key columns lead
	// the indexes Gate 0 chose, so those indexes cover the count.
	keys := map[GroupBy]string{
		GroupAgent:   "agent, NULL",
		GroupModel:   "provider, model",
		GroupSession: "session_id, NULL",
	}[by]
	where, args := q.filters()
	var b strings.Builder
	b.WriteString("SELECT " + keys + ", level, COUNT(*) FROM events")
	if len(where) > 0 {
		b.WriteString(" WHERE " + strings.Join(where, " AND "))
	}
	b.WriteString(" GROUP BY " + strings.ReplaceAll(keys, ", NULL", "") + ", level")
	return b.String(), args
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
// fields the sessions table holds are set: ID, agent, models, workspace, start, end, worst score
// and event counts.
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
		started_at, ended_at, worst_score, counts FROM sessions`)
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

func scanSession(rows *sql.Rows) (event.SessionRecord, error) {
	var rec event.SessionRecord
	var version, vendor, models, workspace, counts sql.NullString
	var started int64
	var ended sql.NullInt64
	if err := rows.Scan(&rec.ID, &rec.Agent.Name, &version, &vendor, &models, &workspace,
		&started, &ended, &rec.WorstScore, &counts); err != nil {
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
	}{{models, &rec.Models}, {counts, &rec.Events}} {
		if !col.raw.Valid {
			continue
		}
		if err := json.Unmarshal([]byte(col.raw.String), col.into); err != nil {
			return rec, fmt.Errorf("decode session %s: %w", rec.ID, err)
		}
	}
	return rec, nil
}
