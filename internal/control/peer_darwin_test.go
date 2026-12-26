//go:build darwin

package control

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type PeerSuite struct {
	suite.Suite
}

func TestPeerSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(PeerSuite))
}

func (s *PeerSuite) TestReadPeerGivesThisProcessItsUserAndLineage() {
	// A socket path must fit in 104 bytes, which the test's own temp folder can exceed.
	dir, err := os.MkdirTemp("", "control")
	s.Require().NoError(err)
	defer func() { _ = os.RemoveAll(dir) }()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "s"), Net: "unix"})
	s.Require().NoError(err)
	defer func() { _ = ln.Close() }()
	s.Require().NoError(ln.SetDeadline(time.Now().Add(10 * time.Second)))
	client, err := new(net.Dialer).DialContext(s.T().Context(), "unix", ln.Addr().String())
	s.Require().NoError(err)
	defer func() { _ = client.Close() }()
	server, err := ln.AcceptUnix()
	s.Require().NoError(err)
	defer func() { _ = server.Close() }()

	peer, err := ReadPeer(server)

	s.Require().NoError(err)
	s.Equal(uint32(os.Geteuid()), peer.UID) //nolint:gosec // a UID fits in 32 bits
	s.Require().GreaterOrEqual(len(peer.Lineage), 2)
	s.Equal(os.Getpid(), peer.Lineage[0].PID)
	s.Equal(os.Getppid(), peer.Lineage[1].PID)
	s.WithinDuration(time.Now(), peer.Lineage[0].Start, time.Minute)
	s.LessOrEqual(peer.Lineage[len(peer.Lineage)-1].PPID, 1, "the lineage reaches launchd")
}
