package control

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/health"
)

type ServerSuite struct {
	suite.Suite

	dir string
}

func TestServerSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ServerSuite))
}

func (s *ServerSuite) SetupTest() {
	// A socket path must fit in 104 bytes, which the test's own temp folder can exceed.
	dir, err := os.MkdirTemp("", "control")
	s.Require().NoError(err)
	s.dir = dir
}

func (s *ServerSuite) TearDownTest() {
	s.Require().NoError(os.RemoveAll(s.dir))
}

func (s *ServerSuite) SetupSubTest() {
	s.TearDownTest()
	s.SetupTest()
}

func (s *ServerSuite) TestListenReplacesOnlyASocket() {
	cases := []struct {
		name    string
		before  func(path string)
		wantErr string
	}{
		{name: "nothing at the path", before: func(string) {}},
		{name: "socket an earlier run left is replaced", before: func(path string) {
			l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
			s.Require().NoError(err)
			l.SetUnlinkOnClose(false)
			s.Require().NoError(l.Close())
		}},
		{name: "regular file is kept and refused", before: func(path string) {
			s.Require().NoError(os.WriteFile(path, []byte("keep"), 0o600))
		}, wantErr: "not a socket"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			path := filepath.Join(s.dir, "s")
			c.before(path)

			l, err := Listen(path, -1)

			if c.wantErr != "" {
				s.Require().ErrorContains(err, c.wantErr)
				kept, err := fs.ReadFile(os.DirFS(s.dir), "s")
				s.Require().NoError(err)
				s.Equal("keep", string(kept))
				return
			}
			s.Require().NoError(err)
			defer func() { s.Require().NoError(l.Close()) }()
			info, err := os.Lstat(path)
			s.Require().NoError(err)
			s.Equal(fs.ModeSocket|0o660, info.Mode())
		})
	}
}

func (s *ServerSuite) TestServeAnswersWithinItsBounds() {
	cases := []struct {
		name      string
		request   string
		wantReply Reply
	}{
		{name: "status request gets the handler's reply", request: `{"op":"status"}`, wantReply: Reply{Status: &Status{State: health.StateRecording}}},
		{name: "request over 4 KiB is refused", request: `{"op":"` + strings.Repeat("x", maxRequest) + `"}`, wantReply: Reply{Error: ReplyTooLarge}},
		{name: "request that is not JSON is refused", request: "status\n", wantReply: Reply{Error: replyUnreadable + "invalid character 's' looking for beginning of value"}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			path := s.serve(func(context.Context, Request, *net.UnixConn) Reply {
				return Reply{Status: &Status{State: health.StateRecording}}
			})

			s.Equal(c.wantReply, s.send(path, c.request))
		})
	}
}

func (s *ServerSuite) TestAClientThatSendsNothingIsCutOffAtTheDeadline() {
	path := s.serve(func(context.Context, Request, *net.UnixConn) Reply { return Reply{} })
	conn, err := new(net.Dialer).DialContext(s.T().Context(), "unix", path)
	s.Require().NoError(err)
	defer func() { _ = conn.Close() }()
	start := time.Now()

	got, err := io.ReadAll(conn)

	s.Require().NoError(err)
	s.Empty(got, "the reply is not written past the deadline either")
	s.WithinDuration(start.Add(deadline), time.Now(), time.Second)
}

func (s *ServerSuite) TestAConnectionPastTheLimitIsToldItIsBusy() {
	release := make(chan struct{})
	var started sync.WaitGroup
	started.Add(maxConns)
	path := s.serve(func(context.Context, Request, *net.UnixConn) Reply {
		started.Done()
		<-release
		return Reply{Status: &Status{State: health.StateRecording}}
	})
	var held sync.WaitGroup
	errs := make([]error, maxConns)
	for i := range maxConns {
		held.Go(func() { _, errs[i] = Ask(s.T().Context(), path, Request{Op: OpStatus}) })
	}
	started.Wait()

	reply, err := Ask(s.T().Context(), path, Request{Op: OpStatus})

	s.Require().NoError(err)
	s.Equal(ReplyBusy, reply.Error)
	close(release)
	held.Wait()
	for _, err := range errs {
		s.Require().NoError(err, "the connections within the limit are answered")
	}
}

// serve answers on a new socket with handle until the test ends, and returns the socket's path.
func (s *ServerSuite) serve(handle Handler) string {
	path := filepath.Join(s.dir, "s")
	l, err := Listen(path, -1)
	s.Require().NoError(err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- Serve(ctx, l, handle) }()
	s.T().Cleanup(func() {
		cancel()
		s.NoError(<-done)
	})
	return path
}

// send writes request to the socket at path as it is, and decodes the reply.
func (s *ServerSuite) send(path, request string) Reply {
	conn, err := new(net.Dialer).DialContext(s.T().Context(), "unix", path)
	s.Require().NoError(err)
	defer func() { _ = conn.Close() }()
	_, err = conn.Write([]byte(request))
	s.Require().NoError(err)
	var reply Reply
	s.Require().NoError(json.NewDecoder(conn).Decode(&reply))
	return reply
}
