package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type SessionsSuite struct {
	cliSuite
}

func TestSessionsSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(SessionsSuite))
}

func (s *SessionsSuite) TestSessionsMatchTheirGoldens() {
	cases := []struct {
		golden string
		color  bool
		args   string
	}{
		{golden: "sessions/default-last-24h"},
		{golden: "sessions/since-7d-spans-days", args: "--since 7d"},
		{golden: "sessions/since-400d-spans-years", args: "--since 400d"},
		{golden: "sessions/output-json", args: "--output json"},
		{golden: "sessions/output-ndjson", args: "--output ndjson"},
		{golden: "sessions/color", color: true},
	}
	for _, c := range cases {
		s.Run(c.golden, func() {
			s.writeSessions()
			out, errOut, err := s.run(c.color, strings.Fields("sessions "+c.args)...)
			s.Require().NoError(err)
			s.Empty(errOut)
			s.golden(c.golden, out)
		})
	}
}

// latestSession is the session in testdata/sessions.ndjson that started last.
const latestSession = "s_01JDX7F2A0"

func (s *SessionsSuite) TestSessionsSelect() {
	cases := []struct {
		name string
		args string
		want []string
	}{
		{
			name: "a date is read in the local zone, so a start at 07:58 UTC on the 26th is left out",
			args: "--since 2026-11-26",
			want: []string{latestSession, "s_01JDX6C3K8", "s_01JDX5B7Q1"},
		},
		{name: "an RFC 3339 time", args: "--since 2026-11-27T09:00:00Z", want: []string{latestSession, "s_01JDX6C3K8"}},
		{name: "one agent", args: "--since 7d --agent claude-code", want: []string{latestSession, "s_01JDX4A1B2"}},
		{name: "the latest only", args: "--limit 1", want: []string{latestSession}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeSessions()
			out, _, err := s.run(false, strings.Fields("sessions --output ndjson "+c.args)...)
			s.Require().NoError(err)
			var got []string
			for line := range strings.Lines(out) {
				var v sessionView
				s.Require().NoError(json.Unmarshal([]byte(line), &v))
				got = append(got, v.ID)
			}
			s.Equal(c.want, got)
		})
	}
}

func (s *SessionsSuite) TestSessionsRefuse() {
	cases := []struct {
		name    string
		noStore bool
		args    string
		wantErr error
	}{
		{name: "a store that does not exist yet", noStore: true, wantErr: errNoStore},
		{name: "a --since that is no time", args: "--since yesterday", wantErr: errBadTime},
		{name: "a negative --since", args: "--since -2h", wantErr: errBadTime},
		{name: "an unknown --output", args: "--output yaml", wantErr: errBadOutput},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			if !c.noStore {
				s.writeSessions()
			}
			_, _, err := s.run(false, strings.Fields("sessions "+c.args)...)
			s.Require().ErrorIs(err, c.wantErr)
		})
	}
}

func (s *SessionsSuite) TestNoSessionsInTheWindowIsSaidOnStderr() {
	s.writeSessions()
	out, errOut, err := s.run(false, "sessions", "--since", "1m")
	s.Require().NoError(err)
	s.Empty(out)
	s.Equal("no sessions started in this window\n", errOut)
}

func (s *SessionsSuite) TestColorIsOnOnlyInATerminalWithoutNoColorOrADumbTerm() {
	cases := []struct {
		name     string
		terminal bool
		vars     map[string]string
		want     bool
	}{
		{name: "terminal", terminal: true, want: true},
		{name: "pipe", terminal: false},
		{name: "terminal with NO_COLOR set", terminal: true, vars: map[string]string{"NO_COLOR": "1"}},
		{name: "terminal with NO_COLOR empty", terminal: true, vars: map[string]string{"NO_COLOR": ""}, want: true},
		{name: "dumb terminal", terminal: true, vars: map[string]string{"TERM": "dumb"}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, colorOn(c.terminal, func(k string) string { return c.vars[k] }))
		})
	}
}
