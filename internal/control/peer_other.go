//go:build !darwin

package control

import (
	"errors"
	"fmt"
	"net"
)

// ReadPeer returns an error: only macOS tells dashcamd who is on the other end of a socket.
func ReadPeer(*net.UnixConn) (Peer, error) {
	return Peer{}, fmt.Errorf("control: read the peer: %w", errors.ErrUnsupported)
}
