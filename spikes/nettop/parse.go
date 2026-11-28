//go:build darwin

package main

import (
	"bufio"
	"io"
	"net/netip"
	"strconv"
	"strings"
)

// flowRow reads one row of nettop's CSV output, such as
// "13:31:50.288,tcp4 127.0.0.1:65363<->127.0.0.1:65362,lo0,Established,0,123456,...",
// and returns the flow's local port and the bytes it has sent. ok is false for headers,
// per-process summary rows, listening sockets and anything else that is not a flow.
func flowRow(line string) (port uint16, bytesOut int64, ok bool) {
	fields := strings.Split(line, ",")
	if len(fields) < 6 || !strings.HasPrefix(fields[1], "tcp") {
		return 0, 0, false
	}
	_, endpoints, _ := strings.Cut(fields[1], " ")
	local, _, found := strings.Cut(endpoints, "<->")
	if !found {
		return 0, 0, false
	}
	addr, err := netip.ParseAddrPort(local)
	if err != nil {
		return 0, 0, false
	}
	sent, err := strconv.ParseInt(fields[5], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return addr.Port(), sent, true
}

// bytesByPort returns, for every flow in nettop's output, the most bytes any sample reported
// it had sent, keyed by local port.
func bytesByPort(r io.Reader) map[uint16]int64 {
	seen := map[uint16]int64{}
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		if port, sent, ok := flowRow(scanner.Text()); ok {
			seen[port] = max(seen[port], sent)
		}
	}
	return seen
}
