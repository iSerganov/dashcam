//go:build linux && ebpf

package main

import (
	"errors"
	"fmt"
	"io"

	"github.com/cilium/ebpf"
	"golang.org/x/sys/unix"
)

// socket is a packet socket that is closed with the probe that filters it.
type socket int

func (s socket) Close() error {
	if err := unix.Close(int(s)); err != nil {
		return fmt.Errorf("close the packet socket: %w", err)
	}
	return nil
}

// loadPackets opens a packet socket on every interface, loopback included, and has the DNS filter
// count what arrives there.
func (l *loader) loadPackets(spec *ebpf.CollectionSpec) (*probe, error) {
	p, err := l.loadSpec(spec, probesProgDnsPackets)
	if err != nil {
		return nil, err
	}
	// The kernel wants the protocol in network byte order.
	const everyProtocol = unix.ETH_P_ALL << 8
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, everyProtocol)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open a packet socket: %w", err), p.close())
	}
	p.links = append(p.links, io.Closer(socket(fd)))
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ATTACH_BPF, p.Programs[probesProgDnsPackets].FD()); err != nil {
		return nil, errors.Join(fmt.Errorf("filter the packet socket: %w", err), p.close())
	}
	return p, nil
}
