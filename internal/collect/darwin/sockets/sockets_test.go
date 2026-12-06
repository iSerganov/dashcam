//go:build darwin && cgo

package sockets

import (
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type SocketsSuite struct {
	suite.Suite
}

func TestSocketsSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(SocketsSuite))
}

var initTime = time.Now()

func (s *SocketsSuite) TestSeesAnEstablishedTCPConnectionAndItsListener() {
	done := make(chan struct{})
	client, listener := s.pair(done)
	defer func() { _ = listener.Close() }()
	defer close(done)
	defer func() { _ = client.Close() }()

	got := s.self().Sockets

	local := netip.MustParseAddrPort(client.LocalAddr().String())
	remote := netip.MustParseAddrPort(listener.Addr().String())
	established := Socket{Proto: TCP, Local: local, Remote: remote, State: "ESTABLISHED"}
	s.Contains(got, established)
	s.True(established.Connected())
	listening := Socket{Proto: TCP, Local: remote, Remote: netip.AddrPortFrom(netip.IPv4Unspecified(), 0), State: "LISTEN"}
	s.Contains(got, listening)
	s.False(listening.Connected())
}

func (s *SocketsSuite) TestSeesAConnectedUDPSocketWithNoState() {
	conn, err := new(net.Dialer).DialContext(s.T().Context(), "udp", "127.0.0.1:9")
	s.Require().NoError(err)
	defer func() { _ = conn.Close() }()

	got := s.self().Sockets

	s.Contains(got, Socket{
		Proto: UDP, Local: netip.MustParseAddrPort(conn.LocalAddr().String()),
		Remote: netip.MustParseAddrPort("127.0.0.1:9"), State: StateNone,
	})
}

func (s *SocketsSuite) TestAClosedSocketIsGone() {
	done := make(chan struct{})
	client, listener := s.pair(done)
	defer func() { _ = listener.Close() }()
	local := netip.MustParseAddrPort(client.LocalAddr().String())
	s.Require().NoError(client.Close())
	close(done)

	for _, sk := range s.self().Sockets {
		s.NotEqual(local, sk.Local, "the closed connection's socket is still listed")
	}
}

func (s *SocketsSuite) TestReportsWhenTheProcessStarted() {
	p := s.self()

	s.False(p.Start.IsZero())
	s.False(p.Start.After(initTime), "the test binary started before its package initialized")
	s.Less(time.Since(p.Start), 24*time.Hour)
}

func (s *SocketsSuite) TestLeavesOutAProcessThatCannotBeRead() {
	const noSuchPID = 1 << 30

	procs := Snapshot([]int{noSuchPID, os.Getpid()})

	s.Require().Len(procs, 1)
	s.Equal(os.Getpid(), procs[0].PID)
}

func (s *SocketsSuite) TestIsAvailableWithCgo() {
	s.True(Available())
}

// self returns this process's sockets from a snapshot of it.
func (s *SocketsSuite) self() Process {
	procs := Snapshot([]int{os.Getpid()})
	s.Require().Len(procs, 1)
	return procs[0]
}

// pair opens a TCP connection to a local listener and returns the client's end, which holds the
// connection's socket in this process.
func (s *SocketsSuite) pair(done <-chan struct{}) (client net.Conn, listener net.Listener) {
	listener, err := new(net.ListenConfig).Listen(s.T().Context(), "tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	go func() {
		if c, err := listener.Accept(); err == nil {
			<-done
			_ = c.Close()
		}
	}()
	client, err = new(net.Dialer).DialContext(s.T().Context(), "tcp", listener.Addr().String())
	s.Require().NoError(err)
	return client, listener
}
