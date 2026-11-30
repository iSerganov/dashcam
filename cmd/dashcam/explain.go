package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
)

// minIDSuffix is the fewest last characters of an event ID that explain takes in place of it.
const minIDSuffix = 6

// fullTime is how explain and status show a single time.
const fullTime = "2006-01-02 15:04:05 MST"

func newExplainCmd(a *app) *cobra.Command {
	format := outputTable
	cmd := &cobra.Command{
		Use:   "explain <event-id>",
		Short: "Show why an event got its score: session, process chain, tool call, rules, reasons and related events",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.explain(cmd.Context(), args[0], format)
		},
	}
	cmd.Flags().Var(&format, "output", "table, json or ndjson")
	return cmd
}

// explanation is what explain prints as JSON: the event, and the related events still stored.
type explanation struct {
	Event   *event.Event   `json:"event"`
	Related []*event.Event `json:"related"`
}

func (a *app) explain(ctx context.Context, id string, format output) (err error) {
	id = strings.ToUpper(id)
	if len(id) < minIDSuffix {
		return fmt.Errorf("%w %q: give the event ID or at least its last %d characters", errBadValue, id, minIDSuffix)
	}
	r, err := a.openReader(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	ev, err := r.Event(ctx, id)
	if err != nil {
		return err
	}
	related, err := relatedEvents(ctx, r, ev)
	if err != nil {
		return err
	}

	if format != outputTable {
		kept := slices.DeleteFunc(slices.Clone(related), func(e *event.Event) bool { return e == nil })
		return writeObject(a.stdout, format, explanation{Event: ev, Related: kept})
	}
	if _, err := fmt.Fprintln(a.stdout, a.explainHeader(ev)); err != nil {
		return err
	}
	return writeFields(a.stdout, a.explainFields(ev, related))
}

// relatedEvents reads each of ev's related events, with nil for one retention removed.
func relatedEvents(ctx context.Context, r *store.Reader, ev *event.Event) ([]*event.Event, error) {
	related := make([]*event.Event, len(ev.Related))
	for i, id := range ev.Related {
		rel, err := r.Event(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNoEvent) {
			return nil, err
		}
		related[i] = rel
	}
	return related, nil
}

func (a *app) explainHeader(ev *event.Event) string {
	level := ev.Level.String()
	if c := levelColor[ev.Level]; a.color && c != "" {
		level = c + level + colorReset
	}
	return fmt.Sprintf("%s %d  %s  %s", level, ev.Score, ev.Kind, a.what(ev))
}

func (a *app) explainFields(ev *event.Event, related []*event.Event) []field {
	rel := make([]string, len(related))
	for i, r := range related {
		if r == nil {
			rel[i] = ev.Related[i] + "  no longer stored"
			continue
		}
		rel[i] = fmt.Sprintf("%s  %s, %s", r.Kind, a.what(r), relativeTime(r.Time.Sub(ev.Time)))
	}
	return []field{
		{"ID", []string{ev.ID}},
		{"Time", []string{ev.Time.In(a.loc).Format(fullTime)}},
		{"Session", []string{a.sessionLine(ev.Session)}},
		{"Process", []string{processChain(ev.Proc)}},
		{"Intent", []string{a.intentLine(ev.Intent)}},
		{"Rules", ev.Rules},
		{"Reasons", ev.Reasons},
		{"Related", rel},
	}
}

func (a *app) sessionLine(s *event.Session) string {
	if s == nil {
		return "none (not in an agent session)"
	}
	parts := []string{s.ID, strings.TrimSpace(s.Agent.Name + " " + s.Agent.Version)}
	if m := s.Model; m != nil && m.Name != "" {
		parts = append(parts, m.Name+" ("+m.Provider+")")
	} else if m != nil {
		parts = append(parts, "["+m.Provider+"]")
	}
	if s.Workspace != "" {
		parts = append(parts, a.tilde(s.Workspace))
	}
	return strings.Join(parts, " · ")
}

// processChain shows the process and its ancestors up to the agent, as "node (48961) ← zsh (48890)".
func processChain(p event.Proc) string {
	if len(p.Lineage) == 0 {
		return fmt.Sprintf("%s (%d)", p.Exe, p.PID)
	}
	links := make([]string, len(p.Lineage))
	for i, l := range p.Lineage {
		if sp := strings.LastIndex(l, " "); sp >= 0 {
			l = l[:sp] + " (" + l[sp+1:] + ")"
		}
		links[i] = l
	}
	return strings.Join(links, " ← ")
}

func (a *app) intentLine(in *event.Intent) string {
	if in == nil {
		return "none (unexplained)"
	}
	s := in.Tool
	if in.Input != "" {
		s += fmt.Sprintf(" %q", in.Input)
	}
	if !in.Window[0].IsZero() {
		s += ", " + in.Window[0].In(a.loc).Format(time.TimeOnly) + "–" + in.Window[1].In(a.loc).Format(time.TimeOnly)
	}
	return s
}

// relativeTime says how long before or after an event another one came, to the second.
func relativeTime(d time.Duration) string {
	switch r := d.Abs().Round(time.Second); {
	case r == 0:
		return "at the same time"
	case d < 0:
		return r.String() + " earlier"
	default:
		return r.String() + " later"
	}
}
