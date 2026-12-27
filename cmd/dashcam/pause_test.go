package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
)

type PauseSuite struct {
	cliSuite
}

func TestPauseSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(PauseSuite))
}

const (
	argsPauseHour = "pause --for 1h"
	argsResume    = "resume"

	wantWholeSeconds = "whole seconds"
)

func (s *PauseSuite) TestPauseAndResumeAskDashcamd() {
	paused := &health.Paused{By: event.ByCLI, Since: testNow}
	pausedForAnHour := &health.Paused{By: event.ByCLI, Since: testNow, Until: testNow.Add(time.Hour)}
	cases := []struct {
		name  string
		args  string
		reply control.Reply
		want  control.Request
		out   string
	}{
		{
			name: "pause for an hour says when recording starts again, in the local zone", args: argsPauseHour,
			reply: control.Reply{Paused: pausedForAnHour},
			want:  control.Request{Op: control.OpPause, ForSeconds: 3600},
			out:   "recording paused until 2026-11-27 05:00:00 UTC-8\n",
		},
		{
			name: "pause until resumed sends no length", args: "pause --until-resume",
			reply: control.Reply{Paused: paused},
			want:  control.Request{Op: control.OpPause},
			out:   "recording paused until resumed\n",
		},
		{
			name: "resume", args: argsResume,
			want: control.Request{Op: control.OpResume},
			out:  "recording resumed\n",
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			path := s.socketPath()
			got := s.serve(path, c.reply)
			out, err := s.runAt(path, c.args)
			s.Require().NoError(err)
			s.Equal(c.out, out)
			s.Equal(c.want, <-got)
		})
	}
}

func (s *PauseSuite) TestARefusalIsAnErrorThatGivesDashcamdsReason() {
	const refusal = "refused: run it with sudo, or approve it in Dashcam.app"
	for _, args := range []string{argsPauseHour, argsResume} {
		s.Run(args, func() {
			path := s.socketPath()
			s.serve(path, control.Reply{Error: refusal})
			out, err := s.runAt(path, args)
			s.Require().ErrorIs(err, errRefused)
			s.Require().ErrorContains(err, refusal)
			s.Empty(out)
		})
	}
}

func (s *PauseSuite) TestASocketThatCannotBeReachedSaysWhatToDo() {
	cases := []struct {
		name    string
		prepare func(path string)
		wantErr error
	}{
		{name: "no socket", prepare: func(string) {}, wantErr: errNotListening},
		{name: "a socket an ended dashcamd left there", prepare: func(path string) {
			l, err := control.Listen(s.T().Context(), path, -1)
			s.Require().NoError(err)
			l.SetUnlinkOnClose(false)
			s.Require().NoError(l.Close())
		}, wantErr: errNotListening},
		{name: "a socket this user may not open", prepare: func(path string) {
			if os.Geteuid() == 0 {
				s.T().Skip("root may open every socket")
			}
			s.serve(path, control.Reply{})
			s.Require().NoError(os.Chmod(path, 0))
		}, wantErr: errNeedsSudo},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			path := s.socketPath()
			c.prepare(path)
			_, err := s.runAt(path, argsResume)
			s.Require().ErrorIs(err, c.wantErr)
		})
	}
}

func (s *PauseSuite) TestPauseNeedsExactlyOneLength() {
	cases := []struct {
		name string
		args string
		want string
	}{
		{name: "neither flag", args: "pause", want: "at least one of the flags"},
		{name: "both flags", args: "pause --for 1h --until-resume", want: "none of the others can be"},
		{name: "a length of zero, which would last until resumed", args: "pause --for 0s", want: wantWholeSeconds},
		{name: "a length under a second", args: "pause --for 200ms", want: wantWholeSeconds},
		{name: "a negative length", args: "pause --for -1h", want: wantWholeSeconds},
		{name: "until-resume turned off", args: "pause --until-resume=false", want: "use --for"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			_, err := s.runAt(s.socketPath(), c.args)
			s.Require().ErrorContains(err, c.want)
		})
	}
}

// socketPath returns a path for a socket in a new folder. A path under T.TempDir can be longer than
// the 104 bytes macOS allows a socket.
func (s *PauseSuite) socketPath() string {
	dir, err := os.MkdirTemp("", "dashcam")
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(os.RemoveAll(dir)) })
	return filepath.Join(dir, "s")
}

// serve answers every request at path with reply, and sends the requests it gets to the channel it
// returns.
func (s *PauseSuite) serve(path string, reply control.Reply) <-chan control.Request {
	l, err := control.Listen(s.T().Context(), path, -1)
	s.Require().NoError(err)
	got := make(chan control.Request, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		done <- control.Serve(ctx, l, func(_ context.Context, req control.Request, _ *net.UnixConn) control.Reply {
			got <- req
			return reply
		})
	}()
	s.T().Cleanup(func() {
		cancel()
		s.NoError(<-done)
	})
	return got
}

func (s *PauseSuite) runAt(path, args string) (stdout string, err error) {
	stdout, _, err = s.run(false, append(strings.Fields(args), "--socket", path)...)
	return stdout, err
}
