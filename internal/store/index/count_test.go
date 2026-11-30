package index

import (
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
			{Agent: agentCodex, Events: codexCounts}, {Agent: agentClaude, Events: claudeCounts},
		}},
		{"by model, with its provider", Query{}, GroupModel, []Group{
			{Provider: providerOpenAI, Model: modelCodex, Events: codexCounts},
			{Provider: providerClaude, Model: modelClaude, Events: claudeCounts},
		}},
		{"by session", Query{}, GroupSession, []Group{
			{Session: "s_codex", Events: codexCounts}, {Session: sessionClaude, Events: claudeCounts},
		}},
		{"query filters apply, and equal totals come in key order", Query{Kind: kindNet}, GroupAgent, []Group{
			{Agent: agentClaude, Events: event.LevelCounts{Total: 1, Critical: 1}},
			{Agent: agentCodex, Events: event.LevelCounts{Total: 1, Low: 1}},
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

func (s *IndexSuite) TestCountGroupsUnattributedEventsUnderAnEmptyKey() {
	ev := newEvent("01ORPHAN")
	s.Require().NoError(s.ix.InsertEvents(s.T().Context(), []Entry{{Event: ev, Segment: testSegment}}, ev.Hash))

	got, err := s.ix.Count(s.T().Context(), Query{}, GroupSession)
	s.Require().NoError(err)
	s.Equal([]Group{{Events: event.LevelCounts{Total: 1, Info: 1}}}, got)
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
				s.Require().NoError(s.ix.UpsertSession(s.T().Context(), &rec, testSegment))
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
	s.Require().NoError(s.ix.UpsertSession(s.T().Context(), &want, testSegment))

	got, err := s.ix.Sessions(s.T().Context(), SessionFilter{})
	s.Require().NoError(err)
	s.Require().Len(got, 1)
	s.Equal(want, got[0])
}
