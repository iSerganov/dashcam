//go:build darwin

package control

import (
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/unix"

	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
)

// errPeerGone is returned when the peer exited before its lineage was read.
var errPeerGone = errors.New("control: the peer process is gone")

// ReadPeer returns the process on the other end of conn: the user the kernel recorded when it
// connected, and its lineage now.
func ReadPeer(conn *net.UnixConn) (Peer, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return Peer{}, fmt.Errorf("control: %w", err)
	}
	var (
		uid    uint32
		pid    int
		errCtl error
	)
	if err := raw.Control(func(fd uintptr) { uid, pid, errCtl = readCred(int(fd)) }); err != nil {
		return Peer{}, fmt.Errorf("control: %w", err)
	}
	if errCtl != nil {
		return Peer{}, errCtl
	}
	lineage := proctree.Ancestry(pid)
	if len(lineage) == 0 {
		return Peer{}, errPeerGone
	}
	return Peer{UID: uid, Lineage: lineage}, nil
}

func readCred(fd int) (uid uint32, pid int, err error) {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, 0, fmt.Errorf("control: read the peer's user: %w", err)
	}
	pid, err = unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	if err != nil {
		return 0, 0, fmt.Errorf("control: read the peer's PID: %w", err)
	}
	return cred.Uid, pid, nil
}
