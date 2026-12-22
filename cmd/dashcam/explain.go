package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/bytesize"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/termcolor"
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
	related, err := r.EventsByID(ctx, ev.Related)
	if err != nil {
		return err
	}

	if format != outputTable {
		kept := slices.DeleteFunc(related, func(e *event.Event) bool { return e == nil })
		return writeObject(a.stdout, format, explanation{Event: ev, Related: kept})
	}
	if _, err := fmt.Fprintln(a.stdout, a.explainHeader(ev)); err != nil {
		return err
	}
	return writeFields(a.stdout, a.explainFields(ev, related), a.color)
}

func (a *app) explainHeader(ev *event.Event) string {
	level := termcolor.Paint(ev.Level.String(), levelColor[ev.Level], a.color)
	kind := termcolor.Paint(string(ev.Kind), termcolor.Cyan, a.color)
	return fmt.Sprintf("%s %d  %s  %s", level, ev.Score, kind, a.what(ev))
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
		{"Exit", optional(exitLine(ev.Proc.Exit))},
		{"Usage", optional(usageLine(ev.Proc.Exit, ev.Time))},
		{"Script", optional(scriptLine(ev.Proc))},
		{"File", optional(fileStatLine(ev.File))},
		{"Content", optional(contentLine(ev.File))},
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
	if s.Model != nil {
		parts = append(parts, modelLine(*s.Model))
	}
	if s.Workspace != "" {
		parts = append(parts, a.tilde(s.Workspace))
	}
	return strings.Join(parts, " · ")
}

// sourceNames say where a model was learned, the way explain shows it.
var sourceNames = map[string]string{
	event.SourceSessionFile: "session file", event.SourceCLIFlag: "command line", event.SourceAPIHost: "API host",
}

// modelLine names m with its provider and where it was learned, as
// "claude-opus-5-5 (anthropic, session file)", or "[openai] (API host)" when only the provider is
// known.
func modelLine(m event.Model) string {
	var notes []string
	if m.Name != "" && m.Provider != "" {
		notes = append(notes, m.Provider)
	}
	if m.Source != "" {
		notes = append(notes, cmp.Or(sourceNames[m.Source], m.Source))
	}
	line := modelName([]event.Model{m})
	if len(notes) == 0 {
		return line
	}
	return line + " (" + strings.Join(notes, ", ") + ")"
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

// exitLine shows how a process ended and how long it ran, as "code 3, ran 4.1 s"; "" for none.
func exitLine(e *event.Exit) string {
	if e == nil {
		return ""
	}
	var parts []string
	switch {
	case e.Code != nil:
		parts = append(parts, fmt.Sprintf("code %d", *e.Code))
	case e.Signal != 0:
		parts = append(parts, fmt.Sprintf("killed by signal %d", e.Signal))
	}
	if e.RunMS > 0 {
		parts = append(parts, "ran "+flowDuration(e.RunMS))
	}
	return strings.Join(parts, ", ")
}

// usageLine shows what a process used, as "cpu 1.2 s, peak memory 48 MiB, read 2 MiB, wrote 4 KiB",
// and says how long before the exit at exited the usage was read when it was not read at the exit.
func usageLine(e *event.Exit, exited time.Time) string {
	if e == nil {
		return ""
	}
	var parts []string
	if e.CPUMS > 0 {
		parts = append(parts, "cpu "+flowDuration(e.CPUMS))
	}
	for _, u := range []struct {
		label string
		n     int64
	}{{"peak memory", e.PeakMem}, {"read", e.DiskRead}, {"wrote", e.DiskWritten}} {
		if u.n > 0 {
			parts = append(parts, u.label+" "+bytesize.Format(u.n))
		}
	}
	if len(parts) > 0 && !e.SampledAt.IsZero() {
		parts = append(parts, "sampled "+relativeTime(e.SampledAt.Sub(exited)))
	}
	return strings.Join(parts, ", ")
}

// scriptLine says the session wrote the file the process runs; "" when it did not.
func scriptLine(p event.Proc) string {
	if !p.WrittenInSession {
		return ""
	}
	return "written in this session before it ran"
}

// fileStatLine shows a file's size, with its size before a write, permission bits and owner, as
// "1.4 KiB (was 1.2 KiB), mode 0644, uid 501 gid 20"; "" when the event has no stat.
func fileStatLine(f *event.File) string {
	if f == nil || f.Stat == nil {
		return ""
	}
	st := f.Stat
	size := bytesize.Format(st.Size)
	if f.SizeBefore != nil {
		size += " (was " + bytesize.Format(*f.SizeBefore) + ")"
	}
	return fmt.Sprintf("%s, mode %04o, uid %d gid %d", size, st.Mode&permBits, st.UID, st.GID)
}

// contentLine shows what a write left in a file: its digest or why it has none, its quarantine
// flag, and the lines by which the file differs from HEAD, as "sha256 9f86…, +12 −3 against HEAD".
func contentLine(f *event.File) string {
	if f == nil {
		return ""
	}
	var parts []string
	switch {
	case f.SHA256 != "":
		parts = append(parts, "sha256 "+f.SHA256)
	case f.HashSkipped != "":
		parts = append(parts, "not hashed: "+string(f.HashSkipped))
	}
	if f.Quarantined {
		parts = append(parts, "quarantined")
	}
	if f.Diff != nil {
		base := " against HEAD"
		if f.Diff.Base == event.DiffUntracked {
			base = ", not in git"
		}
		about := ""
		if f.Diff.Approx {
			about = "about "
		}
		parts = append(parts, fmt.Sprintf("%s+%d −%d%s", about, f.Diff.Added, f.Diff.Removed, base))
	}
	return strings.Join(parts, ", ")
}

// permBits are the permission, setuid, setgid and sticky bits of st_mode.
const permBits = 0o7777

// optional is a field's values: none for "", so writeFields leaves the field out.
func optional(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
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
