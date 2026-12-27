package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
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
		paused bool
		args   string
	}{
		{golden: "sessions/default-last-24h"},
		{golden: "sessions/since-7d-spans-days", args: "--since 7d"},
		{golden: "sessions/since-400d-spans-years", args: "--since 400d"},
		{golden: "sessions/output-json", args: argJSON},
		{golden: "sessions/output-ndjson", args: "--output ndjson"},
		{golden: "sessions/color", color: true},
		{golden: "sessions/not-recorded", paused: true},
		{golden: "sessions/not-recorded-color", paused: true, color: true},
		{golden: "sessions/not-recorded-json", paused: true, args: argJSON},
	}
	for _, c := range cases {
		s.Run(c.golden, func() {
			s.writeStore()
			if c.paused {
				s.appendPauses()
			}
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
			s.writeStore()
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
		{name: caseNoStore, noStore: true, wantErr: errNoStore},
		{name: "a --since that is no time", args: "--since yesterday", wantErr: errBadTime},
		{name: "a negative --since", args: "--since -2h", wantErr: errBadTime},
		{name: "an unknown --output", args: "--output yaml", wantErr: errBadOutput},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			if !c.noStore {
				s.writeStore()
			}
			_, _, err := s.run(false, strings.Fields("sessions "+c.args)...)
			s.Require().ErrorIs(err, c.wantErr)
		})
	}
}

func (s *SessionsSuite) TestNoSessionsInTheWindowIsSaidOnStderr() {
	s.writeStore()
	out, errOut, err := s.run(false, "sessions", "--since", "1m")
	s.Require().NoError(err)
	s.Empty(out)
	s.Equal("no sessions started in this window\n", errOut)
}

func (s *SessionsSuite) TestModelNameShowsTheFirstNamedModelAndHowManyMore() {
	opus := event.Model{Provider: anthropic, Name: claudeOpus}
	haiku := event.Model{Provider: anthropic, Name: "claude-haiku-5-5"}
	apiHost := event.Model{Provider: openai}
	cases := []struct {
		name   string
		models []event.Model
		want   string
	}{
		{"no model", nil, "-"},
		{"one named model", []event.Model{opus}, claudeOpus},
		{"a provider only", []event.Model{apiHost}, "[openai]"},
		{"a named model listed after a provider", []event.Model{apiHost, opus}, claudeOpus + " +1"},
		{"a subagent's model listed after the main one", []event.Model{opus, haiku}, claudeOpus + " +1"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, modelName(c.models))
		})
	}
}

// appendPauses stores three pauses: one from before s_01JDX5B7Q1 ended until after s_01JDX6C3K8
// started, one inside both s_01JDX6C3K8 and latestSession, and one that still lasts.
func (s *SessionsSuite) appendPauses() {
	at := func(hour, minute int) time.Time { return time.Date(2026, 11, 27, hour, minute, 0, 0, time.UTC) }
	for _, p := range []struct{ from, to time.Time }{
		{from: at(9, 20), to: at(9, 45)},
		{from: at(10, 14), to: at(10, 29)},
		{from: at(11, 50)},
	} {
		start := &event.PauseRecord{RecordType: event.RecordTypePause, Time: p.from, Action: event.PauseStart, By: event.ByCLI}
		s.appendAt(testNow, start)
		if !p.to.IsZero() {
			s.appendAt(testNow, &event.PauseRecord{
				RecordType: event.RecordTypePause, Time: p.to, Action: event.PauseEnd, By: event.ByCLI,
				Paused: start.Hash, Since: start.Time,
			})
		}
	}
}
