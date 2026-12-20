package index

import (
	"fmt"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

const (
	firstSegment  = "events-00000001-2026112710.ndjson"
	secondSegment = "events-00000002-2026112711.ndjson"
)

func (s *IndexSuite) TestRetentionKeepsTheLastSizeCapNoticeThroughLaterRetentions() {
	latest, bySize, err := s.ix.Retention(s.T().Context())
	s.Require().NoError(err)
	s.Nil(latest)
	s.Nil(bySize)

	capped := retention("sha256:capped", ts, true)
	aged := retention("sha256:aged", ts.Add(time.Hour), false)
	for _, rec := range []*event.RetentionRecord{capped, aged, aged} {
		s.Require().NoError(s.ix.SetRetention(s.T().Context(), rec, secondSegment))
	}

	latest, bySize, err = s.ix.Retention(s.T().Context())
	s.Require().NoError(err)
	s.Equal(aged, latest)
	s.Equal(capped, bySize)
	s.Equal(2, s.count("retentions"), "recording a record again adds no row")
}

func (s *IndexSuite) TestForgetDeletesTheRowsWhoseLinesAreInSegmentsUpToThrough() {
	cases := []struct {
		name          string
		through       string
		wantEvents    []string
		wantSessions  []string
		wantRetention *event.RetentionRecord
	}{
		{
			name:          "rows of the first segment go, the summary kept in a later segment stays",
			through:       firstSegment,
			wantEvents:    ids("01EC"),
			wantSessions:  ids("s_summary_kept"),
			wantRetention: retention("sha256:kept", ts.Add(time.Hour), false),
		},
		{
			name:          "through before every segment keeps every row",
			through:       "events-00000000-2026112709.ndjson",
			wantEvents:    ids("01EA", "01EB", "01EC"),
			wantSessions:  ids("s_only_in_removed", "s_summary_kept"),
			wantRetention: retention("sha256:kept", ts.Add(time.Hour), false),
		},
		{
			name:          "through a segment that holds no event keeps the events of later segments",
			through:       "events-00000001-2026112799.ndjson",
			wantEvents:    ids("01EC"),
			wantSessions:  ids("s_summary_kept"),
			wantRetention: retention("sha256:kept", ts.Add(time.Hour), false),
		},
		{name: "through the last segment deletes every row", through: secondSegment, wantEvents: []string{}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.forgetFixture()

			s.Require().NoError(s.ix.Forget(s.T().Context(), c.through))

			s.Equal(c.wantEvents, s.queryIDs(Query{Ascending: true}))
			sessions, err := s.ix.Sessions(s.T().Context(), SessionFilter{})
			s.Require().NoError(err)
			kept := make([]string, 0, len(sessions))
			for _, rec := range sessions {
				kept = append(kept, rec.ID)
			}
			s.ElementsMatch(c.wantSessions, kept)
			latest, _, err := s.ix.Retention(s.T().Context())
			s.Require().NoError(err)
			s.Equal(c.wantRetention, latest)
		})
	}
}

func (s *IndexSuite) TestSizeLeavesOutTheFreePagesThatDeletedRowsLeave() {
	entries := make([]Entry, 2000)
	for i := range entries {
		entries[i] = Entry{Event: newEvent(fmt.Sprintf("01E%05d", i)), Segment: firstSegment, Offset: int64(i)}
	}
	s.Require().NoError(s.ix.InsertEvents(s.T().Context(), "", entries, "sha256:head"))
	full, err := s.ix.Size(s.T().Context())
	s.Require().NoError(err)

	s.Require().NoError(s.ix.Forget(s.T().Context(), firstSegment))
	emptied, err := s.ix.Size(s.T().Context())
	s.Require().NoError(err)

	s.Positive(emptied)
	s.Less(emptied, full/2)
}

// forgetFixture writes two events and a running session's only summary into the first segment,
// and into the second one an event, a retention record, and the late summary of a session that
// ended before the first segment did.
func (s *IndexSuite) forgetFixture() {
	for i, seg := range []string{firstSegment, firstSegment, secondSegment} {
		ev := newEvent("01E" + string(rune('A'+i)))
		s.Require().NoError(s.ix.InsertEvents(s.T().Context(), "", []Entry{{Event: ev, Segment: seg, Offset: int64(i)}}, ev.Hash))
	}
	running := event.SessionRecord{ID: "s_only_in_removed", Agent: event.Agent{Name: agentClaude}, Started: ts}
	late := event.SessionRecord{ID: "s_summary_kept", Agent: event.Agent{Name: agentClaude}, Started: ts.Add(-2 * time.Hour), Ended: ts.Add(-time.Hour)}
	s.Require().NoError(s.ix.UpsertSession(s.T().Context(), &running, firstSegment))
	s.Require().NoError(s.ix.UpsertSession(s.T().Context(), &late, secondSegment))
	s.Require().NoError(s.ix.SetRetention(s.T().Context(), retention("sha256:removed", ts, true), firstSegment))
	s.Require().NoError(s.ix.SetRetention(s.T().Context(), retention("sha256:kept", ts.Add(time.Hour), false), secondSegment))
}

func retention(hash string, at time.Time, bySize bool) *event.RetentionRecord {
	return &event.RetentionRecord{RecordType: event.RecordTypeRetention, Time: at, Through: "events-00000000-2026112709.ndjson", Anchor: "sha256:a", BySize: bySize, Hash: hash}
}
