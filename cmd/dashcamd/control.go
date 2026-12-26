package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/user"
	"strconv"
	"time"

	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/index"
)

// recentSessions is how many sessions the status reply lists.
const recentSessions = 5

// startControl listens on the control socket, unless the config names none, and answers
// requests off the recorder's goroutine. stop closes the socket and waits for the answers being
// written.
func (r *recorder) startControl(ctx context.Context) (stop func(), err error) {
	if r.cfg.socket == "" {
		return func() {}, nil
	}
	l, err := control.Listen(r.cfg.socket, r.cfg.socketGID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := control.Serve(ctx, l, r.answer); err != nil {
			r.logger.ErrorContext(ctx, "the control socket stopped answering", "err", err)
		}
	}()
	return func() { cancel(); <-done }, nil
}

func (r *recorder) answer(ctx context.Context, req control.Request, _ *net.UnixConn) control.Reply {
	if req.Op != control.OpStatus {
		return control.Reply{Error: control.ReplyUnknownOp}
	}
	st, err := r.status(ctx, req.Since)
	if err != nil {
		r.logger.WarnContext(ctx, "answering a status request failed", "err", err)
		return control.Reply{Error: err.Error()}
	}
	return control.Reply{Status: st}
}

// status reads the reply to a status request from the health file and the store, which the
// recorder's goroutine writes and this one only reads.
func (r *recorder) status(ctx context.Context, since time.Time) (_ *control.Status, err error) {
	f, err := health.Read(r.cfg.dataDir)
	if err != nil {
		return nil, err
	}
	now := r.now()
	st := &control.Status{Sessions: []control.Session{}}
	st.State, st.Reason = health.Recording(&f, now, r.loc)
	rd, err := store.OpenReader(ctx, r.cfg.dataDir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rd.Close()) }()
	y, m, d := now.In(r.loc).Date()
	today, err := rd.Sessions(ctx, index.SessionFilter{Since: time.Date(y, m, d, 0, 0, 0, 0, r.loc)})
	if err != nil {
		return nil, err
	}
	st.SessionsToday = len(today)
	latest, err := rd.Events(ctx, index.Query{Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(latest.Events) > 0 {
		st.LastEvent = latest.Events[0].Time
	}
	groups, err := rd.Count(ctx, index.Query{Since: since, MinLevel: event.LevelHigh}, index.GroupAgent)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		st.Alerts += g.Events.High + g.Events.Critical
	}
	recent, err := rd.Sessions(ctx, index.SessionFilter{Limit: recentSessions})
	if err != nil {
		return nil, err
	}
	for _, s := range recent {
		st.Sessions = append(st.Sessions, control.Session{
			ID: s.ID, Agent: s.Agent.Name, Workspace: s.Workspace, Started: s.Started, Ended: s.Ended,
			Worst: event.LevelOf(s.WorstScore),
		})
	}
	_, cuts, err := rd.Retention(ctx)
	if err != nil {
		return nil, err
	}
	st.Notices = store.SizeCapNotices(cuts, r.cfg.retention, now, r.loc)
	return st, nil
}

// socketGroup is the group that may open the control socket: admin when dashcamd runs as root,
// and -1, which leaves the group as it is, for a dashcamd run by a user, as in development.
func socketGroup(euid int) (int, error) {
	if euid != 0 {
		return -1, nil
	}
	g, err := user.LookupGroup("admin")
	if err != nil {
		return 0, fmt.Errorf("find the admin group for the control socket: %w", err)
	}
	return strconv.Atoi(g.Gid)
}
