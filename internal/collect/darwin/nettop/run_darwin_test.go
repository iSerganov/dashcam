//go:build darwin

package nettop

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type RunSuite struct {
	suite.Suite
}

func TestRunSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(RunSuite))
}

func (s *RunSuite) TestSamplesFromATerminalReachTheChannel() {
	_, out, _ := s.run(fake{lines: "sample.csv"})

	first := s.receive(out)
	s.Len(first, 3)
	s.Equal(4242, first[0].PID)
}

func (s *RunSuite) TestTheChildRunsInItsOwnProcessGroupAndStopsWithTheContext() {
	dir := s.T().TempDir()
	sup, _, stop := s.run(fake{pgid: filepath.Join(dir, "pgid")})

	var pgid int
	s.Require().Eventually(func() bool {
		raw, err := fs.ReadFile(os.DirFS(dir), "pgid")
		pgid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil && pgid != 0
	}, 5*time.Second, 10*time.Millisecond)
	s.NotEqual(syscall.Getpgrp(), pgid)
	s.True(sup.Running())

	stop()
	s.Eventually(func() bool { return syscall.Kill(-pgid, 0) == syscall.ESRCH }, time.Second, 10*time.Millisecond,
		"the child's process group is gone")
	s.False(sup.Running())
}

func (s *RunSuite) TestAnExitedNettopIsStartedAgain() {
	sup, out, _ := s.run(fake{lines: "sample.csv", exit: "1"})

	s.Eventually(func() bool { return sup.Restarts() >= 2 }, 5*time.Second, 10*time.Millisecond)
	s.NotEmpty(s.receive(out))
}

func (s *RunSuite) TestRestartsBackOffAndStartOverAfterALongRun() {
	sup := New(Config{})
	tests := []struct {
		name      string
		last, ran time.Duration
		want      time.Duration
	}{
		{"the first restart waits a second", 0, time.Millisecond, time.Second},
		{"a quick exit doubles the wait", 4 * time.Second, time.Millisecond, 8 * time.Second},
		{"the wait stops at 30 seconds", 16 * time.Second, time.Millisecond, 30 * time.Second},
		{"a run of a minute starts the wait over", 30 * time.Second, time.Minute, time.Second},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			s.Equal(tc.want, sup.backoff(tc.last, tc.ran))
		})
	}
}

func (s *RunSuite) TestAMissingNettopIsRetriedWithoutPanicking() {
	sup := New(Config{Path: filepath.Join(s.T().TempDir(), "absent"), Logger: slog.New(slog.DiscardHandler)})
	sup.minDelay = 10 * time.Millisecond
	_, stop := s.start(sup)

	s.Eventually(func() bool { return sup.Restarts() >= 2 }, 5*time.Second, 10*time.Millisecond)
	stop()
}

// fake configures testdata/fake-nettop.sh. Empty fields are left unset; lines names a file of
// testdata.
type fake struct {
	lines, pgid, exit string
}

func (s *RunSuite) run(f fake) (*Supervisor, chan []Flow, func()) {
	fakePath, err := filepath.Abs(filepath.Join("testdata", "fake-nettop.sh"))
	s.Require().NoError(err)
	if f.lines != "" {
		f.lines, err = filepath.Abs(filepath.Join("testdata", f.lines))
		s.Require().NoError(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nexport FAKE_LINES='%s' FAKE_PGID='%s' FAKE_EXIT='%s'\nexec /bin/sh '%s' \"$@\"\n",
		f.lines, f.pgid, f.exit, fakePath)
	wrapper := filepath.Join(s.T().TempDir(), "nettop")
	s.Require().NoError(os.WriteFile(wrapper, []byte(script), 0o700)) //nolint:gosec // the wrapper must be executable
	sup := New(Config{Path: wrapper, Logger: slog.New(slog.DiscardHandler)})
	sup.minDelay = 10 * time.Millisecond
	out, stop := s.start(sup)
	return sup, out, stop
}

// start runs sup until the test ends or stop is called. stop returns once Run has returned.
func (s *RunSuite) start(sup *Supervisor) (chan []Flow, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan []Flow, 1000)
	done := make(chan struct{})
	go func() {
		sup.Run(ctx, out)
		close(done)
	}()
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			s.Fail("Run did not return after the context ended")
		}
	}
	s.T().Cleanup(stop)
	return out, stop
}

func (s *RunSuite) receive(out chan []Flow) []Flow {
	select {
	case flows := <-out:
		return flows
	case <-time.After(5 * time.Second):
		s.FailNow("no sample arrived")
		return nil
	}
}
