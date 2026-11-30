package index

import (
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

func (s *IndexSuite) TestRetentionKeepsTheLastSizeCapNoticeThroughLaterRetentions() {
	latest, bySize, err := s.ix.Retention(s.T().Context())
	s.Require().NoError(err)
	s.Nil(latest)
	s.Nil(bySize)

	capped := &event.RetentionRecord{RecordType: event.RecordTypeRetention, Time: ts, Through: "a", Anchor: "sha256:a", BySize: true}
	aged := &event.RetentionRecord{RecordType: event.RecordTypeRetention, Time: ts.Add(time.Hour), Through: "b", Anchor: "sha256:b"}
	for _, rec := range []*event.RetentionRecord{capped, aged} {
		s.Require().NoError(s.ix.SetRetention(s.T().Context(), rec))
	}

	latest, bySize, err = s.ix.Retention(s.T().Context())
	s.Require().NoError(err)
	s.Equal(aged, latest)
	s.Equal(capped, bySize)
}

func (s *IndexSuite) TestForgetDeletesTheRowsOfRemovedSegmentsAndSessionsThatEndedBefore() {
	const old = "events-00000001-2026112710.ndjson"
	for i, seg := range []string{old, old, "events-00000002-2026112711.ndjson"} {
		ev := newEvent("01E" + string(rune('A'+i)))
		s.Require().NoError(s.ix.InsertEvents(s.T().Context(), []Entry{{Event: ev, Segment: seg, Offset: int64(i)}}, ev.Hash))
	}
	for _, rec := range []event.SessionRecord{
		{ID: "s_ended_before", Agent: event.Agent{Name: agentClaude}, Started: ts.Add(-2 * time.Hour), Ended: ts.Add(-time.Hour)},
		{ID: "s_ended_after", Agent: event.Agent{Name: agentClaude}, Started: ts.Add(-2 * time.Hour), Ended: ts.Add(time.Hour)},
		{ID: "s_running", Agent: event.Agent{Name: agentClaude}, Started: ts.Add(-2 * time.Hour)},
	} {
		s.Require().NoError(s.ix.UpsertSession(s.T().Context(), &rec))
	}

	s.Require().NoError(s.ix.Forget(s.T().Context(), []string{old}, ts))

	s.Equal(ids("01EC"), s.queryIDs(Query{}))
	sessions, err := s.ix.Sessions(s.T().Context(), SessionFilter{})
	s.Require().NoError(err)
	kept := make([]string, 0, len(sessions))
	for _, rec := range sessions {
		kept = append(kept, rec.ID)
	}
	s.ElementsMatch(ids("s_ended_after", "s_running"), kept)
}
