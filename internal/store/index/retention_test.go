package index

import (
	"fmt"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

const (
	firstSegment  = "events-00000001-2026112710.ndjson"
	secondSegment = "events-00000002-2026112711.ndjson"
	thirdSegment  = "events-00000003-2026112712.ndjson"
)

func (s *IndexSuite) TestRetentionKeepsTheLastSizeCapNoticeThroughLaterRetentions() {
	latest, cuts, err := s.ix.Retention(s.T().Context())
	s.Require().NoError(err)
	s.Nil(latest)
	s.Empty(cuts)

	capped := retention("sha256:capped", ts, true)
	aged := retention("sha256:aged", ts.Add(time.Hour), false)
	for _, rec := range []*event.RetentionRecord{capped, aged, aged} {
		s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Retentions: []RetentionLine{{Record: rec, Segment: secondSegment}}}))
	}

	latest, cuts, err = s.ix.Retention(s.T().Context())
	s.Require().NoError(err)
	s.Equal(aged, latest)
	s.Equal([]event.RetentionRecord{*capped}, cuts)
	s.Equal(2, s.count("retentions"), "recording a record again adds no row")
}

func (s *IndexSuite) TestARetentionRecordForgetsTheRowsOfTheSegmentsItRemoved() {
	cases := []struct {
		name           string
		through        string
		wantEvents     []string
		wantSessions   []string
		wantRetentions []string
	}{
		{
			name:           "rows of the first segment go, the summary kept in a later segment stays",
			through:        firstSegment,
			wantEvents:     ids("01EC"),
			wantSessions:   ids("s_summary_kept"),
			wantRetentions: ids("sha256:kept", "sha256:forget"),
		},
		{
			name:           "through before every segment keeps every row",
			through:        "events-00000000-2026112709.ndjson",
			wantEvents:     ids("01EA", "01EB", "01EC"),
			wantSessions:   ids("s_only_in_removed", "s_summary_kept"),
			wantRetentions: ids("sha256:removed", "sha256:kept", "sha256:forget"),
		},
		{
			name:           "through a segment that holds no event keeps the events of later segments",
			through:        "events-00000001-2026112799.ndjson",
			wantEvents:     ids("01EC"),
			wantSessions:   ids("s_summary_kept"),
			wantRetentions: ids("sha256:kept", "sha256:forget"),
		},
		{
			name: "through the second segment deletes every row but the record's own", through: secondSegment,
			wantEvents: []string{}, wantSessions: []string{}, wantRetentions: ids("sha256:forget"),
		},
		{
			name: "through a segment of another chain keeps every row", through: "info/" + secondSegment,
			wantEvents:     ids("01EA", "01EB", "01EC"),
			wantSessions:   ids("s_only_in_removed", "s_summary_kept"),
			wantRetentions: ids("sha256:removed", "sha256:kept", "sha256:forget"),
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.forgetFixture()

			s.writeRetentionThrough(c.through)

			s.Equal(c.wantEvents, s.queryIDs(Query{Ascending: true}))
			sessions, err := s.ix.Sessions(s.T().Context(), SessionFilter{})
			s.Require().NoError(err)
			kept := make([]string, 0, len(sessions))
			for _, rec := range sessions {
				kept = append(kept, rec.ID)
			}
			s.ElementsMatch(c.wantSessions, kept)
			s.ElementsMatch(c.wantRetentions, s.column("SELECT hash FROM retentions"))
		})
	}
}

func (s *IndexSuite) TestTheLatestRetentionIsTheNewestRecordOfAnyChainAndEachChainKeepsItsLatestCut() {
	newer := retention("sha256:newer", ts.Add(time.Hour), true)
	older := retention("sha256:older", ts, true)
	replacedCut := retention("sha256:replaced-cut", ts.Add(-time.Hour), true)
	sameTime := retention("sha256:same-time", ts.Add(time.Hour), false)
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Retentions: []RetentionLine{
		{Record: newer, Segment: "info/" + secondSegment},
		{Record: older, Segment: secondSegment},
		{Record: replacedCut, Segment: firstSegment},
		{Record: sameTime, Segment: thirdSegment},
	}}))

	latest, cuts, err := s.ix.Retention(s.T().Context())

	s.Require().NoError(err)
	s.Equal(sameTime, latest, "of two records with one time, the one written last")
	s.Equal([]event.RetentionRecord{*older, *newer}, cuts, "the newest cut of each chain, by time, not the one written last")
}

func (s *IndexSuite) TestSizeLeavesOutTheFreePagesThatDeletedRowsLeave() {
	entries := make([]Entry, 2000)
	for i := range entries {
		entries[i] = Entry{Event: newEvent(fmt.Sprintf("01E%05d", i)), Segment: firstSegment, Offset: int64(i)}
	}
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: entries, Heads: map[string]Head{"": {Hash: "sha256:head"}}}))
	full, err := s.ix.Size(s.T().Context())
	s.Require().NoError(err)

	forget := retention("sha256:forget", ts, false)
	forget.Through = firstSegment
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Retentions: []RetentionLine{{Record: forget, Segment: secondSegment}}}))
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
		s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: []Entry{{Event: ev, Segment: seg, Offset: int64(i)}}, Heads: map[string]Head{"": {Hash: ev.Hash}}}))
	}
	running := event.SessionRecord{ID: "s_only_in_removed", Agent: event.Agent{Name: agentClaude}, Started: ts}
	late := event.SessionRecord{ID: "s_summary_kept", Agent: event.Agent{Name: agentClaude}, Started: ts.Add(-2 * time.Hour), Ended: ts.Add(-time.Hour)}
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Sessions: []SessionLine{{Record: &running, Segment: firstSegment}}}))
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Sessions: []SessionLine{{Record: &late, Segment: secondSegment}}}))
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Retentions: []RetentionLine{{Record: retention("sha256:removed", ts, true), Segment: firstSegment}}}))
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Retentions: []RetentionLine{{Record: retention("sha256:kept", ts.Add(time.Hour), false), Segment: secondSegment}}}))
}

// writeRetentionThrough writes the retention record sha256:forget, which removed the segments of
// its chain through through, named as SegmentName names it, into that chain's third segment.
func (s *IndexSuite) writeRetentionThrough(through string) {
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Retentions: []RetentionLine{retentionThrough(through)}}))
}

func retentionThrough(through string) RetentionLine {
	chain := ChainOf(through)
	rec := retention("sha256:forget", ts.Add(2*time.Hour), false)
	rec.Through = strings.TrimPrefix(through, SegmentName(chain, ""))
	return RetentionLine{Record: rec, Segment: SegmentName(chain, thirdSegment)}
}

func retention(hash string, at time.Time, bySize bool) *event.RetentionRecord {
	return &event.RetentionRecord{RecordType: event.RecordTypeRetention, Time: at, Through: "events-00000000-2026112709.ndjson", Anchor: "sha256:a", BySize: bySize, Hash: hash}
}
