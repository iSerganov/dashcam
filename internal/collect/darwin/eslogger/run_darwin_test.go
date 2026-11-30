//go:build darwin

package eslogger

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

func (s *RunSuite) TestEventsTheEsloggerDoesNotOfferAreListed() {
	list := filepath.Join(s.T().TempDir(), "list-events.txt")
	offered := strings.ReplaceAll(strings.ReplaceAll(s.readList(), "\nkextload\n", "\n"), "\ntrace\n", "\n")
	s.Require().NoError(os.WriteFile(list, []byte(offered), 0o600))
	sup, _, _ := s.run(fake{list: list})

	s.Eventually(func() bool { return sup.Stats().State == StateRunning }, 5*time.Second, 10*time.Millisecond)
	s.Equal([]string{"kextload", "trace"}, sup.Stats().Missing)
	s.Len(sup.Stats().Subscribed, len(decoders)-2)
}

func (s *RunSuite) TestTheChildRunsInItsOwnProcessGroupAndStopsWithTheContext() {
	dir := s.T().TempDir()
	_, _, stop := s.run(fake{pgid: filepath.Join(dir, "pgid")})

	var pgid int
	s.Require().Eventually(func() bool {
		raw, err := fs.ReadFile(os.DirFS(dir), "pgid")
		pgid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil && pgid != 0
	}, 5*time.Second, 10*time.Millisecond)
	s.NotEqual(syscall.Getpgrp(), pgid)

	stop()
	s.Eventually(func() bool { return syscall.Kill(-pgid, 0) == syscall.ESRCH }, time.Second, 10*time.Millisecond,
		"the child's process group is gone")
}

func (s *RunSuite) TestAnExitedEsloggerIsStartedAgain() {
	sup, out, _ := s.run(fake{lines: []string{filepath.Join(recordedDir(s.T()), "exit.ndjson")}, exit: "1"})

	s.Eventually(func() bool { return sup.Stats().Restarts >= 2 }, 5*time.Second, 10*time.Millisecond)
	s.receive(out)
}

func (s *RunSuite) TestRestartsBackOffAndStartOverAfterALongRun() {
	sup := New(Config{})
	cases := []struct {
		name      string
		last, ran time.Duration
		want      time.Duration
	}{
		{"the first restart waits a second", 0, time.Millisecond, time.Second},
		{"a quick exit doubles the wait", 4 * time.Second, time.Millisecond, 8 * time.Second},
		{"the wait stops at 30 seconds", 16 * time.Second, time.Millisecond, 30 * time.Second},
		{"a run of a minute starts the wait over", 30 * time.Second, time.Minute, time.Second},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, sup.backoff(c.last, c.ran))
		})
	}
}

func (s *RunSuite) TestARefusalForFullDiskAccessIsReported() {
	sup, _, _ := s.run(fake{stderr: "ERROR: ES_NEW_CLIENT_RESULT_ERR_NOT_PERMITTED: grant Full Disk Access", exit: "1"})

	s.Eventually(func() bool {
		st := sup.Stats()
		return st.State == StateNoFullDiskAccess && st.Restarts >= 2
	}, 5*time.Second, 10*time.Millisecond)
}

// fake configures testdata/fake-eslogger.sh. Empty fields are left unset.
type fake struct {
	list   string
	lines  []string
	stderr string
	pgid   string
	exit   string
}

// supervisor writes a wrapper that runs the fake with f's settings, and returns a Supervisor
// that runs the wrapper and restarts it after 10 ms.
func (s *RunSuite) supervisor(f fake) *Supervisor {
	fakePath, err := filepath.Abs(filepath.Join("testdata", "fake-eslogger.sh"))
	s.Require().NoError(err)
	if f.list == "" {
		f.list = filepath.Join(recordedDir(s.T()), "list-events.txt")
	}
	script := fmt.Sprintf("#!/bin/sh\nexport FAKE_LIST='%s' FAKE_LINES='%s' FAKE_STDERR='%s' FAKE_PGID='%s' FAKE_EXIT='%s'\n"+
		"exec /bin/sh '%s' \"$@\"\n", f.list, strings.Join(f.lines, " "), f.stderr, f.pgid, f.exit, fakePath)
	wrapper := filepath.Join(s.T().TempDir(), "eslogger")
	s.Require().NoError(os.WriteFile(wrapper, []byte(script), 0o700)) //nolint:gosec // the wrapper must be executable
	sup := New(Config{Path: wrapper, Logger: slog.New(slog.DiscardHandler)})
	sup.minDelay = 10 * time.Millisecond
	return sup
}

func (s *RunSuite) run(f fake) (*Supervisor, chan Record, func()) {
	sup := s.supervisor(f)
	out, stop := s.start(sup)
	return sup, out, stop
}

// start runs sup until the test ends or stop is called. stop returns once Run has returned.
func (s *RunSuite) start(sup *Supervisor) (chan Record, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan Record, 1000)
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

func (s *RunSuite) receive(out chan Record) {
	select {
	case <-out:
	case <-time.After(5 * time.Second):
		s.FailNow("no record arrived")
	}
}

func (s *RunSuite) readList() string {
	raw, err := os.ReadFile(filepath.Join(recordedDir(s.T()), "list-events.txt"))
	s.Require().NoError(err)
	return "\n" + string(raw)
}

func recordedDir(tb testing.TB) string {
	tb.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "testdata", "eslogger", "26.5"))
	if err != nil {
		tb.Fatal(err)
	}
	return dir
}
