// Package nettop reads the per-flow byte counts that macOS's nettop prints as CSV.
//
// In nettop's output a flow's row comes before the row of the process that owns it, and the
// process row carries the PID. The parser holds flow rows until that row arrives. Each sample
// starts with a header row, which ends the sample before it.
package nettop

import (
	"net/netip"
	"strconv"
	"strings"
)

const (
	headerField = "time"
	flowArrow   = "<->"
	// Columns of nettop's CSV: time, name or endpoints, interface, state, bytes in, bytes out.
	minFields = 6
	bytesIn   = 4
	bytesOut  = 5
	// maxPending is the most flow rows held while waiting for a process row.
	maxPending = 50_000
)

// Flow is one flow's byte counts as of one sample. The counts are totals since the flow began,
// and a flow that ended between two samples is never reported.
type Flow struct {
	PID           int
	Proto         string
	Local, Remote netip.AddrPort
	In, Out       int64
}

// Parser turns nettop's lines into the flows of each sample. The zero value is ready to use.
type Parser struct {
	pending, sample []Flow
}

// Line reads one line of output. When the line starts a new sample, it returns the flows of the
// sample that just ended, and nil otherwise.
func (p *Parser) Line(line string) []Flow {
	fields := strings.Split(strings.TrimRight(line, "\r\n"), ",")
	if fields[0] == headerField {
		return p.Flush()
	}
	if len(fields) < minFields {
		return nil
	}
	if strings.Contains(fields[1], flowArrow) {
		if f, ok := flowRow(fields); ok && len(p.pending) < maxPending {
			p.pending = append(p.pending, f)
		}
		return nil
	}
	if pid, ok := processPID(fields[1]); ok {
		for i := range p.pending {
			p.pending[i].PID = pid
		}
		p.sample = append(p.sample, p.pending...)
	}
	p.pending = p.pending[:0]
	return nil
}

// Flush returns the flows read since the last sample ended, and starts a new sample. Flow rows
// that never got a process row are dropped.
func (p *Parser) Flush() []Flow {
	out := p.sample
	p.sample, p.pending = nil, p.pending[:0]
	return out
}

// flowRow reads a row such as "tcp4 192.0.2.1:50000<->198.51.100.7:443,en0,Established,10,20,...".
// IPv6 endpoints put a dot before the port, as in "2001:db8::1.50000". ok is false for listening
// sockets, whose remote end is "*:*", and for anything else that does not parse.
func flowRow(fields []string) (Flow, bool) {
	proto, endpoints, found := strings.Cut(fields[1], " ")
	if !found {
		return Flow{}, false
	}
	local, remote, _ := strings.Cut(endpoints, flowArrow)
	sep := byte(':')
	if strings.HasSuffix(proto, "6") {
		sep = '.'
	}
	f := Flow{Proto: strings.TrimRight(proto, "46")}
	var ok1, ok2 bool
	f.Local, ok1 = addrPort(local, sep)
	f.Remote, ok2 = addrPort(remote, sep)
	in, err1 := strconv.ParseInt(fields[bytesIn], 10, 64)
	out, err2 := strconv.ParseInt(fields[bytesOut], 10, 64)
	f.In, f.Out = in, out
	return f, ok1 && ok2 && err1 == nil && err2 == nil && f.In >= 0 && f.Out >= 0
}

func addrPort(s string, sep byte) (netip.AddrPort, bool) {
	i := strings.LastIndexByte(s, sep)
	if i < 0 {
		return netip.AddrPort{}, false
	}
	addr, err := netip.ParseAddr(s[:i])
	port, perr := strconv.ParseUint(s[i+1:], 10, 16)
	if err != nil || perr != nil {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(addr, uint16(port)), true
}

// processPID reads the PID from a process row's name, as in "node.4242". The name itself can hold
// dots and spaces, so the PID is what follows the last dot.
func processPID(name string) (int, bool) {
	_, last, found := strings.CutLast(name, ".")
	if !found {
		return 0, false
	}
	pid, err := strconv.Atoi(last)
	return pid, err == nil && pid > 0
}
