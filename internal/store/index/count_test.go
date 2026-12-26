package index

import (
	"fmt"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

func (s *IndexSuite) TestCountGroupsEventsPerLevel() {
	codexCounts := event.LevelCounts{Total: 3, High: 2, Low: 1}
	claudeCounts := event.LevelCounts{Total: 2, Critical: 1, Medium: 1}
	cases := []struct {
		name string
		q    Query
		by   GroupBy
		want []Group
	}{
		{"by agent, most events first", Query{}, GroupAgent, []Group{
			{Agent: agentCodex, Sessions: 1, Events: codexCounts}, {Agent: agentClaude, Sessions: 1, Events: claudeCounts},
		}},
		{"by model, with its provider", Query{}, GroupModel, []Group{
			{Provider: providerOpenAI, Model: modelCodex, Sessions: 1, Events: codexCounts},
			{Provider: providerClaude, Model: modelClaude, Sessions: 1, Events: claudeCounts},
		}},
		{"by session", Query{}, GroupSession, []Group{
			{Session: "s_codex", Sessions: 1, Events: codexCounts}, {Session: sessionClaude, Sessions: 1, Events: claudeCounts},
		}},
		{"query filters apply, and equal totals come in key order", Query{Kind: kindNet}, GroupAgent, []Group{
			{Agent: agentClaude, Sessions: 1, Events: event.LevelCounts{Total: 1, Critical: 1}},
			{Agent: agentCodex, Sessions: 1, Events: event.LevelCounts{Total: 1, Low: 1}},
		}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.insertFixture()
			got, err := s.ix.Count(s.T().Context(), c.q, c.by)
			s.Require().NoError(err)
			s.Equal(c.want, got)
		})
	}
}

func (s *IndexSuite) TestCountCountsDistinctSessionsAcrossLevels() {
	claude := &event.Session{ID: sessionClaude, Agent: event.Agent{Name: agentClaude}}
	other := &event.Session{ID: "s_other", Agent: event.Agent{Name: agentClaude}}
	entries := make([]Entry, 0, 4)
	for i, ev := range []struct {
		session *event.Session
		score   int
	}{{claude, 85}, {claude, 5}, {other, 85}, {nil, 5}} {
		e := newEvent(fmt.Sprintf("e%d", i))
		e.Session, e.Score, e.Level = ev.session, ev.score, event.LevelOf(ev.score)
		entries = append(entries, Entry{Event: e, Segment: testSegment})
	}
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: entries, Heads: map[string]Head{"": {Hash: "sha256:e3"}}}))

	got, err := s.ix.Count(s.T().Context(), Query{}, GroupAgent)
	s.Require().NoError(err)
	s.Equal([]Group{
		{Agent: agentClaude, Sessions: 2, Events: event.LevelCounts{Total: 3, Critical: 2, Info: 1}},
		{Sessions: 0, Events: event.LevelCounts{Total: 1, Info: 1}},
	}, got)
}

func (s *IndexSuite) TestStatsCountsAndSpansTheIndex() {
	empty, err := s.ix.Stats(s.T().Context())
	s.Require().NoError(err)
	s.Equal(Stats{}, empty)

	s.insertFixture()
	for _, rec := range sessionFixture() {
		s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Sessions: []SessionLine{{Record: &rec, Segment: testSegment}}}))
	}
	got, err := s.ix.Stats(s.T().Context())
	s.Require().NoError(err)
	s.Equal(Stats{Events: 5, Observed: 5, Sessions: 3, Oldest: ts, Newest: ts.Add(3 * time.Hour), Head: "sha256:e5"}, got)
}

func (s *IndexSuite) TestCountInsertedFindsNewEventsByRowOrByTime() {
	cases := []struct {
		name  string
		after int64
		since time.Time
		want  int
	}{
		{"zero cursor counts every event at the level", 0, time.Time{}, 3},
		{"row past the cursor counts whatever its time", 3, ts.Add(24 * time.Hour), 1},
		{"reused row before the cursor counts by its time", 100, ts.Add(time.Second), 2},
		{"nothing after the cursor", 5, ts.Add(24 * time.Hour), 0},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.insertFixture()
			got, err := s.ix.CountInserted(s.T().Context(), event.LevelHigh, c.after, c.since)
			s.Require().NoError(err)
			s.Equal(c.want, got)
		})
	}
}

func (s *IndexSuite) TestNewestIsTheLatestEventTime() {
	empty, err := s.ix.Newest(s.T().Context())
	s.Require().NoError(err)
	s.Zero(empty)

	s.insertFixture()
	got, err := s.ix.Newest(s.T().Context())
	s.Require().NoError(err)
	s.Equal(ts.Add(3*time.Hour), got)
}

func (s *IndexSuite) TestCountGroupsUnattributedEventsUnderAnEmptyKey() {
	ev := newEvent("01ORPHAN")
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: []Entry{{Event: ev, Segment: testSegment}}, Heads: map[string]Head{"": {Hash: ev.Hash}}}))

	got, err := s.ix.Count(s.T().Context(), Query{}, GroupSession)
	s.Require().NoError(err)
	s.Equal([]Group{{Events: event.LevelCounts{Total: 1, Info: 1}}}, got)
}

func (s *IndexSuite) TestCountAndStatsWeighEventsByTheirCount() {
	merged, single := newEvent("01MERGED"), newEvent("01SINGLE")
	merged.Count = 40
	entries := []Entry{{Event: merged, Segment: testSegment}, {Event: single, Segment: testSegment, Offset: 100}}
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: entries, Heads: map[string]Head{"": {Hash: single.Hash}}}))

	groups, err := s.ix.Count(s.T().Context(), Query{}, GroupSession)
	s.Require().NoError(err)
	st, err := s.ix.Stats(s.T().Context())
	s.Require().NoError(err)

	s.Equal([]Group{{Events: event.LevelCounts{Total: 41, Info: 41}}}, groups)
	s.Equal(2, st.Events)
	s.Equal(41, st.Observed)
}

func sessionFixture() []event.SessionRecord {
	return []event.SessionRecord{
		{
			RecordType: event.RecordTypeSession, ID: "s_old", Agent: event.Agent{Name: agentClaude},
			Started: ts.Add(-2 * time.Hour),
		},
		{
			RecordType: event.RecordTypeSession, ID: "s_ended",
			Agent:     event.Agent{Name: agentCodex, Version: "0.63", Vendor: "OpenAI"},
			Models:    []event.Model{{Provider: providerOpenAI, Name: modelCodex, Source: "session_file"}},
			Workspace: "/Users/dev/work/app", Started: ts.Add(-time.Hour), Ended: ts.Add(-30 * time.Minute),
			WorstScore: 65, Events: event.LevelCounts{Total: 4, High: 1, Info: 3},
			Net: event.NetTotals{Hosts: 2, BytesOut: 1024, BytesIn: 4096},
		},
		{
			RecordType: event.RecordTypeSession, ID: "s_running", Agent: event.Agent{Name: agentClaude},
			Started: ts,
		},
	}
}

func (s *IndexSuite) TestSessionsListsTheLatestStartedFirst() {
	cases := []struct {
		name string
		f    SessionFilter
		want []string
	}{
		{"no filter lists every session", SessionFilter{}, ids("s_running", "s_ended", "s_old")},
		{"since keeps sessions started at or after it", SessionFilter{Since: ts.Add(-time.Hour)}, ids("s_running", "s_ended")},
		{"agent", SessionFilter{Agent: agentClaude}, ids("s_running", "s_old")},
		{"limit", SessionFilter{Limit: 1}, ids("s_running")},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			for _, rec := range sessionFixture() {
				s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Sessions: []SessionLine{{Record: &rec, Segment: testSegment}}}))
			}
			got, err := s.ix.Sessions(s.T().Context(), c.f)
			s.Require().NoError(err)
			gotIDs := make([]string, len(got))
			for i, rec := range got {
				gotIDs[i] = rec.ID
			}
			s.Equal(c.want, gotIDs)
		})
	}
}

func (s *IndexSuite) TestSessionsReturnsWhatTheTableHolds() {
	want := sessionFixture()[1]
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Sessions: []SessionLine{{Record: &want, Segment: testSegment}}}))

	got, err := s.ix.Sessions(s.T().Context(), SessionFilter{})
	s.Require().NoError(err)
	s.Require().Len(got, 1)
	s.Equal(want, got[0])
}
