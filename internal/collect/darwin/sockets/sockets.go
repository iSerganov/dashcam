//go:build darwin

// Package sockets lists the TCP and UDP sockets that processes hold open, by reading libproc.
// Endpoint Security has no network events, so dashcamd polls this for the processes of agent
// trees (decision D12). The reading is done by one cgo file; a build without cgo compiles and
// reports no sockets.
package sockets

import (
	"net/netip"
	"time"
)

// Proto is the transport protocol of a socket.
type Proto string

// The protocols Snapshot reports.
const (
	TCP Proto = "tcp"
	UDP Proto = "udp"
)

// StateNone is the State of a UDP socket, which has none.
const StateNone = "-"

// Socket is one open internet socket of a process.
type Socket struct {
	Proto Proto
	Local netip.AddrPort
	// Remote has port 0 when the socket is not connected, as a listener's is.
	Remote netip.AddrPort
	// State is the TCP state, such as "ESTABLISHED" or "LISTEN", or StateNone for UDP.
	State string
}

// Connected reports whether the socket has a remote end.
func (s Socket) Connected() bool {
	return s.Remote.Port() != 0
}

// Process is a process and the sockets it holds.
type Process struct {
	PID int
	// Start is when the process was created. It tells a reused PID from the process that held it
	// before, since it differs for each.
	Start   time.Time
	Sockets []Socket
}
