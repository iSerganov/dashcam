//go:build darwin

package main

import (
	"net/netip"
	"time"
)

const (
	protoTCP = "tcp"
	protoUDP = "udp"
)

// socket is one TCP or UDP socket of a process.
type socket struct {
	proto         string
	local, remote netip.AddrPort
	state         string
}

// flow is one socket followed across polls.
type flow struct {
	pid         int
	socket      socket
	first, last time.Time
}

// tracker remembers every socket seen across polls, by process and endpoints.
type tracker struct {
	flows map[flowKey]*flow
}

type flowKey struct {
	pid           int
	proto         string
	local, remote netip.AddrPort
}

func newTracker() *tracker {
	return &tracker{flows: map[flowKey]*flow{}}
}

// observe records that pid held s at now and reports whether s is new.
func (t *tracker) observe(now time.Time, pid int, s socket) bool {
	key := flowKey{pid: pid, proto: s.proto, local: s.local, remote: s.remote}
	if f, ok := t.flows[key]; ok {
		f.last, f.socket.state = now, s.state
		return false
	}
	t.flows[key] = &flow{pid: pid, socket: s, first: now, last: now}
	return true
}

// descendants returns roots and every process below them, given each process's parent.
func descendants(roots []int, parents map[int]int) []int {
	children := map[int][]int{}
	for pid, ppid := range parents {
		children[ppid] = append(children[ppid], pid)
	}
	seen := map[int]bool{}
	queue := append([]int(nil), roots...)
	var out []int
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		out = append(out, pid)
		queue = append(queue, children[pid]...)
	}
	return out
}
