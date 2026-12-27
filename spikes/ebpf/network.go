//go:build linux && ebpf

package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
)

func connecting(network, address string) func(context.Context, string) (event, error) {
	return func(ctx context.Context, _ string) (event, error) { return connectTo(ctx, network, address) }
}

// connectTo listens on a free port of an address of this machine and connects to it.
func connectTo(ctx context.Context, network, address string) (event, error) {
	listener, err := new(net.ListenConfig).Listen(ctx, network, address)
	if err != nil {
		return event{}, err
	}
	port := netip.MustParseAddrPort(listener.Addr().String()).Port()
	conn, err := new(net.Dialer).DialContext(ctx, network, listener.Addr().String())
	if err == nil {
		err = conn.Close()
	}
	return event{kind: kindConnect, pid: os.Getpid(), port: port}, errors.Join(err, listener.Close())
}

// askDNSUnconnected names the server with each message, as some resolvers do.
func askDNSUnconnected(ctx context.Context, _ string) error {
	conn, err := new(net.ListenConfig).ListenPacket(ctx, "udp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	_, err = conn.WriteTo([]byte(content), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53})
	return errors.Join(err, conn.Close())
}
