package index

import (
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

func (s *IndexSuite) TestPausesFindsThePausesThatOverlapTheWindow() {
	at := func(hour, minute int) time.Time { return time.Date(2026, 11, 27, hour, minute, 0, 0, time.UTC) }
	cases := []struct {
		name     string
		from, to time.Time
		want     []string
	}{
		{name: "window before every pause finds none", from: at(8, 0), to: at(9, 0), want: []string{}},
		{name: "pause that starts inside the window", from: at(9, 0), to: at(10, 30), want: ids("sha256:ended")},
		{name: "pause that ends inside the window", from: at(10, 30), to: at(11, 30), want: ids("sha256:ended")},
		{name: "window inside a pause", from: at(10, 15), to: at(10, 45), want: ids("sha256:ended")},
		{name: "window that starts as a pause ends", from: at(11, 0), to: at(11, 30), want: ids("sha256:ended")},
		{name: "window between two pauses finds none", from: at(11, 15), to: at(11, 45), want: []string{}},
		{name: "open pause overlaps every later window", from: at(20, 0), to: at(21, 0), want: ids("sha256:open")},
		{name: "window over both pauses finds both, oldest first", from: at(9, 0), to: at(13, 0), want: ids("sha256:ended", "sha256:open")},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writePauses(
				pauseRecord("sha256:ended", at(10, 0), event.PauseStart, event.ByApp),
				pauseRecord("sha256:resume", at(11, 0), event.PauseEnd, event.ByCLI),
				pauseRecord("sha256:open", at(12, 0), event.PauseStart, event.ByCLI),
			)

			pauses, err := s.ix.Pauses(s.T().Context(), c.from, c.to)

			s.Require().NoError(err)
			got := make([]string, 0, len(pauses))
			for _, p := range pauses {
				got = append(got, p.Start.Hash)
			}
			s.Equal(c.want, got)
		})
	}
}

func (s *IndexSuite) TestAResumeEndsTheLatestPauseBeforeIt() {
	const pauseHash, laterHash = "sha256:pause", "sha256:later"
	pause := pauseRecord(pauseHash, ts, event.PauseStart, event.ByApp)
	resume := pauseRecord("sha256:resume", ts.Add(time.Hour), event.PauseEnd, event.ByTimer)
	later := pauseRecord(laterHash, ts.Add(2*time.Hour), event.PauseStart, event.ByCLI)
	cases := []struct {
		name     string
		records  []*event.PauseRecord
		wantOpen string
		wantEnd  map[string]event.PausedBy
	}{
		{name: "no pause leaves none open", wantEnd: map[string]event.PausedBy{}},
		{
			name: "pause with no resume stays open", records: []*event.PauseRecord{pause},
			wantOpen: pauseHash, wantEnd: map[string]event.PausedBy{pauseHash: ""},
		},
		{
			name: "resume ends the pause and says what ended it", records: []*event.PauseRecord{pause, resume},
			wantEnd: map[string]event.PausedBy{pauseHash: event.ByTimer},
		},
		{
			name: "resume read a second time leaves a later pause open", records: []*event.PauseRecord{pause, resume, later, resume},
			wantOpen: laterHash, wantEnd: map[string]event.PausedBy{pauseHash: event.ByTimer, laterHash: ""},
		},
		{
			name: "resume with no pause before it changes nothing", records: []*event.PauseRecord{resume, later},
			wantOpen: laterHash, wantEnd: map[string]event.PausedBy{laterHash: ""},
		},
		{
			name: "pause read a second time adds no row", records: []*event.PauseRecord{pause, pause},
			wantOpen: pauseHash, wantEnd: map[string]event.PausedBy{pauseHash: ""},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writePauses(c.records...)

			open, ok, err := s.ix.OpenPause(s.T().Context())
			s.Require().NoError(err)
			gotOpen := ""
			if ok {
				gotOpen = open.Start.Hash
			}
			s.Equal(c.wantOpen, gotOpen)

			pauses, err := s.ix.Pauses(s.T().Context(), ts.Add(-time.Hour), ts.Add(3*time.Hour))
			s.Require().NoError(err)
			ended := map[string]event.PausedBy{}
			for _, p := range pauses {
				ended[p.Start.Hash] = p.EndedBy
				s.Equal(p.EndedBy == "", p.End.IsZero(), "a pause has an end time when it has what ended it")
			}
			s.Equal(c.wantEnd, ended)
		})
	}
}

func (s *IndexSuite) TestARetentionRecordForgetsThePausesOfTheSegmentsItRemoved() {
	removed := pauseRecord("sha256:removed", ts, event.PauseStart, event.ByApp)
	kept := pauseRecord("sha256:kept", ts.Add(time.Hour), event.PauseStart, event.ByApp)
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Pauses: []PauseLine{
		{Record: removed, Segment: firstSegment}, {Record: kept, Segment: secondSegment},
	}}))

	s.writeRetentionThrough(firstSegment)

	s.Equal([]string{"sha256:kept"}, s.column("SELECT hash FROM pauses"))
}

// writePauses writes each record in a batch of its own, all into the first segment.
func (s *IndexSuite) writePauses(records ...*event.PauseRecord) {
	for _, rec := range records {
		s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Pauses: []PauseLine{{Record: rec, Segment: firstSegment}}}))
	}
}

func pauseRecord(hash string, at time.Time, action event.PauseAction, by event.PausedBy) *event.PauseRecord {
	return &event.PauseRecord{RecordType: event.RecordTypePause, Time: at, Action: action, By: by, Hash: hash}
}
