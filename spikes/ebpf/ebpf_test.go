//go:build linux && ebpf

package main

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/cilium/ebpf"
	"github.com/stretchr/testify/suite"
)

type EBPFSuite struct {
	suite.Suite
}

func TestEBPFSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(EBPFSuite))
}

// rawEvent lays an event out as the probes do. An event with a built path has all of data's room.
func rawEvent(k kind, data, built string) []byte {
	size := eventHeader + len(data)
	if built != "" {
		size = eventHeader + eventData + len(built)
	}
	raw := make([]byte, size)
	binary.NativeEndian.PutUint32(raw[0:], uint32(k))
	binary.NativeEndian.PutUint32(raw[4:], 42)
	binary.NativeEndian.PutUint32(raw[8:], uint32(len(data)))   //nolint:gosec // A test path is short.
	binary.NativeEndian.PutUint32(raw[12:], uint32(len(built))) //nolint:gosec // As above.
	binary.NativeEndian.PutUint16(raw[18:], 443)
	copy(raw[eventHeader:], data)
	if built != "" {
		copy(raw[eventHeader+eventData:], built)
	}
	return raw
}

func (s *EBPFSuite) TestParseEvent() {
	const file = "/tmp/a"
	const path = file + "\x00"
	const names = "a\x00tmp\x00"
	for _, tc := range []struct {
		name  string
		raw   []byte
		data  string
		built string
		err   error
	}{
		{name: "exec keeps the zero after each argument", raw: rawEvent(kindExec, "go\x00build\x00", ""), data: "go\x00build\x00"},
		{name: "open drops the final zero", raw: rawEvent(kindOpen, path, ""), data: file},
		{name: "built path is turned around", raw: rawEvent(kindOpen, path, names), data: file, built: file},
		{name: "event without its header", raw: make([]byte, eventHeader-1), err: errShortEvent},
		{name: "event cut in its data", raw: rawEvent(kindOpen, path, "")[:eventHeader+2], err: errShortEvent},
		{name: "event cut in its built path", raw: rawEvent(kindOpen, path, names)[:eventHeader+eventData+2], err: errShortEvent},
	} {
		s.Run(tc.name, func() {
			e, err := parseEvent(tc.raw)
			s.Require().ErrorIs(err, tc.err)
			if tc.err != nil {
				return
			}
			s.Equal(42, e.pid)
			s.Equal(uint16(443), e.port)
			s.Equal(tc.data, e.data)
			s.Equal(tc.built, e.built)
		})
	}
}

func (s *EBPFSuite) TestVerdict() {
	works := result{hook: hook{entry, "works"}, calls: 1}
	silent := result{hook: hook{entry, "silent"}}
	absent := result{hook: hook{entry, "absent"}, attachErr: ebpf.ErrNotSupported}
	untested := result{hook: hook{entry, "untested"}, calls: 1, runErr: errors.New("trigger failed")}
	for _, tc := range []struct {
		name    string
		results []result
		want    string
		seen    bool
	}{
		{"first hook works", []result{works, silent}, "first choice", true},
		{"replacement works when the first is absent", []result{absent, works}, "replacement: works", true},
		{"replacement works when the first does not fire", []result{silent, works}, "replacement: works", true},
		{"failed trigger proves nothing", []result{untested}, "UNSEEN", false},
		{"no hook works", []result{absent, silent}, "UNSEEN", false},
	} {
		s.Run(tc.name, func() {
			got, seen := verdict(tc.results)
			s.Equal(tc.want, got)
			s.Equal(tc.seen, seen)
		})
	}
}

func (s *EBPFSuite) TestJudge() {
	open := func(pid int, data, built string) event {
		return event{kind: kindOpen, pid: pid, data: data, built: built}
	}
	for _, tc := range []struct {
		name string
		want event
		got  event
		out  outcome
	}{
		{"both paths right", open(1, "/a/b", ""), open(1, "/a/b", "/a/b"), outcome{true, true, true}},
		{"built path wrong", open(1, "/a/b", ""), open(1, "/a/b", "/b"), outcome{seen: true, right: true}},
		{"path wrong", open(1, "/a/b", ""), open(1, "/b", "/b"), outcome{seen: true}},
		{"another process", open(1, "/a/b", ""), open(2, "/a/b", "/a/b"), outcome{}},
		{"another kind", open(1, "/a/b", ""), event{kind: kindExec, pid: 1, data: "/a/b"}, outcome{}},
		{"built path of a deleted file has no mark", open(1, "/a/b (deleted)", ""), open(1, "/a/b (deleted)", "/a/b"), outcome{true, true, true}},
	} {
		s.Run(tc.name, func() {
			s.Equal(tc.out, judge(tc.want, []event{tc.got}))
		})
	}
}

func (s *EBPFSuite) TestParseStat() {
	for _, tc := range []struct {
		name, stat  string
		pid, parent int
		ok          bool
	}{
		{"plain name", "12 (bash) S 3 12 12 0", 12, 3, true},
		{"name with spaces and parentheses", "12 (a) b (c) S 3 12 12 0", 12, 3, true},
		{"cut short", "12 (bash", 0, 0, false},
	} {
		s.Run(tc.name, func() {
			pid, parent, ok := parseStat(tc.stat)
			s.Equal([]any{tc.pid, tc.parent, tc.ok}, []any{pid, parent, ok})
		})
	}
}

func (s *EBPFSuite) TestShareIsOfOneCoreAndOfTheMachine() {
	rep := report{elapsed: 10 * time.Second}
	s.Equal("8.00% of one core, 2.00% of 4 cores", rep.share(800*time.Millisecond))
}
