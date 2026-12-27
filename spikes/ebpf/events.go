//go:build linux && ebpf

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"strings"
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
	addr []byte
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
		kind: kind(u32(0)),
		pid:  int(u32(4)),
		port: binary.NativeEndian.Uint16(raw[18:]),
		addr: bytes.Clone(raw[20:36]),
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

// joinNames turns a file's name and those of the folders above it into a path.
func joinNames(names string) string {
	parts := strings.Split(strings.TrimRight(names, "\x00"), "\x00")
	slices.Reverse(parts)
	return "/" + strings.Join(parts, "/")
}
