package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/index"
)

var errNoTable = errors.New("query has no table yet: use --output json or ndjson")

var (
	sorts  = map[string]index.Sort{"time": index.SortTime, "level": index.SortLevel}
	orders = map[string]bool{"desc": false, "asc": true}
)

type queryOptions struct {
	since, until                    string
	session, agent, provider, model string
	kind, path                      string
	minLevel, sort, order           string
	unexplained, all                bool
	limit                           int
	output                          output
}

func newQueryCmd(a *app) *cobra.Command {
	o := queryOptions{
		since: "24h", minLevel: "LOW", sort: "time", order: "desc",
		limit: index.DefaultLimit, output: outputTable,
	}
	cmd := &cobra.Command{
		Use:   "query",
		Short: "List the events that match the filters, newest or worst first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if o.session != "" && !cmd.Flags().Changed("since") {
				o.since = ""
			}
			return a.query(cmd.Context(), o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.since, "since", o.since, "events since: a duration such as 2h or 7d, an RFC 3339 time, or a date; --session drops the default")
	f.StringVar(&o.until, "until", "", "events before: a duration, an RFC 3339 time, or a date")
	f.StringVar(&o.session, "session", "", "only the events of this session, or of the latest one with latest")
	f.StringVar(&o.agent, "agent", "", "only the events of this agent, such as claude-code")
	f.StringVar(&o.provider, "provider", "", "only the events of this model provider, such as anthropic")
	f.StringVar(&o.model, "model", "", "only the events of the models matching this glob, such as 'gpt-5*'")
	f.StringVar(&o.kind, "kind", "", "only the events of the kinds matching this glob, such as 'net.*'")
	f.StringVar(&o.path, "path", "", "only the events on the paths matching this glob, such as '~/.aws/*'")
	f.StringVar(&o.minLevel, "min-level", o.minLevel, "only the events at this level or above: INFO, LOW, MEDIUM, HIGH or CRITICAL")
	f.BoolVar(&o.unexplained, "unexplained", false, "only the events no tool call explains")
	f.StringVar(&o.sort, "sort", o.sort, "time or level")
	f.StringVar(&o.order, "order", o.order, "desc for newest or worst first, asc for oldest or least severe first")
	f.IntVar(&o.limit, "limit", o.limit, "most events to list")
	f.BoolVar(&o.all, "all", false, "list every matching event")
	f.Var(&o.output, "output", "table, json or ndjson")
	cmd.MarkFlagsMutuallyExclusive("limit", "all")
	return cmd
}

func (a *app) query(ctx context.Context, o queryOptions) (err error) {
	q, err := a.eventQuery(o)
	if err != nil {
		return err
	}
	if o.output == outputTable {
		return errNoTable
	}
	r, err := a.openReader(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	if q.Session, err = sessionID(ctx, r, o.session); err != nil {
		return err
	}

	out := &jsonWriter{w: a.stdout, format: o.output}
	if o.all {
		err = writeAll(ctx, r, q, out)
	} else {
		err = a.writePage(ctx, r, q, out)
	}
	return errors.Join(err, out.close())
}

// eventQuery turns the flags into an index query, but for the session, which may need the store.
func (a *app) eventQuery(o queryOptions) (index.Query, error) {
	q := index.Query{
		Agent: o.agent, Provider: o.provider, Model: o.model, Kind: o.kind,
		Path: a.expandHome(o.path), Unexplained: o.unexplained, Limit: o.limit,
	}
	if o.all {
		q.Limit = a.batch
	} else if o.limit < 1 {
		return q, fmt.Errorf("%w --limit %d: use 1 or more, or --all", errBadValue, o.limit)
	}
	var err error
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

// writePage writes one page of q.Limit events, and says on stderr when more events match.
func (a *app) writePage(ctx context.Context, r *store.Reader, q index.Query, out *jsonWriter) error {
	limit := q.Limit
	q.Limit++
	page, err := r.Events(ctx, q)
	if err != nil {
		return err
	}
	for _, ev := range page.Events[:min(limit, len(page.Events))] {
		if err := out.write(ev); err != nil {
			return err
		}
	}
	if len(page.Events) > limit {
		_, err = fmt.Fprintln(a.stderr, "more events match: use --limit or --all")
	}
	return err
}

// writeAll writes every event q selects, a page at a time.
func writeAll(ctx context.Context, r *store.Reader, q index.Query, out *jsonWriter) error {
	for {
		page, err := r.Events(ctx, q)
		if err != nil {
			return err
		}
		for _, ev := range page.Events {
			if err := out.write(ev); err != nil {
				return err
			}
		}
		if page.Next == nil {
			return nil
		}
		q.After = page.Next
	}
}

// expandHome reads a leading ~/ as the viewer's home.
func (e env) expandHome(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return e.home + "/" + rest
	}
	return path
}
