package main

import (
	"bytes"
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/index"
)

type RecordSuite struct {
	suite.Suite
}

func TestRecordSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(RecordSuite))
}

const claude = "claude"

const shell, agent, child, other, seeded = 100, 200, 201, 300, 400

var t0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func (s *RecordSuite) TestStoresOnlyTheEventsOfAgentTreesAndReportsThem() {
	src := &fakeSource{recs: []eslogger.Record{
		rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: "/Users/dev/.local/bin/claude"}),
		rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
		rec(event.KindFileWrite, event.Proc{PID: child}),
		rec(event.KindFileWrite, event.Proc{PID: other}),
		rec(event.KindFileRead, event.Proc{PID: seeded}),
		rec(event.KindProcExit, event.Proc{PID: other}),
	}}
	r := s.recorder(src)

	s.Require().NoError(r.run(context.Background()))

	events := s.stored(r.cfg.dataDir)
	got := make([]event.Kind, 0, len(events))
	for _, ev := range events {
		got = append(got, ev.Kind)
		s.Len(ev.ID, 26)
		s.Equal("dev-mac", ev.Host)
		s.NotEqual(other, ev.Proc.PID)
	}
	s.Equal([]event.Kind{event.KindProcExec, event.KindProcFork, event.KindFileWrite, event.KindFileRead}, got)

	h, err := health.Read(r.cfg.dataDir)
	s.Require().NoError(err)
	s.Equal(health.Filter{Kept: 4, Dropped: 2, Tracked: 3}, h.Filter)
	s.Equal(t0, h.LastBatch)
	s.Equal(t0, h.Stopped)
	s.Equal(store.DefaultRetention, h.Retention.Store())
}

func (s *RecordSuite) TestSessionChangesDoNotPileUpInTheTree() {
	src := &fakeSource{recs: []eslogger.Record{
		rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: "/Users/dev/.local/bin/claude"}),
		rec(event.KindProcExit, event.Proc{PID: agent}),
	}}
	r := s.recorder(src)

	s.Require().NoError(r.run(context.Background()))

	s.Empty(r.tree.Changes(), "the seeded agent, the exec and the exit each changed a session")
}

func (s *RecordSuite) TestAStopWritesEveryRecordAlreadyRead() {
	src := &fakeSource{recs: []eslogger.Record{
		rec(event.KindFileWrite, event.Proc{PID: seeded}),
		rec(event.KindFileRead, event.Proc{PID: seeded}),
	}, runUntilStopped: true, sent: make(chan struct{})}
	r := s.recorder(src)
	r.cfg.timing.flushEvery = time.Hour
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- r.run(ctx) }()

	<-src.sent
	stop()

	s.Require().NoError(<-done)
	s.Len(s.stored(r.cfg.dataDir), 2)
}

func (s *RecordSuite) TestABatchTheStoreRefusesOnEveryTryStopsWithAnError() {
	unwritable := rec(event.KindFileWrite, event.Proc{PID: seeded})
	unwritable.Event.Time = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) // JSON cannot hold the year
	r := s.recorder(&fakeSource{recs: []eslogger.Record{unwritable}})
	var logs bytes.Buffer
	r.logger = slog.New(slog.NewTextHandler(&logs, nil))

	s.Require().Error(r.run(context.Background()))
	s.Equal(3, bytes.Count(logs.Bytes(), []byte("writing events failed")))
}

func (s *RecordSuite) TestAnEsloggerRestartSeedsTheTreeAgain() {
	src := &fakeSource{runUntilStopped: true}
	r := s.recorder(src)
	var seeds atomic.Int32
	r.running = func() ([]proctree.Proc, error) {
		seeds.Add(1)
		return nil, nil
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- r.run(ctx) }()

	src.restarts.Add(1)
	s.Eventually(func() bool { return seeds.Load() == 2 }, 5*time.Second, 5*time.Millisecond)
	stop()
	s.Require().NoError(<-done)
}

func (s *RecordSuite) recorder(src *fakeSource) *recorder {
	return &recorder{
		cfg: config{
			dataDir:   s.T().TempDir(),
			agents:    []string{claude},
			retention: store.DefaultRetention,
			timing:    timing{batch: 1000, flushEvery: 5 * time.Millisecond, retainEvery: time.Hour, healthEvery: time.Hour, retryWait: time.Millisecond, tries: 3},
		},
		src:     src,
		running: func() ([]proctree.Proc, error) { return []proctree.Proc{{PID: seeded, PPID: 1, Name: claude}}, nil },
		logger:  slog.New(slog.DiscardHandler),
		now:     func() time.Time { return t0 },
		host:    "dev-mac",
	}
}

func (s *RecordSuite) stored(dataDir string) []*event.Event {
	rd, err := store.OpenReader(context.Background(), dataDir)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(rd.Close()) }()
	events, _, err := rd.Follow(context.Background(), index.Query{}, 0)
	s.Require().NoError(err)
	return events
}

// fakeSource sends its records, then returns, or with runUntilStopped waits for the context to
// end, as eslogger does.
type fakeSource struct {
	recs            []eslogger.Record
	runUntilStopped bool
	sent            chan struct{}
	restarts        atomic.Int64
}

func (f *fakeSource) Run(ctx context.Context, out chan<- eslogger.Record) {
	for _, r := range f.recs {
		out <- r
	}
	if f.sent != nil {
		close(f.sent)
	}
	if f.runUntilStopped {
		<-ctx.Done()
	}
}

func (f *fakeSource) Stats() eslogger.Stats {
	return eslogger.Stats{Restarts: f.restarts.Load()}
}

func rec(kind event.Kind, p event.Proc) eslogger.Record {
	ev := event.Event{RecordType: event.RecordTypeEvent, Time: t0, Source: eslogger.Source, Kind: kind, Proc: p}
	if kind != event.KindProcExec && kind != event.KindProcFork && kind != event.KindProcExit {
		ev.File = &event.File{Path: "/Users/dev/work/main.go"}
	}
	return eslogger.Record{Event: ev}
}
