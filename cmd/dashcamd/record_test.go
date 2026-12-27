package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/merge"
	"github.com/iSerganov/dashcam/internal/pipeline/pathclass"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/pipeline/session"
	"github.com/iSerganov/dashcam/internal/pipeline/summary"
	"github.com/iSerganov/dashcam/internal/score"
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

const (
	claude    = "claude"
	claudeExe = "/Users/dev/.local/bin/claude"
)

const shell, agent, child, other, seeded = 100, 200, 201, 300, 400

// workDir is the folder the agent starts in, its session's workspace.
const workDir = "/Users/dev/work"

var t0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func (s *RecordSuite) TestStoresOnlyTheEventsOfAgentTreesAndReportsThem() {
	src := &fakeSource{recs: []eslogger.Record{
		rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe}),
		rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
		closeOf(rec(event.KindFileWrite, event.Proc{PID: child})),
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

func (s *RecordSuite) TestStoredEventsNameTheirSessionAndLineage() {
	agentExec := rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe})
	src := &fakeSource{recs: []eslogger.Record{
		agentExec,
		rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
		rec(event.KindFileWrite, event.Proc{PID: child}),
	}}
	r := s.recorder(src)
	r.running = func() ([]proctree.Proc, error) { return nil, nil }

	s.Require().NoError(r.run(context.Background()))

	events := s.stored(r.cfg.dataDir)
	sessions := s.sessions(r.cfg.dataDir)
	s.Require().Len(sessions, 1)
	s.Require().Len(events, 3)
	for _, ev := range events {
		s.Require().NotNil(ev.Session)
		s.Equal(sessions[0].ID, ev.Session.ID)
		s.Equal("claude-code", ev.Session.Agent.Name)
		s.Equal(agent, ev.Session.AgentPID)
	}
	s.Equal([]string{childEntry, agentEntry}, events[2].Proc.Lineage)
}

func (s *RecordSuite) TestFileEventsGetTheClassOfTheirPathInTheirSession() {
	secret := rec(event.KindFileRead, event.Proc{PID: child})
	secret.Event.File.Path = "/Users/dev/.ssh/id_ed25519"
	r := s.recorder(&fakeSource{recs: []eslogger.Record{
		rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Cwd: workDir}),
		rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
		rec(event.KindFileWrite, event.Proc{PID: child}),
		secret,
	}})
	r.running = func() ([]proctree.Proc, error) { return nil, nil }

	s.Require().NoError(r.run(context.Background()))

	var classes []event.PathClass
	for _, ev := range s.stored(r.cfg.dataDir) {
		if ev.File != nil {
			classes = append(classes, ev.File.Class)
		}
	}
	s.ElementsMatch([]event.PathClass{event.PathWorkspace, event.PathSecret}, classes)
}

func (s *RecordSuite) TestTheWritesOfOneOpenFileAreOneEventWithItsSizeBeforeAndAfter() {
	withSize := func(kind event.Kind, size int64) eslogger.Record {
		r := rec(kind, event.Proc{PID: child})
		r.Event.File.Stat = &event.FileStat{Size: size}
		return r
	}
	r := s.recorder(&fakeSource{recs: []eslogger.Record{
		rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Cwd: workDir}),
		rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
		withSize(event.KindFileOpen, 100),
		withSize(event.KindFileWrite, 120),
		withSize(event.KindFileWrite, 140),
		closeOf(withSize(event.KindFileWrite, 140)),
	}})
	r.running = func() ([]proctree.Proc, error) { return nil, nil }

	s.Require().NoError(r.run(context.Background()))

	var writes []*event.Event
	for _, ev := range s.stored(r.cfg.dataDir) {
		if ev.Kind == event.KindFileWrite {
			writes = append(writes, ev)
		}
	}
	s.Require().Len(writes, 1)
	s.Equal(2, writes[0].Count)
	s.Equal(new(int64(100)), writes[0].File.SizeBefore)
	s.Equal(int64(140), writes[0].File.Stat.Size)
}

func (s *RecordSuite) TestAWriteWithNoCloseIsStoredBeforeTheExitOfItsProcess() {
	r := s.recorder(&fakeSource{recs: []eslogger.Record{
		rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Cwd: workDir}),
		rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
		rec(event.KindFileWrite, event.Proc{PID: child}),
		rec(event.KindProcExit, event.Proc{PID: child}),
	}})
	r.running = func() ([]proctree.Proc, error) { return nil, nil }

	s.Require().NoError(r.run(context.Background()))

	events := s.stored(r.cfg.dataDir)
	got := make([]event.Kind, 0, len(events))
	for _, ev := range events {
		got = append(got, ev.Kind)
	}
	s.Equal([]event.Kind{event.KindProcExec, event.KindProcFork, event.KindFileWrite, event.KindProcExit}, got)
}

func (s *RecordSuite) TestWritesASessionRecordPerSessionWhenItStops() {
	cases := []struct {
		name string
		recs []eslogger.Record
		want func(r event.SessionRecord)
	}{
		{"an agent still running is written open with every event counted", []eslogger.Record{
			rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Cwd: workDir}),
			rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
			rec(event.KindFileWrite, event.Proc{PID: child}),
		}, func(r event.SessionRecord) {
			s.True(r.Ended.IsZero())
			s.Equal(3, r.Events.Total)
			s.Equal(workDir, r.Workspace)
		}},
		{"an agent that exited is written ended, with its exit counted", []eslogger.Record{
			rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe}),
			rec(event.KindProcExit, event.Proc{PID: agent}),
		}, func(r event.SessionRecord) {
			s.Equal(t0, r.Ended)
			s.Equal(2, r.Events.Total)
		}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			r := s.recorder(&fakeSource{recs: c.recs})
			r.running = func() ([]proctree.Proc, error) { return nil, nil }

			s.Require().NoError(r.run(context.Background()))

			sessions := s.sessions(r.cfg.dataDir)
			s.Require().Len(sessions, 1)
			c.want(sessions[0])
		})
	}
}

func (s *RecordSuite) TestQuietReadsAreMergedOrLeftOutAndCountedInASummary() {
	readOf := func(path string) eslogger.Record {
		r := rec(event.KindFileRead, event.Proc{PID: seeded})
		r.Event.File.Path = path
		return r
	}
	folder := readOf(workDir)
	folder.Directory = true
	cases := []struct {
		name        string
		recs        []eslogger.Record
		wantEvents  int
		wantCount   int
		wantSummary *event.SummaryRecord
	}{
		{"three reads of one file are one event with a count of 3", []eslogger.Record{
			readOf("/a"), readOf("/a"), readOf("/a"),
		}, 1, 3, &event.SummaryRecord{Reads: 3, Merged: 2}},
		{"reads of different files are all stored and need no summary", []eslogger.Record{
			readOf("/a"), readOf("/b"),
		}, 2, 0, nil},
		{"the open of a folder is not stored but is counted", []eslogger.Record{
			folder, readOf("/a"),
		}, 1, 0, &event.SummaryRecord{Reads: 1, Directories: 1}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			r := s.recorder(&fakeSource{recs: c.recs})

			s.Require().NoError(r.run(context.Background()))

			events := s.stored(r.cfg.dataDir)
			s.Require().Len(events, c.wantEvents)
			s.Equal(c.wantCount, events[0].Count)
			summaries := s.summaries(r.cfg.dataDir)
			if c.wantSummary == nil {
				s.Empty(summaries)
				return
			}
			s.Require().Len(summaries, 1)
			got := summaries[0]
			s.Equal([]int{c.wantSummary.Reads, c.wantSummary.Merged, c.wantSummary.Directories}, []int{got.Reads, got.Merged, got.Directories})
			s.Equal(seeded, got.PID)
			s.Equal(event.WindowMinute, got.Window)
			s.Equal(t0, got.Start)
		})
	}
}

func (s *RecordSuite) TestABurstOfReadsIsCappedButNoiseAndSecretsAreHandledApart() {
	const burst = 2000
	withPath := func(kind event.Kind, path string) eslogger.Record {
		r := rec(kind, event.Proc{PID: child})
		r.Event.File.Path = path
		return r
	}
	recs := make([]eslogger.Record, 0, burst+4)
	recs = append(recs,
		rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Cwd: workDir}),
		rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
	)
	for i := range burst {
		recs = append(recs, withPath(event.KindFileRead, fmt.Sprintf("/Users/dev/work/gen/f%d.txt", i)))
	}
	recs = append(recs,
		withPath(event.KindFileRead, "/Users/dev/.ssh/id_ed25519"),
		withPath(event.KindFileRead, "/usr/lib/libSystem.B.dylib"),
	)
	r := s.recorder(&fakeSource{recs: recs})
	r.running = func() ([]proctree.Proc, error) { return nil, nil }

	s.Require().NoError(r.run(context.Background()))

	stored := map[string]int{}
	for _, ev := range s.stored(r.cfg.dataDir) {
		if ev.File != nil && ev.Proc.PID == child {
			stored[string(ev.Kind)+" "+string(ev.File.Class)]++
		}
	}
	summaries := s.summaries(r.cfg.dataDir)
	s.Require().Len(summaries, 1)
	sum := summaries[0]
	s.Equal(1, stored["file.read secret"], "a secret read in the burst is stored")
	s.LessOrEqual(stored["file.read workspace"], maxInfoPerMinute)
	s.Equal(burst, stored["file.read workspace"]+sum.Capped, "every read past the cap is counted")
	s.Equal(1, sum.Noise, "the library read is counted as noise, not stored")
	s.Equal(burst+2, sum.Reads)
}

func (s *RecordSuite) TestListingsAndBuildFilesAreCountedUnlessTheyMatter() {
	const (
		cache  = "/Users/dev/Library/Caches/go-build/0a/0a12-d"
		output = "/private/var/folders/ab/cd1234/T/go-build123/b001/exe/a.out"
	)
	on := func(kind event.Kind, path string) eslogger.Record {
		r := rec(kind, event.Proc{PID: seeded})
		r.Event.File.Path = path
		return r
	}
	closed := on(event.KindFileWrite, cache)
	closed.FromClose = true
	renamed := func(from, to string) eslogger.Record {
		r := on(event.KindFileRename, to)
		r.Event.File.OldPath = from
		return r
	}
	cases := []struct {
		name       string
		recs       []eslogger.Record
		stored     int
		listings   int
		buildFiles int
	}{
		{"a folder listing is counted", []eslogger.Record{on(event.KindFileReaddir, workDir)}, 0, 1, 0},
		{"a listing of a secret folder is stored", []eslogger.Record{on(event.KindFileReaddir, "/Users/dev/Library/Keychains")}, 1, 0, 0},
		{"a create, read and delete in the build cache are counted", []eslogger.Record{
			on(event.KindFileCreate, cache), on(event.KindFileRead, cache), on(event.KindFileDelete, cache),
		}, 0, 0, 3},
		{"the writes of one build file count once", []eslogger.Record{
			on(event.KindFileWrite, cache), on(event.KindFileWrite, cache), closed,
		}, 0, 0, 1},
		{"a rename inside the build folders is counted", []eslogger.Record{renamed(output, cache)}, 0, 0, 1},
		{"a rename out of the build folders is stored", []eslogger.Record{renamed(output, workDir+"/bin/app")}, 1, 0, 0},
		{"an agent's config in a build folder is stored", []eslogger.Record{
			on(event.KindFileRead, "/private/var/folders/ab/cd1234/T/go-build123/.mcp.json"),
		}, 1, 0, 0},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			r := s.recorder(&fakeSource{recs: c.recs})

			s.Require().NoError(r.run(context.Background()))

			s.Len(s.stored(r.cfg.dataDir), c.stored)
			listings, buildFiles := 0, 0
			for _, sum := range s.summaries(r.cfg.dataDir) {
				listings += sum.Listings
				buildFiles += sum.BuildFiles
			}
			s.Equal([]int{c.listings, c.buildFiles}, []int{listings, buildFiles})
		})
	}
}

func (s *RecordSuite) TestChangesToTempFilesAreCappedUnlessTheyMatter() {
	const (
		temp = "/private/var/folders/ab/cd1234/T/"
		over = 50
	)
	on := func(kind event.Kind, path string) eslogger.Record {
		r := rec(kind, event.Proc{PID: seeded})
		r.Event.File.Path = path
		return r
	}
	closed := func(path string) eslogger.Record {
		r := on(event.KindFileWrite, path)
		r.FromClose = true
		return r
	}
	renamed := func(from, to string) eslogger.Record {
		r := on(event.KindFileRename, to)
		r.Event.File.OldPath = from
		return r
	}
	burst := func(n int, dir string, eventsOn func(path string) []eslogger.Record) []eslogger.Record {
		recs := make([]eslogger.Record, 0, n)
		for i := range n {
			recs = append(recs, eventsOn(fmt.Sprintf("%sf%d", dir, i))...)
		}
		return recs
	}
	create := func(path string) []eslogger.Record { return []eslogger.Record{on(event.KindFileCreate, path)} }
	full := burst(maxInfoPerMinute, temp, create)
	cases := []struct {
		name   string
		recs   []eslogger.Record
		stored int
		capped int
	}{
		{"creates past the cap are counted", burst(maxInfoPerMinute+over, temp, create), maxInfoPerMinute, over},
		{"creates in the workspace are never capped", burst(maxInfoPerMinute+over, workDir+"/", create), maxInfoPerMinute + over, 0},
		{"the writes of one open file use the cap once", burst(maxInfoPerMinute+over, temp, func(path string) []eslogger.Record {
			return []eslogger.Record{on(event.KindFileWrite, path), on(event.KindFileWrite, path), closed(path)}
		}), maxInfoPerMinute, over},
		{"reads do not use up the cap of temp changes", append(burst(maxInfoPerMinute, workDir+"/", func(path string) []eslogger.Record {
			return []eslogger.Record{on(event.KindFileRead, path)}
		}), closed(temp+"payload")), maxInfoPerMinute + 1, 0},
		{"a rename inside temp is capped", append(slices.Clone(full), renamed(temp+"a", temp+"b")), maxInfoPerMinute, 1},
		{"a rename out of temp is stored", append(slices.Clone(full), renamed(temp+"a", workDir+"/a")), maxInfoPerMinute + 1, 0},
		{"a rename into temp is stored", append(slices.Clone(full), renamed(workDir+"/a", temp+"a")), maxInfoPerMinute + 1, 0},
		{"an agent's config in temp is stored", append(slices.Clone(full), closed(temp+".mcp.json")), maxInfoPerMinute + 1, 0},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			r := s.recorder(&fakeSource{recs: c.recs})

			s.Require().NoError(r.run(context.Background()))

			capped := 0
			for _, sum := range s.summaries(r.cfg.dataDir) {
				capped += sum.Capped
			}
			s.Equal([]int{c.stored, c.capped}, []int{len(s.stored(r.cfg.dataDir)), capped})
		})
	}
}

func (s *RecordSuite) TestAFolderOpenIsNotCountedAsAnEventOfTheSession() {
	folder := rec(event.KindFileRead, event.Proc{PID: seeded})
	folder.Directory = true
	r := s.recorder(&fakeSource{recs: []eslogger.Record{folder, rec(event.KindFileRead, event.Proc{PID: seeded})}})

	s.Require().NoError(r.run(context.Background()))

	sessions := s.sessions(r.cfg.dataDir)
	s.Require().Len(sessions, 1)
	s.Equal(1, sessions[0].Events.Total)
}

func (s *RecordSuite) TestAClosingSessionReleasesItsHeldReadsBeforeTheClosingEvent() {
	r := s.recorder(&fakeSource{})
	r.tree = proctree.New(r.cfg.agents)
	r.sessions = session.New(maxSessionPaths)
	r.merger = merge.New(merge.DefaultWindow)
	r.writes = merge.NewWrites(merge.WriteWindow, maxSessionPaths)
	r.summaries = summary.New()
	r.classes = pathclass.New()
	r.models = newModelState(nil)
	exec := rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe})
	held := rec(event.KindFileRead, event.Proc{PID: agent})
	exit := rec(event.KindProcExit, event.Proc{PID: agent})

	s.Empty(r.attribute(&exec)[1:])
	s.Empty(r.attribute(&held))
	got := r.attribute(&exit)

	s.Require().Len(got, 2)
	s.Equal([]event.Kind{event.KindFileRead, event.KindProcExit}, []event.Kind{got[0].Kind, got[1].Kind})
}

func (s *RecordSuite) TestASeededAgentGetsASessionRecordWithoutAnyEvent() {
	r := s.recorder(&fakeSource{})

	s.Require().NoError(r.run(context.Background()))

	s.Require().Len(s.sessions(r.cfg.dataDir), 1)
	s.Empty(s.stored(r.cfg.dataDir))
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

// recorder returns a recorder of src, with a scorer for the tests that do not run it.
func (s *RecordSuite) recorder(src source) *recorder {
	dataDir := s.T().TempDir()
	scorer, err := score.New(score.Config{DataDir: dataDir})
	s.Require().NoError(err)
	return &recorder{
		scorer: scorer,
		cfg: config{
			dataDir:   dataDir,
			agents:    []string{claude},
			retention: store.DefaultRetention,
			timing: timing{
				batch: 1000, pollEvery: time.Hour, flushEvery: 5 * time.Millisecond, retainEvery: time.Hour,
				healthEvery: time.Hour, retryWait: time.Millisecond, tries: 3,
			},
		},
		src:     src,
		running: func() ([]proctree.Proc, error) { return []proctree.Proc{{PID: seeded, PPID: 1, Name: claude}}, nil },
		logger:  slog.New(slog.DiscardHandler),
		now:     func() time.Time { return t0 },
		loc:     time.UTC,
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

// storedSoFar returns the events stored so far, while dashcamd may still be writing.
func (s *RecordSuite) storedSoFar(dataDir string) []*event.Event {
	rd, err := store.OpenReader(context.Background(), dataDir)
	if err != nil {
		return nil
	}
	defer func() { _ = rd.Close() }()
	events, _, err := rd.Follow(context.Background(), index.Query{}, 0)
	if err != nil {
		return nil
	}
	return events
}

func (s *RecordSuite) sessions(dataDir string) []event.SessionRecord {
	rd, err := store.OpenReader(context.Background(), dataDir)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(rd.Close()) }()
	sessions, err := rd.Sessions(context.Background(), index.SessionFilter{})
	s.Require().NoError(err)
	return sessions
}

// summaries returns the summary records in the store's segments, which no query reads.
func (s *RecordSuite) summaries(dataDir string) []event.SummaryRecord {
	return segmentRecords[event.SummaryRecord](s, dataDir, "summary")
}

// segmentRecords returns the records of recordType in the store's segments, in full: the index
// keeps only some fields of a session record.
func segmentRecords[T any](s *RecordSuite, dataDir, recordType string) []T {
	files, err := filepath.Glob(filepath.Join(store.EventsDir(dataDir), "*.ndjson"))
	s.Require().NoError(err)
	var out []T
	for _, file := range files {
		data, err := os.ReadFile(file) //nolint:gosec // the test's own temp folder
		s.Require().NoError(err)
		for line := range bytes.Lines(data) {
			var rec T
			if bytes.HasPrefix(line, []byte(`{"record_type":"`+recordType+`"`)) {
				s.Require().NoError(json.Unmarshal(line, &rec))
				out = append(out, rec)
			}
		}
	}
	return out
}

// fakeSource sends its records, then returns, or with runUntilStopped waits for the context to
// end, as eslogger does.
type fakeSource struct {
	recs            []eslogger.Record
	runUntilStopped bool
	sent            chan struct{}
	restarts        atomic.Int64
	state           eslogger.State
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
	return eslogger.Stats{State: f.state, Restarts: f.restarts.Load()}
}

// closeOf is r marked as the file.write of a close.
func closeOf(r eslogger.Record) eslogger.Record {
	r.FromClose = true
	return r
}

func rec(kind event.Kind, p event.Proc) eslogger.Record {
	ev := event.Event{RecordType: event.RecordTypeEvent, Time: t0, Source: eslogger.Source, Kind: kind, Proc: p}
	if kind != event.KindProcExec && kind != event.KindProcFork && kind != event.KindProcExit {
		ev.File = &event.File{Path: "/Users/dev/work/main.go"}
	}
	return eslogger.Record{Event: ev}
}
