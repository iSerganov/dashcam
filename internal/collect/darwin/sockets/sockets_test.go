//go:build darwin && cgo

package sockets

import (
	"crypto/sha256"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"syscall"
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

func (s *SocketsSuite) TestSeesBothEndsOfATCPConnectionAndItsListener() {
	loopback := netip.MustParseAddr("127.0.0.1")
	tests := []struct {
		name         string
		listenOn     string
		wantListenIP netip.Addr
		wantPeerIP   netip.Addr
	}{
		{"IPv4 listener", "127.0.0.1:0", loopback, netip.IPv4Unspecified()},
		{"dual-stack listener reached over IPv4", ":0", netip.IPv6Unspecified(), netip.IPv6Unspecified()},
	}
	for _, tt := range tests {
		s.Run(tt.name, func() {
			done := make(chan struct{})
			client, listener := s.pair(tt.listenOn, done)
			defer func() { _ = listener.Close() }()
			defer close(done)
			defer func() { _ = client.Close() }()

			got := s.self().Sockets

			clientAddr := netip.MustParseAddrPort(client.LocalAddr().String())
			port := netip.MustParseAddrPort(listener.Addr().String()).Port()
			server := netip.AddrPortFrom(loopback, port)
			s.Contains(got, Socket{Proto: TCP, Local: clientAddr, Remote: server, State: "ESTABLISHED"})
			s.Contains(got, Socket{Proto: TCP, Local: server, Remote: clientAddr, State: "ESTABLISHED"})
			listening := Socket{
				Proto: TCP, Local: netip.AddrPortFrom(tt.wantListenIP, port),
				Remote: netip.AddrPortFrom(tt.wantPeerIP, 0), State: "LISTEN",
			}
			s.Contains(got, listening)
			s.False(listening.Connected())
			s.True(Socket{Remote: server}.Connected())
		})
	}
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

func (s *SocketsSuite) TestLeavesOutSocketsThatAreNeitherTCPNorUDP() {
	before := len(s.self().Sockets)
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, syscall.IPPROTO_ICMP)
	if err != nil {
		s.T().Skipf("cannot open an ICMP socket: %v", err)
	}
	defer func() { _ = syscall.Close(fd) }()

	s.Len(s.self().Sockets, before)
}

func (s *SocketsSuite) TestAClosedSocketIsGone() {
	done := make(chan struct{})
	client, listener := s.pair("127.0.0.1:0", done)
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

func (s *SocketsSuite) TestUsageGrowsAsTheProcessRuns() {
	before, read := UsageOf(os.Getpid())
	s.Require().True(read)

	for end := time.Now().Add(50 * time.Millisecond); time.Now().Before(end); {
		_ = sha256.Sum256([]byte("spin"))
	}
	after, read := UsageOf(os.Getpid())

	s.Require().True(read)
	s.Greater(after.CPU, before.CPU)
	s.Positive(after.PeakMem)
	s.Equal(before.Born, after.Born)
}

func (s *SocketsSuite) TestUsageAnswersForAnExitedProcessUntilItIsReaped() {
	child := exec.CommandContext(s.T().Context(), "/bin/sleep", "5")
	s.Require().NoError(child.Start())
	pid := child.Process.Pid
	alive, read := UsageOf(pid)
	s.Require().True(read)

	s.Require().NoError(child.Process.Kill())
	s.Require().Eventually(func() bool { _, running := startOf(pid); return !running }, 5*time.Second, 10*time.Millisecond)
	exited, read := UsageOf(pid)
	_ = child.Wait()
	_, readReaped := UsageOf(pid)

	s.Require().True(read, "a process not yet reaped still has its usage")
	s.Equal(alive.Born, exited.Born)
	s.GreaterOrEqual(exited.CPU, alive.CPU)
	s.False(readReaped)
}

func (s *SocketsSuite) TestIsAvailableWithCgo() {
	s.True(Available())
}

func (s *SocketsSuite) self() Process {
	procs := Snapshot([]int{os.Getpid()})
	s.Require().Len(procs, 1)
	return procs[0]
}

func (s *SocketsSuite) pair(listenOn string, done <-chan struct{}) (client net.Conn, listener net.Listener) {
	listener, err := new(net.ListenConfig).Listen(s.T().Context(), "tcp", listenOn)
	s.Require().NoError(err)
	accepted := make(chan struct{})
	go func() {
		if c, err := listener.Accept(); err == nil {
			close(accepted)
			<-done
			_ = c.Close()
		}
	}()
	port := netip.MustParseAddrPort(listener.Addr().String()).Port()
	target := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port)
	client, err = new(net.Dialer).DialContext(s.T().Context(), "tcp", target.String())
	s.Require().NoError(err)
	// The server's end exists only once the listener has accepted the connection.
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		s.FailNow("the listener did not accept the connection")
	}
	return client, listener
}
