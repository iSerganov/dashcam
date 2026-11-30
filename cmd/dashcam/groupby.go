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
		_, err := fmt.Fprintln(a.stderr, "no events match")
		return err
	}
	return groupTable(groups, by).write(a.stdout, a.color)
}

// groupTable shows a row per group: its key, how many sessions it spans, and its events per
// level, worst first. Grouped by session, each row is one session, so SESSIONS is left out.
func groupTable(groups []index.Group, by index.GroupBy) *table {
	keys := map[index.GroupBy][]string{
		index.GroupAgent: {colAgent}, index.GroupModel: {"PROVIDER", colModel}, index.GroupSession: {"SESSION"},
	}[by]
	t := &table{}
	for _, k := range keys {
		t.cols = append(t.cols, column{name: k})
	}
	if by != index.GroupSession {
		t.cols = append(t.cols, column{name: "SESSIONS", right: true})
	}
	for _, name := range []string{"CRITICAL", "HIGH", "MEDIUM", "LOW", "INFO"} {
		t.cols = append(t.cols, column{name: name, right: true})
	}
	for _, g := range groups {
		row := map[index.GroupBy][]cell{
			index.GroupAgent:   {{text: orDash(g.Agent)}},
			index.GroupModel:   {{text: orDash(g.Provider)}, {text: orDash(g.Model)}},
			index.GroupSession: {{text: orDash(g.Session)}},
		}[by]
		if by != index.GroupSession {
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
