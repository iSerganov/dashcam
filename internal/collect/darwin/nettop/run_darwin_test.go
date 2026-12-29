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

	"github.com/iSerganov/dashcam/internal/collect"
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

func (s *RunSuite) TestRunReturnsWhileItsReaderIsStalled() {
	sample, err := os.ReadFile(filepath.Join("testdata", "sample.csv"))
	s.Require().NoError(err)
	dir := s.T().TempDir()
	root, err := os.OpenRoot(dir)
	s.Require().NoError(err)
	defer func() { _ = root.Close() }()
	s.Require().NoError(root.WriteFile("samples.csv", append(sample, sample...), 0o600))
	lines := filepath.Join(dir, "samples.csv")
	sup := s.supervisor(fake{lines: lines})
	out := make(chan []collect.Flow, 1)
	stop := s.startWith(sup, out)

	s.Eventually(func() bool { return len(out) == 1 }, 5*time.Second, 10*time.Millisecond,
		"the first sample fills the channel and the next one waits for room")
	stop()
}

func (s *RunSuite) TestAMissingNettopIsRetriedWithoutPanicking() {
	sup := New(Config{Path: filepath.Join(s.T().TempDir(), "absent"), Logger: slog.New(slog.DiscardHandler)})
	sup.loop.Backoff.Min = 10 * time.Millisecond
	_, stop := s.start(sup)

	s.Eventually(func() bool { return sup.Restarts() >= 2 }, 5*time.Second, 10*time.Millisecond)
	stop()
}

// fake configures testdata/fake-nettop.sh. Empty fields are left unset; lines is a file of
// testdata or an absolute path.
type fake struct {
	lines, pgid, exit string
}

func (s *RunSuite) run(f fake) (*Supervisor, chan []collect.Flow, func()) {
	sup := s.supervisor(f)
	out, stop := s.start(sup)
	return sup, out, stop
}

// supervisor writes a wrapper that runs the fake with f's settings, and returns a Supervisor
// that runs the wrapper and restarts it after 10 ms.
func (s *RunSuite) supervisor(f fake) *Supervisor {
	fakePath, err := filepath.Abs(filepath.Join("testdata", "fake-nettop.sh"))
	s.Require().NoError(err)
	if f.lines != "" && !filepath.IsAbs(f.lines) {
		f.lines, err = filepath.Abs(filepath.Join("testdata", f.lines))
		s.Require().NoError(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nexport FAKE_LINES='%s' FAKE_PGID='%s' FAKE_EXIT='%s'\nexec /bin/sh '%s' \"$@\"\n",
		f.lines, f.pgid, f.exit, fakePath)
	wrapper := filepath.Join(s.T().TempDir(), "nettop")
	s.Require().NoError(os.WriteFile(wrapper, []byte(script), 0o700)) //nolint:gosec // the wrapper must be executable
	sup := New(Config{Path: wrapper, Logger: slog.New(slog.DiscardHandler)})
	sup.loop.Backoff.Min = 10 * time.Millisecond
	return sup
}

// start runs sup until the test ends or stop is called. stop returns once Run has returned.
func (s *RunSuite) start(sup *Supervisor) (chan []collect.Flow, func()) {
	out := make(chan []collect.Flow, 1000)
	return out, s.startWith(sup, out)
}

// startWith runs sup on out until the test ends or the returned stop is called.
func (s *RunSuite) startWith(sup *Supervisor, out chan []collect.Flow) func() {
	ctx, cancel := context.WithCancel(context.Background())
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
	return stop
}

func (s *RunSuite) receive(out chan []collect.Flow) []collect.Flow {
	select {
	case flows := <-out:
		return flows
	case <-time.After(5 * time.Second):
		s.FailNow("no sample arrived")
		return nil
	}
}
