//go:build linux && ebpf

package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"

	"golang.org/x/sys/unix"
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
	to := netip.MustParseAddrPort(listener.Addr().String())
	conn, err := new(net.Dialer).DialContext(ctx, network, listener.Addr().String())
	if err == nil {
		err = conn.Close()
	}
	want := event{kind: kindConnect, pid: os.Getpid(), family: unix.AF_INET, port: to.Port(), addr: to.Addr()}
	if to.Addr().Is6() {
		want.family = unix.AF_INET6
	}
	return want, errors.Join(err, listener.Close())
}

// asking sends to the DNS port of this machine and expects an event of the socket's family.
func asking(family uint16, ask func(ctx context.Context) error) func(context.Context, string) (event, error) {
	return func(ctx context.Context, _ string) (event, error) {
		return event{kind: kindDNS, pid: os.Getpid(), family: family, port: 53}, ask(ctx)
	}
}

func askConnected(network, server string) func(context.Context) error {
	return func(ctx context.Context) error { return sendUDP(ctx, network, server) }
}

func askUnconnected4(ctx context.Context) error { return askUnconnected(ctx, "udp4") }

// askMapped asks an IPv4 server through an IPv6 socket, which Go opens for "udp".
func askMapped(ctx context.Context) error { return askUnconnected(ctx, "udp") }

// askUnconnected names the server with each message, as some resolvers do.
func askUnconnected(ctx context.Context, network string) error {
	conn, err := new(net.ListenConfig).ListenPacket(ctx, network, ":0")
	if err != nil {
		return err
	}
	_, err = conn.WriteTo([]byte(content), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53})
	return errors.Join(err, conn.Close())
}
