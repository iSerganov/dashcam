package main

import (
	"context"
	"fmt"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/index"
)

var groupings = map[string]index.GroupBy{
	"agent": index.GroupAgent, "model": index.GroupModel, "session": index.GroupSession,
}

// groupView is one --group-by row. Only the keys of the grouping are set.
type groupView struct {
	Agent    string            `json:"agent,omitempty"`
	Provider string            `json:"provider,omitempty"`
	Model    string            `json:"model,omitempty"`
	Session  string            `json:"session,omitempty"`
	Sessions int               `json:"sessions"`
	Events   event.LevelCounts `json:"events"`
}

// writeGroups counts the events q selects per level and per agent, model or session.
func (a *app) writeGroups(ctx context.Context, r *store.Reader, q index.Query, by index.GroupBy, format output) error {
	groups, err := r.Count(ctx, q, by)
	if err != nil {
		return err
	}
	if format != outputTable {
		views := make([]groupView, len(groups))
		for i, g := range groups {
			views[i] = groupView(g)
		}
		return writeJSON(a.stdout, format, views)
	}
	if len(groups) == 0 {
		_, err := fmt.Fprintln(a.stderr, noEventsMessage(q.Path))
		return err
	}
	return groupTable(groups, by).write(a.stdout, a.color)
}

// groupLayout is how --group-by shows one grouping: the headings and cells of its keys, and
// whether SESSIONS is a column. Grouped by session, each row is one session, so it is left out.
type groupLayout struct {
	keys         []string
	cells        func(g index.Group) []string
	withSessions bool
}

var groupLayouts = map[index.GroupBy]groupLayout{
	index.GroupAgent: {
		keys:         []string{colAgent},
		cells:        func(g index.Group) []string { return []string{orDash(g.Agent)} },
		withSessions: true,
	},
	index.GroupModel: {
		keys:         []string{"PROVIDER", colModel},
		cells:        func(g index.Group) []string { return []string{orDash(g.Provider), orDash(g.Model)} },
		withSessions: true,
	},
	index.GroupSession: {
		keys:  []string{"SESSION"},
		cells: func(g index.Group) []string { return []string{orDash(g.Session)} },
	},
}

// groupingOf reads --group-by: the grouping, and false when the flag is not set.
func groupingOf(v string) (by index.GroupBy, grouped bool, err error) {
	if v == "" {
		return 0, false, nil
	}
	by, err = pick("group-by", v, groupings)
	return by, err == nil, err
}

// groupTable shows a row per group: its key, how many sessions it spans, and its events per
// level, worst first.
func groupTable(groups []index.Group, by index.GroupBy) *table {
	layout := groupLayouts[by]
	t := &table{}
	for _, k := range layout.keys {
		t.cols = append(t.cols, column{name: k})
	}
	if layout.withSessions {
		t.cols = append(t.cols, column{name: "SESSIONS", right: true})
	}
	for _, name := range []string{"CRITICAL", "HIGH", "MEDIUM", "LOW", "INFO"} {
		t.cols = append(t.cols, column{name: name, right: true})
	}
	for _, g := range groups {
		var row []cell
		for _, text := range layout.cells(g) {
			row = append(row, cell{text: text})
		}
		if layout.withSessions {
			row = append(row, cell{text: thousands(g.Sessions)})
		}
		e := g.Events
		for _, n := range []int{e.Critical, e.High, e.Medium, e.Low, e.Info} {
			row = append(row, cell{text: thousands(n)})
		}
		t.rows = append(t.rows, row)
	}
	return t
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
