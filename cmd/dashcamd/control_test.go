package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

func (s *RecordSuite) TestStatusOverTheControlSocketSaysWhatTheMenuShows() {
	since := t0.Add(-time.Hour)
	cases := []struct {
		name       string
		since      time.Time
		wantAlerts int
	}{
		{name: "badge counts the HIGH and CRITICAL events after since", since: since, wantAlerts: 2},
		{name: "badge with no since counts every HIGH and CRITICAL event", wantAlerts: 3},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			r := s.recorder(&fakeSource{runUntilStopped: true})
			r.running = func() ([]proctree.Proc, error) { return nil, nil }
			s.writeStatusFixture(r.cfg.dataDir)
			// A socket path must fit in 104 bytes, which the test's own temp folder can exceed.
			dir, err := os.MkdirTemp("", "dashcamd")
			s.Require().NoError(err)
			defer func() { s.Require().NoError(os.RemoveAll(dir)) }()
			r.cfg.socket, r.cfg.socketGID = filepath.Join(dir, "s"), -1
			ctx, stop := context.WithCancel(context.Background())
			done := make(chan error)
			go func() { done <- r.run(ctx) }()
			defer func() { stop(); s.Require().NoError(<-done) }()

			var reply control.Reply
			s.Require().Eventually(func() bool {
				reply, err = control.Ask(context.Background(), r.cfg.socket, control.Request{Op: control.OpStatus, Since: c.since})
				return err == nil
			}, 5*time.Second, 10*time.Millisecond)

			s.Require().Empty(reply.Error)
			st := reply.Status
			s.Require().NotNil(st)
			s.Equal(health.StateDegraded, st.State, "the fake source reports no eslogger state")
			s.Equal(c.wantAlerts, st.Alerts)
			s.Equal(1, st.SessionsToday, "only the session started at t0 is from today")
			s.Equal(t0.Add(-10*time.Minute), st.LastEvent)
			s.Require().Len(st.Sessions, 5)
			s.Equal(control.Session{
				ID: "s_0", Agent: claude, Workspace: workDir, Started: t0, Worst: event.LevelCritical,
			}, st.Sessions[0])
			for i, sess := range st.Sessions {
				s.Equal(fmt.Sprintf("s_%d", i), sess.ID, "the latest first")
			}
		})
	}
}

// writeStatusFixture stores six sessions, one started at t0 and five two days earlier, and one
// event at each level: HIGH before t0-1h, CRITICAL, HIGH and MEDIUM after it.
func (s *RecordSuite) writeStatusFixture(dataDir string) {
	w, err := store.OpenWriter(context.Background(), dataDir, func() time.Time { return t0 })
	s.Require().NoError(err)
	recs := make([]chain.Record, 0, 10)
	for i, at := range []struct {
		ago   time.Duration
		level event.Level
	}{
		{2 * time.Hour, event.LevelHigh}, {30 * time.Minute, event.LevelCritical},
		{20 * time.Minute, event.LevelHigh}, {10 * time.Minute, event.LevelMedium},
	} {
		recs = append(recs, &event.Event{
			RecordType: event.RecordTypeEvent, ID: fmt.Sprintf("01EV%d", i), Time: t0.Add(-at.ago),
			Kind: event.KindProcExec, Level: at.level, Score: int(at.level) * 20,
		})
	}
	for i := range 6 {
		started := t0
		if i > 0 {
			started = t0.Add(-48*time.Hour - time.Duration(i)*time.Hour)
		}
		recs = append(recs, &event.SessionRecord{
			RecordType: event.RecordTypeSession, ID: fmt.Sprintf("s_%d", i), Agent: event.Agent{Name: claude},
			Workspace: workDir, Started: started, WorstScore: 95,
		})
	}
	s.Require().NoError(w.Append(context.Background(), recs...))
	s.Require().NoError(w.Close())
}
