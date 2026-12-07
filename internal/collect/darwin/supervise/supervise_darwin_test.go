//go:build darwin

package supervise_test

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/supervise"
)

type SuperviseSuite struct {
	suite.Suite
}

func TestSuperviseSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(SuperviseSuite))
}

func (s *SuperviseSuite) TestRestartsBackOffAndStartOverAfterALongRun() {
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
			s.Equal(tc.want, supervise.DefaultBackoff.Next(tc.last, tc.ran))
		})
	}
}

func (s *SuperviseSuite) TestRunRestartsUntilTheContextEnds() {
	ctx, cancel := context.WithCancel(s.T().Context())
	var runs, restarts atomic.Int32
	loop := supervise.Loop{Name: "test", Logger: slog.New(slog.DiscardHandler), Backoff: supervise.Backoff{Min: time.Millisecond}}
	done := make(chan struct{})
	go func() {
		loop.Run(ctx, func(context.Context) error {
			if runs.Add(1) == 3 {
				cancel()
			}
			return errors.New("exited")
		}, func() { restarts.Add(1) })
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		s.FailNow("Run did not return after the context ended")
	}
	s.Equal(int32(3), runs.Load())
	s.Equal(int32(2), restarts.Load(), "the run that saw the context end is not a restart")
}

func (s *SuperviseSuite) TestWaitKillsTheGroupAfterAFailedRead() {
	cmd := exec.CommandContext(s.T().Context(), "/bin/sleep", "600")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	supervise.StopGroup(cmd)
	s.Require().NoError(cmd.Start())

	readErr := errors.New("read failed")
	waited := make(chan error, 1)
	go func() { waited <- supervise.Wait(s.T().Context(), cmd, readErr) }()

	select {
	case err := <-waited:
		s.Require().ErrorIs(err, readErr)
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		s.FailNow("Wait did not end a command that was still running")
	}
}
