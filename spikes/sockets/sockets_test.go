//go:build darwin

package main

import (
	"net"
	"net/netip"
	"os"
	"os/exec"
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

const pollInterval = 250 * time.Millisecond

// TestOnePollSeesANewTCPConnection is G7: a connection opened just before a poll is in that poll.
func (s *SocketsSuite) TestOnePollSeesANewTCPConnection() {
	listener, err := new(net.ListenConfig).Listen(s.T().Context(), protoTCP, "127.0.0.1:0")
	s.Require().NoError(err)
	defer func() { _ = listener.Close() }()
	go func() {
		if c, err := listener.Accept(); err == nil {
			defer func() { _ = c.Close() }()
			time.Sleep(time.Second)
		}
	}()
	conn, err := new(net.Dialer).DialContext(s.T().Context(), protoTCP, listener.Addr().String())
	s.Require().NoError(err)
	defer func() { _ = conn.Close() }()

	began := time.Now()
	sockets, err := socketsOf(os.Getpid())
	took := time.Since(began)
	s.Require().NoError(err)

	want := netip.MustParseAddrPort(listener.Addr().String())
	s.Contains(sockets, socket{proto: protoTCP, local: localOf(s, conn), remote: want, state: "ESTABLISHED"})
	s.Less(took, pollInterval, "reading one process's sockets must fit in one poll")
}

func (s *SocketsSuite) TestSeesAConnectedUDPSocket() {
	conn, err := new(net.Dialer).DialContext(s.T().Context(), protoUDP, "127.0.0.1:9")
	s.Require().NoError(err)
	defer func() { _ = conn.Close() }()

	sockets, err := socketsOf(os.Getpid())
	s.Require().NoError(err)
	s.Contains(sockets, socket{proto: protoUDP, local: localOf(s, conn),
		remote: netip.MustParseAddrPort("127.0.0.1:9"), state: "-"})
}

func (s *SocketsSuite) TestTreeIncludesAChildProcess() {
	child := exec.CommandContext(s.T().Context(), "/bin/sleep", "5")
	s.Require().NoError(child.Start())
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()

	pids, err := allPIDs()
	s.Require().NoError(err)
	s.Contains(descendants([]int{os.Getpid()}, parentOf(pids)), child.Process.Pid)
	s.Equal("sleep", nameOf(child.Process.Pid))
}

func (s *SocketsSuite) TestDescendants() {
	parents := map[int]int{2: 1, 3: 2, 4: 2, 5: 9, 6: 5}
	cases := []struct {
		name  string
		roots []int
		want  []int
	}{
		{"a root with no children is returned alone", []int{7}, []int{7}},
		{"children and grandchildren are included", []int{1}, []int{1, 2, 3, 4}},
		{"two roots return both trees", []int{2, 5}, []int{2, 3, 4, 5, 6}},
		{"a root that is also a descendant is listed once", []int{1, 2}, []int{1, 2, 3, 4}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.ElementsMatch(c.want, descendants(c.roots, parents))
		})
	}
}

func (s *SocketsSuite) TestTrackerKeepsFirstAndLastSeen() {
	t := newTracker()
	sock := socket{proto: protoTCP, remote: netip.MustParseAddrPort("203.0.113.1:443"), state: "SYN_SENT"}
	start := time.Now()

	s.True(t.observe(start, 10, sock), "first sight is new")
	sock.state = "ESTABLISHED"
	s.False(t.observe(start.Add(pollInterval), 10, sock), "the same socket again is not new")
	s.True(t.observe(start, 11, sock), "the same endpoints in another process are a new flow")

	f := t.flows[flowKey{pid: 10, proto: protoTCP, remote: sock.remote}]
	s.Require().NotNil(f)
	s.Equal(pollInterval, f.last.Sub(f.first))
	s.Equal("ESTABLISHED", f.socket.state)
}

func localOf(s *SocketsSuite, conn net.Conn) netip.AddrPort {
	addr, err := netip.ParseAddrPort(conn.LocalAddr().String())
	s.Require().NoError(err)
	return addr
}
