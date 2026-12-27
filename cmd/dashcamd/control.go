package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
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
// requests off the recorder's goroutine. When it cannot listen it logs why, and dashcamd records
// without the socket. stop closes the socket and waits for the answers being written.
func (r *recorder) startControl(ctx context.Context) (stop func()) {
	if r.cfg.socket == "" {
		return func() {}
	}
	l, err := listenControl(ctx, r.cfg.socket)
	if err != nil {
		r.logger.ErrorContext(ctx, "recording without the control socket", "err", err)
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := control.Serve(ctx, l, r.answer); err != nil {
			r.logger.ErrorContext(ctx, "the control socket stopped answering", "err", err)
		}
	}()
	return func() { cancel(); <-done }
}

func listenControl(ctx context.Context, path string) (*net.UnixListener, error) {
	gid, err := socketGroup(os.Geteuid())
	if err != nil {
		return nil, err
	}
	return control.Listen(ctx, path, gid)
}

func (r *recorder) answer(ctx context.Context, req control.Request, conn *net.UnixConn) control.Reply {
	switch req.Op {
	case control.OpStatus:
		return r.answerStatus(ctx, req)
	case control.OpPause:
		return r.askRecorder(ctx, event.PauseStart, req, conn)
	case control.OpResume:
		return r.askRecorder(ctx, event.PauseEnd, req, conn)
	}
	return control.Reply{Error: control.ReplyUnknownOp}
}

func (r *recorder) answerStatus(ctx context.Context, req control.Request) control.Reply {
	reply := control.Reply{Status: r.liveStatus(req.After)}
	if err := r.readStore(ctx, reply.Status); err != nil {
		r.logger.WarnContext(ctx, "answering a status request failed", "err", err)
		reply.Error = err.Error()
	}
	return reply
}

// liveStatus returns a status that says whether dashcamd records now. It asks the collectors and
// not the health file, which is up to 10 s old, and older just after the Mac wakes.
func (r *recorder) liveStatus(after control.Cursor) *control.Status {
	now, src := r.now(), r.src.Stats()
	dataDir, err := filepath.Abs(r.cfg.dataDir)
	if err != nil {
		dataDir = r.cfg.dataDir
	}
	st := &control.Status{
		DataDir: dataDir, Sessions: []control.Session{}, Cursor: after, Paused: pausedHealth(r.paused.Load()),
	}
	st.State, st.Reason = health.Recording(&health.File{
		Written: now, Paused: st.Paused, Network: r.networkState(),
		Collector: health.Collector{State: string(src.State), LastDropped: src.LastDropped},
	}, now, r.loc)
	return st
}

// readStore fills in what st takes from the store, up to the first part that cannot be read. It
// counts the alerts after st.Cursor and moves the cursor on.
func (r *recorder) readStore(ctx context.Context, st *control.Status) (err error) {
	rd, err := store.OpenReader(ctx, r.cfg.dataDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rd.Close()) }()
	now := r.now()
	y, m, d := now.In(r.loc).Date()
	today, err := rd.Sessions(ctx, index.SessionFilter{Since: time.Date(y, m, d, 0, 0, 0, 0, r.loc)})
	if err != nil {
		return err
	}
	st.SessionsToday = len(today)
	if st.LastEvent, err = rd.Newest(ctx); err != nil {
		return err
	}
	recent, err := rd.Sessions(ctx, index.SessionFilter{Limit: recentSessions})
	if err != nil {
		return err
	}
	for _, s := range recent {
		st.Sessions = append(st.Sessions, control.Session{
			ID: s.ID, Agent: s.Agent.Name, Workspace: s.Workspace, Started: s.Started, Ended: s.Ended,
			Worst: event.LevelOf(s.WorstScore),
		})
	}
	_, cuts, err := rd.Retention(ctx)
	if err != nil {
		return err
	}
	st.Notices = store.SizeCapNotices(cuts, r.cfg.retention, now, r.loc)
	return r.countAlerts(ctx, rd, st)
}

// countAlerts reads the new cursor before it counts, so an event stored in between is counted
// again by the next request rather than by none.
func (r *recorder) countAlerts(ctx context.Context, rd *store.Reader, st *control.Status) error {
	row, err := rd.Cursor(ctx)
	if err != nil {
		return err
	}
	next := control.Cursor{Row: row, Time: r.now()}
	alerts, err := rd.CountStoredAfter(ctx, event.LevelHigh, st.Cursor.Row, st.Cursor.Time)
	if err != nil {
		return err
	}
	st.Alerts, st.Cursor = alerts, next
	return nil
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
