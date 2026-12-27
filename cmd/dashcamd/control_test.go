package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

func (s *RecordSuite) TestStatusOverTheControlSocketSaysWhatTheMenuShows() {
	r := s.recorder(&fakeSource{runUntilStopped: true})
	r.running = func() ([]proctree.Proc, error) { return nil, nil }
	s.writeStatusFixture(r.cfg.dataDir)
	r.cfg.socket = filepath.Join(s.socketDir(), "s")
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- r.run(ctx) }()
	defer func() { stop(); s.Require().NoError(<-done) }()

	var reply control.Reply
	s.Require().Eventually(func() bool {
		var err error
		reply, err = control.Ask(context.Background(), r.cfg.socket, control.Request{Op: control.OpStatus})
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)

	s.Require().Empty(reply.Error)
	st := reply.Status
	s.Require().NotNil(st)
	s.Equal(health.StateDegraded, st.State, "the fake source reports no eslogger state")
	s.Equal(r.cfg.dataDir, st.DataDir)
	s.Equal(3, st.Alerts, "with no cursor every HIGH and CRITICAL event counts")
	s.Equal(1, st.SessionsToday, "only the session started at t0 is from today")
	s.Equal(t0.Add(-10*time.Minute), st.LastEvent)
	s.Require().Len(st.Sessions, 5)
	s.Equal(control.Session{
		ID: "s_0", Agent: claude, Workspace: workDir, Started: t0, Ended: t0, Worst: event.LevelCritical,
	}, st.Sessions[0], "a session an earlier dashcamd left open ended with it")
	for i, sess := range st.Sessions {
		s.Equal(fmt.Sprintf("s_%d", i), sess.ID, "the latest first")
	}
}

func (s *RecordSuite) TestTheBadgeCountsWhatWasStoredAfterTheCursor() {
	cases := []struct {
		name   string
		stored []chain.Record
		want   int
	}{
		{name: "nothing stored since"},
		{name: "HIGH event stored late, with a time before the cursor", stored: []chain.Record{statusEvent("LATE", time.Minute, event.LevelHigh)}, want: 1},
		{name: "MEDIUM event is no alert", stored: []chain.Record{statusEvent("LATE", time.Minute, event.LevelMedium)}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			r := s.recorder(&fakeSource{})
			s.writeStatusFixture(r.cfg.dataDir)
			opened := r.answer(context.Background(), control.Request{Op: control.OpStatus}, nil)
			s.Require().Empty(opened.Error)
			s.store(r.cfg.dataDir, c.stored...)

			reply := r.answer(context.Background(), control.Request{Op: control.OpStatus, After: opened.Status.Cursor}, nil)

			s.Require().Empty(reply.Error)
			s.Equal(c.want, reply.Status.Alerts)
		})
	}
}

func (s *RecordSuite) TestStatusGivesTheLiveStateWhateverTheFilesSay() {
	after := control.Cursor{Row: 3, Time: t0.Add(-time.Hour)}
	cases := []struct {
		name      string
		prepare   func(dataDir string)
		wantError bool
	}{
		{name: "health file is an hour old, as after a sleep", prepare: func(dataDir string) {
			s.writeStatusFixture(dataDir)
			s.Require().NoError(health.Write(dataDir, &health.File{Written: t0.Add(-time.Hour)}))
		}},
		{name: "segments are gone", prepare: func(dataDir string) {
			s.writeStatusFixture(dataDir)
			files, err := filepath.Glob(filepath.Join(store.EventsDir(dataDir), "*.ndjson"))
			s.Require().NoError(err)
			s.Require().NotEmpty(files)
			for _, file := range files {
				s.Require().NoError(os.Remove(file))
			}
		}},
		{name: "store cannot be read", prepare: func(string) {}, wantError: true},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			r := s.recorder(&fakeSource{state: eslogger.StateRunning})
			c.prepare(r.cfg.dataDir)

			reply := r.answer(context.Background(), control.Request{Op: control.OpStatus, After: after}, nil)

			s.Equal(c.wantError, reply.Error != "", reply.Error)
			s.Require().NotNil(reply.Status)
			s.Equal(health.StateRecording, reply.Status.State)
			s.Equal(c.wantError, reply.Status.Cursor == after, "the cursor moves only when the alerts were counted")
		})
	}
}

func (s *RecordSuite) TestDashcamdRecordsWithoutASocketItCannotMake() {
	r := s.recorder(&fakeSource{recs: []eslogger.Record{rec(event.KindFileWrite, event.Proc{PID: seeded})}})
	r.cfg.socket = filepath.Join(s.socketDir(), "s")
	s.Require().NoError(os.WriteFile(r.cfg.socket, nil, 0o600))

	s.Require().NoError(r.run(context.Background()))

	s.Len(s.stored(r.cfg.dataDir), 1)
}

// socketDir returns a new folder for a socket. Its path must fit in 104 bytes, which the test's
// own temp folder can exceed.
func (s *RecordSuite) socketDir() string {
	dir, err := os.MkdirTemp("", "dashcamd")
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(os.RemoveAll(dir)) })
	return dir
}

// writeStatusFixture stores six sessions, one started at t0 and five two days earlier, and one
// event each at HIGH, CRITICAL, HIGH and MEDIUM.
func (s *RecordSuite) writeStatusFixture(dataDir string) {
	recs := make([]chain.Record, 0, 10)
	for i, at := range []struct {
		ago   time.Duration
		level event.Level
	}{
		{2 * time.Hour, event.LevelHigh}, {30 * time.Minute, event.LevelCritical},
		{20 * time.Minute, event.LevelHigh}, {10 * time.Minute, event.LevelMedium},
	} {
		recs = append(recs, statusEvent(fmt.Sprintf("01EV%d", i), at.ago, at.level))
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
	s.store(dataDir, recs...)
}

func (s *RecordSuite) store(dataDir string, recs ...chain.Record) {
	w, err := store.OpenWriter(context.Background(), dataDir, func() time.Time { return t0 })
	s.Require().NoError(err)
	s.Require().NoError(w.Append(context.Background(), recs...))
	s.Require().NoError(w.Close())
}

// statusEvent is an event that happened ago before t0.
func statusEvent(id string, ago time.Duration, level event.Level) *event.Event {
	return &event.Event{
		RecordType: event.RecordTypeEvent, ID: id, Time: t0.Add(-ago),
		Kind: event.KindProcExec, Level: level, Score: int(level) * 20,
	}
}
