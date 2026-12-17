package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/collect/darwin/filehash"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
)

type HashSuite struct {
	suite.Suite
}

func TestHashSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(HashSuite))
}

const digest = "4a5b1f0c9e2d7a83b6c4f1e0d9a8b7c6e5f4a3b2c1d0e9f8a7b6c5d4e3f2a1b0"

// fakeHasher takes room jobs, and answers each with answer when it is set. It runs on the
// recorder's goroutine, as Submit does.
type fakeHasher struct {
	room    int
	jobs    []filehash.Job
	answer  func(j filehash.Job) filehash.Result
	results chan filehash.Result
}

func newFakeHasher(room int, answer func(j filehash.Job) filehash.Result) *fakeHasher {
	return &fakeHasher{room: room, answer: answer, results: make(chan filehash.Result, room)}
}

func (f *fakeHasher) Submit(j filehash.Job) bool {
	if len(f.jobs) == f.room {
		return false
	}
	f.jobs = append(f.jobs, j)
	if f.answer != nil {
		f.results <- f.answer(j)
	}
	return true
}

func (f *fakeHasher) Results() <-chan filehash.Result { return f.results }

func (f *fakeHasher) Run(ctx context.Context) { <-ctx.Done() }

func closedWrite() *event.Event {
	return &event.Event{Time: t0, Kind: event.KindFileWrite, File: &event.File{Path: workDir + "/a.go"}}
}

func truncated(f *event.File) { f.PathTruncated = true }

func (s *HashSuite) TestAClosedWriteIsStoredWithItsHashOrWhyItHasNone() {
	version, lines := &eslogger.FileVersion{Size: 140}, &event.Diff{Added: 3, Base: event.DiffHead}
	cases := []struct {
		name            string
		room            int
		version         *eslogger.FileVersion
		file            func(f *event.File)
		answer          *filehash.Result
		wantSHA256      string
		wantSkipped     event.HashSkip
		wantQuarantined bool
		wantDiff        *event.Diff
	}{
		{
			name: "a hashed file gives its digest and quarantine flag", room: 1, version: version,
			answer: &filehash.Result{SHA256: digest, Quarantined: true}, wantSHA256: digest, wantQuarantined: true,
		},
		{
			name: "a workspace file asks for its line counts and gets them", room: 1, version: version,
			file:   func(f *event.File) { f.Class = event.PathWorkspace },
			answer: &filehash.Result{SHA256: digest, Diff: lines}, wantSHA256: digest, wantDiff: lines,
		},
		{
			name: "a skipped file gives the reason", room: 1, version: version,
			answer: &filehash.Result{Skipped: event.HashChanged}, wantSkipped: event.HashChanged,
		},
		{name: "a full queue gives busy at once", version: version, wantSkipped: event.HashBusy},
		{
			name: "a secret is not hashed", room: 1, version: version,
			file: func(f *event.File) { f.Class = event.PathSecret }, wantSkipped: event.HashSecret,
		},
		{name: "a close with no stat is stored at once with no hash", room: 1},
		{name: "a path the OS cut short is stored at once with no hash", room: 1, version: version, file: truncated},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			pool := newFakeHasher(c.room, nil)
			h := newPendingHashes(pool)
			ev := closedWrite()
			if c.file != nil {
				c.file(ev.File)
			}

			got := h.start(ev, c.version, t0)
			if c.answer != nil {
				s.Require().Empty(got, "the write waits for its hash")
				s.Equal(t0.Add(hashWait), pool.jobs[0].Deadline)
				s.Equal(countsLines(ev.File), pool.jobs[0].Diff)
				res := *c.answer
				res.Key = pool.jobs[0].Key
				got = h.done(res)
			}

			s.Require().Equal([]*event.Event{ev}, got)
			s.Equal(c.wantSHA256, ev.File.SHA256)
			s.Equal(c.wantSkipped, ev.File.HashSkipped)
			s.Equal(c.wantQuarantined, ev.File.Quarantined)
			s.Equal(c.wantDiff, ev.File.Diff)
		})
	}
}

func (s *HashSuite) TestAWriteWithNoResultIsBusyAfterTheWaitAndItsLateResultIsDropped() {
	pool := newFakeHasher(2, nil)
	h := newPendingHashes(pool)
	waiting, stopping := closedWrite(), closedWrite()
	s.Require().Empty(h.start(waiting, &eslogger.FileVersion{}, t0))
	s.Require().Empty(h.start(stopping, &eslogger.FileVersion{}, t0.Add(time.Second)))

	s.Empty(h.due(t0.Add(hashWait - time.Millisecond)))
	s.Equal([]*event.Event{waiting}, h.due(t0.Add(hashWait)))
	s.Empty(h.done(filehash.Result{Key: pool.jobs[0].Key, SHA256: digest}))
	s.Equal([]*event.Event{stopping}, h.flush())
	s.Equal(event.HashBusy, stopping.File.HashSkipped)
	s.Equal(&health.Hashes{Skipped: map[string]int64{"busy": 2}}, h.health())
}

func (s *HashSuite) TestOnlyAWorkspaceFileOutsidePackageAndGitFoldersHasItsLinesCounted() {
	cases := []struct {
		name string
		file event.File
		want bool
	}{
		{"a workspace file", event.File{Path: workDir + "/main.go", Class: event.PathWorkspace}, true},
		{"an installed package's file", event.File{Path: workDir + "/node_modules/a/index.js", Class: event.PathWorkspace}, false},
		{"a file in git's own folder", event.File{Path: workDir + "/.git/config", Class: event.PathWorkspace}, false},
		{"a file outside the workspace", event.File{Path: "/tmp/a.go", Class: event.PathOther}, false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, countsLines(&c.file))
		})
	}
}

func (s *HashSuite) TestTheHealthFileCountsLineCountsDoneAndSkippedByReason() {
	pool := newFakeHasher(3, nil)
	h := newPendingHashes(pool)
	results := []filehash.Result{
		{SHA256: digest, Diff: &event.Diff{Added: 1, Base: event.DiffHead}},
		{SHA256: digest, DiffSkipped: "no_repo"},
		{SHA256: digest},
	}
	for i, res := range results {
		s.Require().Empty(h.start(closedWrite(), &eslogger.FileVersion{Size: 1}, t0))
		res.Key = pool.jobs[i].Key
		s.Require().Len(h.done(res), 1)
	}

	s.Equal(&health.Hashes{
		Hashed: 3, Skipped: map[string]int64{}, Diffed: 1, DiffSkipped: map[string]int64{"no_repo": 1},
	}, h.health())
}

func (s *HashSuite) TestTheHealthFileHasNoHashCountsWithoutAPool() {
	s.Nil(newPendingHashes(nil).health())
}

func (s *RecordSuite) TestAClosedWriteIsStoredWithItsHashOrBusyAndCountedInTheHealthFile() {
	cases := []struct {
		name            string
		answer          func(j filehash.Job) filehash.Result
		wantSHA256      string
		wantSkipped     event.HashSkip
		wantQuarantined bool
		wantHealth      *health.Hashes
	}{
		{
			name: "a hash that arrives is stored with the write",
			answer: func(j filehash.Job) filehash.Result {
				return filehash.Result{Key: j.Key, SHA256: digest, Quarantined: true}
			},
			wantSHA256: digest, wantQuarantined: true, wantHealth: &health.Hashes{Hashed: 1},
		},
		{
			name: "a hash still missing when dashcamd stops leaves the write busy", wantSkipped: event.HashBusy,
			wantHealth: &health.Hashes{Skipped: map[string]int64{"busy": 1}},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			closing := closeOf(rec(event.KindFileWrite, event.Proc{PID: child}))
			closing.Version = &eslogger.FileVersion{Size: 140}
			r := s.recorder(&fakeSource{recs: []eslogger.Record{
				rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Cwd: workDir}),
				rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
				closing,
			}})
			r.running = func() ([]proctree.Proc, error) { return nil, nil }
			r.hasher = newFakeHasher(1, c.answer)

			s.Require().NoError(r.run(context.Background()))

			events := s.stored(r.cfg.dataDir)
			s.Require().Len(events, 3)
			s.Equal(c.wantSHA256, events[2].File.SHA256)
			s.Equal(c.wantSkipped, events[2].File.HashSkipped)
			s.Equal(c.wantQuarantined, events[2].File.Quarantined)
			h, err := health.Read(r.cfg.dataDir)
			s.Require().NoError(err)
			s.Equal(c.wantHealth, h.Hashes)
		})
	}
}
