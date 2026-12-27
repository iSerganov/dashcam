//go:build linux && ebpf

package main

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// kind is what an event reports, as enum kind in probes.c has it.
type kind uint32

const (
	kindExec kind = iota + 1
	kindOpen
	kindConnect
	kindDNS
)

func (k kind) String() string {
	return map[kind]string{kindExec: "exec", kindOpen: "file open", kindConnect: "TCP connect", kindDNS: "DNS question"}[k]
}

const (
	eventHeader = 40
	eventData   = 4096
)

var errShortEvent = errors.New("the kernel sent a short event")

type event struct {
	kind kind
	pid  int
	port uint16
	// family is a socket's address family, 0 for the other events.
	family uint16
	// addr is where a TCP connection goes.
	addr netip.Addr
	// data is a file's path, or a program's arguments with a zero after each.
	data string
	// built is a file's path put together from its directory entries.
	built string
}

// parseEvent reads an event as struct event in probes.c lays it out.
func parseEvent(raw []byte) (event, error) {
	if len(raw) < eventHeader {
		return event{}, errShortEvent
	}
	u32 := func(at int) uint32 { return binary.NativeEndian.Uint32(raw[at:]) }
	e := event{
		kind:   kind(u32(0)),
		pid:    int(u32(4)),
		family: binary.NativeEndian.Uint16(raw[16:]),
		port:   binary.NativeEndian.Uint16(raw[18:]),
	}
	if e.kind == kindConnect {
		e.addr = parseAddr(e.family, [16]byte(raw[20:36]))
	}
	dataLen, builtLen := int(u32(8)), int(u32(12))
	if len(raw) < eventHeader+dataLen {
		return event{}, errShortEvent
	}
	e.data = string(raw[eventHeader : eventHeader+dataLen])
	if e.kind == kindOpen {
		e.data = strings.TrimRight(e.data, "\x00")
	}
	if builtLen > 0 {
		if len(raw) < eventHeader+eventData+builtLen {
			return event{}, errShortEvent
		}
		e.built = joinNames(string(raw[eventHeader+eventData:][:builtLen]))
	}
	return e, nil
}

func parseAddr(family uint16, raw [16]byte) netip.Addr {
	switch family {
	case unix.AF_INET:
		return netip.AddrFrom4([4]byte(raw[:4]))
	case unix.AF_INET6:
		return netip.AddrFrom16(raw)
	}
	return netip.Addr{}
}

// joinNames turns a file's name and those of the folders above it into a path.
func joinNames(names string) string {
	parts := strings.Split(strings.TrimRight(names, "\x00"), "\x00")
	slices.Reverse(parts)
	return "/" + strings.Join(parts, "/")
}
