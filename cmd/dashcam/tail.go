package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/index"
)

func newTailCmd(a *app) *cobra.Command {
	cmd := newQueryCmd(a)
	cmd.Use = "tail"
	cmd.Short = "Show the latest events, then each new one as it is recorded; the same as query --follow"
	follow := cmd.Flags().Lookup("follow")
	follow.DefValue = "true"
	_ = follow.Value.Set("true")
	return cmd
}

// checkFollow refuses the options that order or count the events, since a live view shows them
// in the one order they are recorded in.
func checkFollow(o queryOptions) error {
	if o.sort != sortTime || o.order != orderDesc || o.all || o.groupBy != "" {
		return fmt.Errorf("%w: --follow shows events as they are recorded, so it takes no --sort, --order, --all or --group-by", errBadValue)
	}
	return nil
}

// follow writes the latest page of events oldest first, then every new event that q selects
// about once each poll, until ctx ends. It reopens *r while the reader is immutable, since such
// a reader never sees later writes; once a writer runs, the reader opened then sees them all.
func (a *app) follow(ctx context.Context, r **store.Reader, q index.Query, o queryOptions) error {
	cursor, err := (*r).Cursor(ctx)
	if err != nil {
		return err
	}
	page, err := readPage(ctx, *r, q)
	if err != nil {
		return err
	}
	slices.Reverse(page.Events)
	emit, done := a.liveOutput(o.output, q.Session == "", page.Events)
	seen := map[string]bool{}
	for _, ev := range page.Events {
		seen[ev.ID] = true
	}
	if err := emit(page.Events); err != nil {
		return err
	}

	tick := time.NewTicker(a.poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return done()
		case <-tick.C:
		}
		events, next, err := a.newEvents(ctx, r, q, cursor)
		if ctx.Err() != nil {
			return done()
		}
		if err != nil {
			return err
		}
		cursor = next
		// The first page was read after the cursor, so it may hold events the cursor has not
		// passed yet.
		events = slices.DeleteFunc(events, func(ev *event.Event) bool { return seen[ev.ID] })
		clear(seen)
		if err := emit(events); err != nil {
			return err
		}
	}
}

// newEvents reads the events indexed after cursor, first reopening *r while it is immutable.
func (a *app) newEvents(ctx context.Context, r **store.Reader, q index.Query, cursor int64) ([]*event.Event, int64, error) {
	if (*r).Immutable() {
		fresh, err := a.openReader(ctx)
		if err != nil {
			return nil, cursor, err
		}
		old := *r
		*r = fresh
		if err := old.Close(); err != nil {
			return nil, cursor, err
		}
	}
	return (*r).Follow(ctx, q, cursor)
}

// liveOutput returns how follow writes each batch of events, and how it ends the output. A table
// takes its time layout from the first page, and shows AGENT and MODEL unless spans is false.
func (a *app) liveOutput(format output, spans bool, first []*event.Event) (emit func([]*event.Event) error, done func() error) {
	if format != outputTable {
		out := &jsonWriter{w: a.stdout, format: format}
		emit = func(events []*event.Event) error {
			for _, ev := range events {
				if err := out.write(ev); err != nil {
					return err
				}
			}
			return nil
		}
		return emit, out.close
	}
	t := &tableStream{w: a.stdout, color: a.color, cols: eventColumns(spans)}
	layout := a.eventTimeLayout(first)
	emit = func(events []*event.Event) error {
		if len(events) == 0 {
			return nil
		}
		rows := make([][]cell, len(events))
		for i, ev := range events {
			rows[i] = a.eventRow(ev, layout, spans)
		}
		return t.write(rows)
	}
	return emit, func() error { return nil }
}
