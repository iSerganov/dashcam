package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/bytesize"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/index"
)

type sessionsOptions struct {
	since  string
	agent  string
	limit  int
	output output
}

func newSessionsCmd(a *app) *cobra.Command {
	o := sessionsOptions{since: "24h", limit: 20, output: outputTable}
	cmd := &cobra.Command{
		Use:   "sessions",
		Short: "List agent sessions with their agent, model, workspace, start, events and worst level",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.sessions(cmd.Context(), o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.since, "since", o.since, "sessions started since: a duration such as 2h or 7d, an RFC 3339 time, or a date")
	f.StringVar(&o.agent, "agent", "", "only the sessions of this agent, such as claude-code")
	f.IntVar(&o.limit, "limit", o.limit, "most sessions to list, latest first; 0 lists all")
	f.Var(&o.output, "output", "table, json or ndjson")
	return cmd
}

func (a *app) sessions(ctx context.Context, o sessionsOptions) (err error) {
	since, err := parseTime(o.since, a.now(), a.loc)
	if err != nil {
		return err
	}
	r, err := a.openReader(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	a.warnSizeCap(ctx, r)
	list, err := r.Sessions(ctx, index.SessionFilter{Since: since, Agent: o.agent, Limit: o.limit})
	if err != nil {
		return err
	}

	if o.output != outputTable {
		views := make([]sessionView, len(list))
		for i, s := range list {
			views[i] = newSessionView(s)
		}
		return writeJSON(a.stdout, o.output, views)
	}
	if len(list) == 0 {
		_, err = fmt.Fprintln(a.stderr, "no sessions started in this window")
		return err
	}
	return a.sessionTable(list).write(a.stdout, a.color)
}

// sessionView is what the index holds about a session. The other fields of a session summary
// are only in the segments, so they are left out rather than shown as zero.
type sessionView struct {
	ID         string            `json:"id"`
	Agent      event.Agent       `json:"agent"`
	Models     []event.Model     `json:"models,omitempty"`
	Workspace  string            `json:"workspace"`
	Started    time.Time         `json:"started"`
	Ended      time.Time         `json:"ended,omitzero"`
	Events     event.LevelCounts `json:"events"`
	Net        event.NetTotals   `json:"net"`
	WorstScore int               `json:"worst_score"`
	WorstLevel event.Level       `json:"worst_level"`
}

func newSessionView(s event.SessionRecord) sessionView {
	return sessionView{
		ID: s.ID, Agent: s.Agent, Models: s.Models, Workspace: s.Workspace,
		Started: s.Started, Ended: s.Ended, Events: s.Events, Net: s.Net,
		WorstScore: s.WorstScore, WorstLevel: event.LevelOf(s.WorstScore),
	}
}

func (a *app) sessionTable(list []event.SessionRecord) *table {
	starts := make([]time.Time, len(list))
	for i, s := range list {
		starts[i] = s.Started
	}
	layout := a.timeLayout(starts, "15:04")
	t := &table{cols: []column{
		{name: "SESSION"}, {name: colAgent}, {name: colModel}, {name: "WORKSPACE"},
		{name: "START"}, {name: "EVENTS", right: true}, {name: "NET"}, {name: "WORST"},
	}}
	for _, s := range list {
		level := event.LevelOf(s.WorstScore)
		worst := level.String()
		if level > event.LevelInfo {
			worst += " " + strconv.Itoa(s.WorstScore)
		}
		t.rows = append(t.rows, []cell{
			{text: s.ID},
			{text: strings.TrimSpace(s.Agent.Name + " " + s.Agent.Version)},
			{text: modelName(s.Models)},
			{text: a.tilde(s.Workspace)},
			{text: s.Started.In(a.loc).Format(layout)},
			{text: thousands(s.Events.Total)},
			{text: netTotals(s.Net)},
			{text: worst, color: levelColor[level]},
		})
	}
	return t
}

// netTotals sums up a session's network use, or "-" when it reached no host.
func netTotals(n event.NetTotals) string {
	if n.Hosts == 0 && n.BytesOut == 0 && n.BytesIn == 0 {
		return "-"
	}
	hosts := "hosts"
	if n.Hosts == 1 {
		hosts = "host"
	}
	return fmt.Sprintf("%d %s ↑%s ↓%s", n.Hosts, hosts, bytesize.Format(n.BytesOut), bytesize.Format(n.BytesIn))
}

// modelName names the session's first named model, or the first provider in brackets when no
// model is named, and adds how many more entries the session lists, as "claude-opus-5-5 +2". The
// first named model is usually the main conversation's, since a subagent's or a later switch's is
// listed after it.
func modelName(models []event.Model) string {
	if len(models) == 0 {
		return "-"
	}
	named := slices.IndexFunc(models, func(have event.Model) bool { return have.Name != "" })
	m := models[max(named, 0)]
	name := cmp.Or(m.Name, "["+m.Provider+"]")
	if len(models) > 1 {
		name += " +" + strconv.Itoa(len(models)-1)
	}
	return name
}
