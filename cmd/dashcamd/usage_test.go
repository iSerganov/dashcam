package main

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
)

type UsageSuite struct {
	suite.Suite
}

func TestUsageSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(UsageSuite))
}

// usageOf is a usage of cpu milliseconds, by the process born at born.
func usageOf(cpu int64, born uint64) procUsage {
	return procUsage{cpu: time.Duration(cpu) * time.Millisecond, peakMem: 4096, diskRead: 10, diskWritten: 20, born: born}
}

// readsAs is a usage reader that answers u for every PID, or nothing when read is false.
func readsAs(u procUsage, read bool) func(int) (procUsage, bool) {
	return func(int) (procUsage, bool) { return u, read }
}

func (s *UsageSuite) TestAnExitGetsItsUsageReadAtTheExitOrElseItsLastSample() {
	sampledAt := t0.Add(-time.Second)
	last := map[int]usageSample{child: {usage: usageOf(800, 1), at: sampledAt}}
	cases := []struct {
		name          string
		read          func(int) (procUsage, bool)
		samples       map[int]usageSample
		wantCPU       int64
		wantSampledAt time.Time
		wantNoExit    bool
	}{
		{"the same process read at its exit gives exact numbers", readsAs(usageOf(900, 1), true), last, 900, time.Time{}, false},
		{"a process already reaped gives its last sample", readsAs(procUsage{}, false), last, 800, sampledAt, false},
		{"a reused PID gives the last sample of the process that exited", readsAs(usageOf(5, 2), true), last, 800, sampledAt, false},
		{"a process never sampled but still readable gives exact numbers", readsAs(usageOf(30, 7), true), nil, 30, time.Time{}, false},
		{"a build that cannot read usage gives the last sample", nil, last, 800, sampledAt, false},
		{"a process never sampled and gone gives no usage", readsAs(procUsage{}, false), nil, 0, time.Time{}, true},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			samples := map[int]usageSample{}
			maps.Copy(samples, c.samples)
			r := &recorder{readUsage: c.read, usage: samples}
			ev := &event.Event{Kind: event.KindProcExit, Proc: event.Proc{PID: child}}

			r.fillUsage(ev)

			s.NotContains(r.usage, child, "the sample of an exited process is dropped")
			if c.wantNoExit {
				s.Nil(ev.Proc.Exit)
				return
			}
			s.Require().NotNil(ev.Proc.Exit)
			s.Equal(c.wantCPU, ev.Proc.Exit.CPUMS)
			s.Equal(c.wantSampledAt, ev.Proc.Exit.SampledAt)
			s.Equal(int64(4096), ev.Proc.Exit.PeakMem)
		})
	}
}

func (s *UsageSuite) TestSamplingKeepsTheLastSampleOfAProcessItCannotReadAndForgetsUntrackedOnes() {
	cases := []struct {
		name      string
		read      bool
		lastUsage time.Time
		wantAt    time.Time
		// wantUntracked is whether the sample of a process the tree does not track is still held.
		wantUntracked bool
	}{
		{"a readable process gets a fresh sample", true, t0.Add(-usageEvery), t0, false},
		{"an unreadable tracked process keeps its last sample", false, t0.Add(-usageEvery), t0.Add(-time.Hour), false},
		{"nothing is read sooner than usageEvery after the last time", true, t0.Add(-time.Millisecond), t0.Add(-time.Hour), true},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			tree := proctree.New([]string{claude})
			tree.Seed([]proctree.Proc{{PID: seeded, PPID: 1, Name: claude}})
			old := usageSample{usage: usageOf(1, 1), at: t0.Add(-time.Hour)}
			r := &recorder{
				now: func() time.Time { return t0 }, tree: tree, readUsage: readsAs(usageOf(2, 1), c.read),
				lastUsage: c.lastUsage, usage: map[int]usageSample{seeded: old, other: old},
			}

			r.sampleUsage()

			s.Require().Contains(r.usage, seeded)
			s.Equal(c.wantAt, r.usage[seeded].at)
			_, held := r.usage[other]
			s.Equal(c.wantUntracked, held)
		})
	}
}

func (s *RecordSuite) TestAnExitCarriesItsUsageAndAddsItsCPUToTheSession() {
	r := s.recorder(&fakeSource{recs: []eslogger.Record{
		rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Cwd: workDir}),
		rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
		rec(event.KindProcExit, event.Proc{PID: child}),
	}})
	r.running = func() ([]proctree.Proc, error) { return nil, nil }
	r.readUsage = readsAs(usageOf(1500, 1), true)

	s.Require().NoError(r.run(context.Background()))

	events := s.stored(r.cfg.dataDir)
	s.Require().Len(events, 3)
	s.Require().NotNil(events[2].Proc.Exit)
	s.Equal(int64(1500), events[2].Proc.Exit.CPUMS)
	sessions := segmentRecords[event.SessionRecord](s, r.cfg.dataDir, "session")
	s.Require().NotEmpty(sessions)
	s.InDelta(1.5, sessions[len(sessions)-1].CPUS, 1e-9)
}

func (s *RecordSuite) TestTheExecOfAFileTheSessionWroteIsMarked() {
	const tool = workDir + "/tool.sh"
	cases := []struct {
		name   string
		exe    string
		script string
		args   []string
		want   bool
	}{
		{"a program it wrote", tool, "", nil, true},
		{"a script it wrote, run by its shebang line", "/bin/sh", tool, nil, true},
		{"a script it wrote, given to an interpreter by a relative path", "/bin/bash", "", []string{"bash", "tool.sh"}, true},
		{"an interpreter given a command, not a script", "/bin/bash", "", []string{"bash", "-c", "make"}, false},
		{"a program it did not write", "/usr/bin/git", "", nil, false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			written := closeOf(rec(event.KindFileWrite, event.Proc{PID: child}))
			written.Event.File.Path = tool
			run := rec(event.KindProcExec, event.Proc{PID: child, PPID: agent, Exe: c.exe, Args: c.args, Cwd: workDir})
			run.Script = c.script
			r := s.recorder(&fakeSource{recs: []eslogger.Record{
				rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Cwd: workDir}),
				rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
				written,
				run,
			}})
			r.running = func() ([]proctree.Proc, error) { return nil, nil }

			s.Require().NoError(r.run(context.Background()))

			events := s.stored(r.cfg.dataDir)
			s.Require().Len(events, 4)
			s.Equal(event.KindProcExec, events[3].Kind)
			s.Equal(c.want, events[3].Proc.WrittenInSession)
		})
	}
}

func (s *UsageSuite) TestInterpretedFindsTheScriptAnInterpreterRuns() {
	cases := []struct {
		name string
		proc event.Proc
		want string
	}{
		{"a script by a relative path is joined to the working folder", event.Proc{
			Exe: "/usr/bin/python3", Args: []string{"python3", "build.py"}, Cwd: "/Users/dev/w",
		}, "/Users/dev/w/build.py"},
		{"flags before the script are passed over", event.Proc{
			Exe: "/opt/homebrew/bin/node", Args: []string{"node", "--inspect", "/Users/dev/w/x.js"}, Cwd: "/tmp",
		}, "/Users/dev/w/x.js"},
		{"a versioned python is an interpreter", event.Proc{
			Exe: "/usr/local/bin/python3.12", Args: []string{"python3.12", "/tmp/a.py"},
		}, "/tmp/a.py"},
		{"a program that is no interpreter has no script", event.Proc{
			Exe: "/usr/bin/git", Args: []string{"git", "status"}, Cwd: "/Users/dev/w",
		}, ""},
		{"an interpreter with only flags has no script", event.Proc{Exe: "/bin/zsh", Args: []string{"zsh", "-l"}}, ""},
		{"an interpreter with no arguments has no script", event.Proc{Exe: "/bin/sh"}, ""},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, interpreted(c.proc))
		})
	}
}
