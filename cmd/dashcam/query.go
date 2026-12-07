package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/termcolor"
)

var errNoHome = errors.New("no home folder to expand ~/ in")

const (
	maxLimit  = 10_000
	readTries = 3
)

type eventReader interface {
	Events(ctx context.Context, q index.Query) (store.Page, error)
}

// The default --sort and --order, the only ones --follow takes.
const (
	sortTime  = "time"
	orderDesc = "desc"
)

var (
	sorts  = map[string]index.Sort{sortTime: index.SortTime, "level": index.SortLevel}
	orders = map[string]bool{orderDesc: false, "asc": true}
)

type queryOptions struct {
	since, until                    string
	session, agent, provider, model string
	kind, path, host                string
	minLevel, sort, order, groupBy  string
	unexplained, all, follow        bool
	limit                           int
	output                          output
}

func newQueryCmd(a *app) *cobra.Command {
	cmd, o := newListingCmd(a, "query", "List the events that match the filters, newest or worst first", false)
	f := cmd.Flags()
	f.StringVar(&o.until, "until", "", "events before: a duration, an RFC 3339 time, or a date")
	f.StringVar(&o.sort, "sort", o.sort, "time or level")
	f.StringVar(&o.order, "order", o.order, "desc for newest or worst first, asc for oldest or least severe first")
	f.BoolVar(&o.all, "all", false, "list every matching event")
	f.StringVar(&o.groupBy, "group-by", "", "count the events per level by agent, model or session instead of listing them")
	f.BoolVar(&o.follow, "follow", false, "after the latest events, show each new one as it is recorded, until Ctrl-C")
	cmd.MarkFlagsMutuallyExclusive("limit", "all")
	for _, listing := range []string{"limit", "all", "sort", "order"} {
		cmd.MarkFlagsMutuallyExclusive("group-by", listing)
	}
	return cmd
}

// newListingCmd returns a command that lists events, with the flags that filter them, and the
// options those flags fill. With follow set, it keeps listing new events until it is stopped.
func newListingCmd(a *app, use, short string, follow bool) (*cobra.Command, *queryOptions) {
	o := &queryOptions{
		since: "24h", minLevel: "LOW", sort: sortTime, order: orderDesc,
		limit: index.DefaultLimit, output: outputTable, follow: follow,
	}
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if o.session != "" && !cmd.Flags().Changed("since") {
				o.since = ""
			}
			return a.query(cmd.Context(), *o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.since, "since", o.since, "events since: a duration such as 2h or 7d, an RFC 3339 time, or a date; --session drops the default")
	f.StringVar(&o.session, "session", "", "only the events of this session, or of the latest one with latest")
	f.StringVar(&o.agent, "agent", "", "only the events of this agent, such as claude-code")
	f.StringVar(&o.provider, "provider", "", "only the events of this model provider, such as anthropic")
	f.StringVar(&o.model, "model", "", "only the events of the models matching this glob, such as 'gpt-5*'")
	f.StringVar(&o.kind, "kind", "", "only the events of the kinds matching this glob, such as 'net.*'")
	f.StringVar(&o.path, "path", "", "only the events on the paths matching this glob, such as '~/.aws/*'; /tmp, /var and /etc mean their /private twins")
	f.StringVar(&o.host, "host", "", "only the network events to the hosts matching this glob, such as '*.example.com' or '198.51.100.*'")
	f.StringVar(&o.minLevel, "min-level", o.minLevel, "only the events at this level or above: INFO, LOW, MEDIUM, HIGH or CRITICAL")
	f.BoolVar(&o.unexplained, "unexplained", false, "only the events no tool call explains")
	f.IntVar(&o.limit, "limit", o.limit, fmt.Sprintf("most events to list, up to %d", maxLimit))
	f.Var(&o.output, "output", "table, json or ndjson")
	return cmd, o
}

func (a *app) query(ctx context.Context, o queryOptions) (err error) {
	q, err := a.eventQuery(o)
	if err != nil {
		return err
	}
	if o.follow {
		if err := checkFollow(o); err != nil {
			return err
		}
	}
	by, grouped, err := groupingOf(o.groupBy)
	if err != nil {
		return err
	}
	r, err := a.openReader(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	a.warnSizeCap(ctx, r)
	if q.Session, err = sessionID(ctx, r, o.session); err != nil {
		return err
	}
	if grouped {
		return a.writeGroups(ctx, r, q, by, o.output)
	}
	if o.follow {
		return a.follow(ctx, &r, q, o)
	}
	return a.writeEvents(ctx, r, q, o)
}

// writeEvents lists the events q selects: one page, or with --all every page. The table lines
// its columns up over every row, so it keeps them all; JSON streams.
func (a *app) writeEvents(ctx context.Context, r *store.Reader, q index.Query, o queryOptions) (err error) {
	var events []*event.Event
	emit := func(ev *event.Event) error { events = append(events, ev); return nil }
	out := &jsonWriter{w: a.stdout, format: o.output}
	if o.output != outputTable {
		emit = func(ev *event.Event) error { return out.write(ev) }
	}
	more := false
	if o.all {
		err = writeAll(ctx, r, q, emit)
	} else {
		more, err = writePage(ctx, r, q, emit)
	}
	if err != nil {
		return err
	}
	if o.output != outputTable {
		err = out.close()
	} else {
		err = a.writeEventTable(events, q.Path)
	}
	if err == nil && more {
		_, err = fmt.Fprintln(a.stderr, "more events match: use --limit or --all")
	}
	return err
}

func (a *app) writeEventTable(events []*event.Event, path string) error {
	if len(events) == 0 {
		_, err := fmt.Fprintln(a.stderr, noEventsMessage(path))
		return err
	}
	return a.eventTable(events).write(a.stdout, a.color)
}

// eventTable shows one event a row. AGENT and MODEL are shown only when the events come from more
// than one session.
func (a *app) eventTable(events []*event.Event) *table {
	spans := false
	for _, ev := range events {
		spans = spans || sessionOf(ev) != sessionOf(events[0])
	}
	t := &table{cols: eventColumns(spans)}
	layout := a.eventTimeLayout(events)
	for _, ev := range events {
		t.rows = append(t.rows, a.eventRow(ev, layout, spans))
	}
	return t
}

func eventColumns(spans bool) []column {
	cols := []column{{name: "TIME"}, {name: "ID"}, {name: "LEVEL"}, {name: "SCORE", right: true}}
	if spans {
		cols = append(cols, column{name: colAgent}, column{name: colModel})
	}
	return append(cols, column{name: "KIND"}, column{name: "WHAT"}, column{name: "TOOL CALL"})
}

func (a *app) eventTimeLayout(events []*event.Event) string {
	times := make([]time.Time, len(events))
	for i, ev := range events {
		times[i] = ev.Time
	}
	return a.timeLayout(times, time.TimeOnly)
}

func (a *app) eventRow(ev *event.Event, layout string, spans bool) []cell {
	row := []cell{
		{text: ev.Time.In(a.loc).Format(layout), color: termcolor.Dim},
		{text: ev.ID[max(0, len(ev.ID)-8):]},
		{text: ev.Level.String(), color: levelColor[ev.Level]},
		{text: strconv.Itoa(ev.Score)},
	}
	if spans {
		row = append(row, cell{text: agentName(ev)}, cell{text: eventModel(ev)})
	}
	return append(row, cell{text: string(ev.Kind), color: termcolor.Cyan}, cell{text: a.what(ev)}, cell{text: toolCall(ev)})
}

func sessionOf(ev *event.Event) string {
	if ev.Session == nil {
		return ""
	}
	return ev.Session.ID
}

func agentName(ev *event.Event) string {
	if ev.Session == nil {
		return "-"
	}
	return ev.Session.Agent.Name
}

// eventModel names the model the way the index does: the tool call's model, else the session's.
func eventModel(ev *event.Event) string {
	if ev.Intent != nil && ev.Intent.Model != "" {
		return ev.Intent.Model
	}
	if ev.Session == nil || ev.Session.Model == nil {
		return "-"
	}
	return modelName([]event.Model{*ev.Session.Model})
}

func toolCall(ev *event.Event) string {
	if ev.Intent == nil {
		return "✗ none"
	}
	return "✓ " + ev.Intent.Tool
}

// eventQuery turns the flags into an index query, but for the session, which may need the store.
func (a *app) eventQuery(o queryOptions) (index.Query, error) {
	q := index.Query{
		Agent: o.agent, Provider: o.provider, Model: o.model, Kind: o.kind, Host: strings.ToLower(o.host),
		Unexplained: o.unexplained, Limit: o.limit,
	}
	if o.all {
		q.Limit = a.batch
	} else if o.limit < 1 || o.limit > maxLimit {
		return q, fmt.Errorf("%w --limit %d: use 1 to %d, or --all", errBadValue, o.limit, maxLimit)
	}
	var err error
	if q.Path, err = a.expandHome(o.path); err != nil {
		return q, err
	}
	if aliased, ok := aliasPath(q.Path); ok {
		if _, err = fmt.Fprintf(a.stderr, "path %s matched as %s (%s)\n", q.Path, aliased, aliasNote); err != nil {
			return q, err
		}
		q.Path = aliased
	}
	for _, t := range []struct {
		value string
		into  *time.Time
	}{{o.since, &q.Since}, {o.until, &q.Until}} {
		if t.value == "" {
			continue
		}
		if *t.into, err = parseTime(t.value, a.now(), a.loc); err != nil {
			return q, err
		}
	}
	if q.MinLevel, err = event.ParseLevel(strings.ToUpper(o.minLevel)); err != nil {
		return q, fmt.Errorf("%w --min-level: %w", errBadValue, err)
	}
	if q.Sort, err = pick("sort", o.sort, sorts); err != nil {
		return q, err
	}
	q.Ascending, err = pick("order", o.order, orders)
	return q, err
}

func sessionID(ctx context.Context, r *store.Reader, session string) (string, error) {
	if session != "latest" {
		return session, nil
	}
	return r.LatestSession(ctx)
}

// writePage passes one page of q.Limit events to emit, and reports whether more events match.
func writePage(ctx context.Context, r eventReader, q index.Query, emit func(*event.Event) error) (bool, error) {
	limit := q.Limit
	q.Limit++
	page, err := readPage(ctx, r, q)
	if err != nil {
		return false, err
	}
	for _, ev := range page.Events[:min(limit, len(page.Events))] {
		if err := emit(ev); err != nil {
			return false, err
		}
	}
	return len(page.Events) > limit, nil
}

// writeAll passes every event q selects to emit, a page at a time.
func writeAll(ctx context.Context, r eventReader, q index.Query, emit func(*event.Event) error) error {
	for {
		page, err := readPage(ctx, r, q)
		if err != nil {
			return err
		}
		for _, ev := range page.Events {
			if err := emit(ev); err != nil {
				return err
			}
		}
		if page.Next == nil {
			return nil
		}
		q.After = page.Next
	}
}

func readPage(ctx context.Context, r eventReader, q index.Query) (store.Page, error) {
	var err error
	for range readTries {
		var page store.Page
		if page, err = r.Events(ctx, q); !errors.Is(err, store.ErrRemoved) {
			return page, err
		}
	}
	return store.Page{}, err
}

var globEscaper = strings.NewReplacer("*", "[*]", "?", "[?]", "[", "[[]")

// expandHome reads a leading ~/ in a --path glob as the viewer's home, matched literally.
func (e env) expandHome(path string) (string, error) {
	rest, ok := strings.CutPrefix(path, "~/")
	if !ok {
		return path, nil
	}
	if e.home == "" {
		return "", fmt.Errorf("%w --path %q", errNoHome, path)
	}
	return globEscaper.Replace(e.home) + "/" + rest, nil
}

// aliasNote tells the user why a --path glob was rewritten.
const aliasNote = "macOS keeps /tmp, /var and /etc under /private"

// macOSAliases are the folders macOS links into /private. eslogger reports the real path, so the
// store holds /private/tmp/x for a file the user knows as /tmp/x.
var macOSAliases = []string{"/tmp", "/var", "/etc"}

// aliasPath returns a --path glob that starts with one of macOSAliases, as the path under
// /private that the store holds, and whether it rewrote it. /tmpfoo is not /tmp.
func aliasPath(path string) (string, bool) {
	for _, dir := range macOSAliases {
		if path == dir || strings.HasPrefix(path, dir+"/") {
			return "/private" + path, true
		}
	}
	return path, false
}

// noEventsMessage says that nothing matched. A --path glob that starts with neither / nor * cannot
// match the stored absolute paths, so the message says so.
func noEventsMessage(path string) string {
	if path == "" || strings.HasPrefix(path, "/") || strings.HasPrefix(path, "*") {
		return "no events match"
	}
	return "no events match: --path is matched against the whole stored path, so start it with /, ~/ or *"
}
