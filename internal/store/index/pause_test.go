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
			ended := pauseRecord("sha256:ended", at(10, 0), event.ByApp)
			s.writePauses(
				ended,
				resumeRecord(ended, at(11, 0), event.ByCLI),
				pauseRecord("sha256:open", at(12, 0), event.ByCLI),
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

func (s *IndexSuite) TestAResumeEndsThePauseItNames() {
	const pauseHash, laterHash = "sha256:pause", "sha256:later"
	pause := pauseRecord(pauseHash, ts, event.ByApp)
	resume := resumeRecord(pause, ts.Add(time.Hour), event.ByTimer)
	later := pauseRecord(laterHash, ts.Add(2*time.Hour), event.ByCLI)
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
			name:    "resume dated before its pause, after the clock went back, still ends it",
			records: []*event.PauseRecord{pause, resumeRecord(pause, ts.Add(-time.Second), event.ByCLI)},
			wantEnd: map[string]event.PausedBy{pauseHash: event.ByCLI},
		},
		{
			name: "resume read a second time leaves a later pause open", records: []*event.PauseRecord{pause, resume, later, resume},
			wantOpen: laterHash, wantEnd: map[string]event.PausedBy{pauseHash: event.ByTimer, laterHash: ""},
		},
		{
			name: "resume with no pause before it adds the pause it names, ended", records: []*event.PauseRecord{resume, later},
			wantOpen: laterHash, wantEnd: map[string]event.PausedBy{pauseHash: event.ByTimer, laterHash: ""},
		},
		{
			name: "pause read a second time adds no row", records: []*event.PauseRecord{pause, pause},
			wantOpen: pauseHash, wantEnd: map[string]event.PausedBy{pauseHash: ""},
		},
		{
			name: "pause starting while another is open ends that one", records: []*event.PauseRecord{pause, later},
			wantOpen: laterHash, wantEnd: map[string]event.PausedBy{pauseHash: event.ByCLI, laterHash: ""},
		},
		{
			name: "pause read a second time after a later one starts leaves the later open", records: []*event.PauseRecord{pause, later, pause},
			wantOpen: laterHash, wantEnd: map[string]event.PausedBy{pauseHash: event.ByCLI, laterHash: ""},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writePauses(c.records...)

			s.assertPauses(c.wantOpen, c.wantEnd)
		})
	}
}

// assertPauses checks the hash of the open pause, "" for none, and what ended each pause, by the
// hash of its start.
func (s *IndexSuite) assertPauses(wantOpen string, wantEnd map[string]event.PausedBy) {
	open, ok, err := s.ix.OpenPause(s.T().Context())
	s.Require().NoError(err)
	gotOpen := ""
	if ok {
		gotOpen = open.Start.Hash
	}
	s.Equal(wantOpen, gotOpen)

	pauses, err := s.ix.Pauses(s.T().Context(), ts.Add(-time.Hour), ts.Add(3*time.Hour))
	s.Require().NoError(err)
	ended := map[string]event.PausedBy{}
	for _, p := range pauses {
		ended[p.Start.Hash] = p.EndedBy
		s.Equal(p.EndedBy == "", p.End.IsZero(), "a pause has an end time when it has what ended it")
	}
	s.Equal(wantEnd, ended)
}

func (s *IndexSuite) TestARetentionRecordForgetsThePausesWhoseResumeItRemoved() {
	pause := pauseRecord("sha256:pause", ts, event.ByApp)
	resume := resumeRecord(pause, ts.Add(time.Hour), event.ByTimer)
	later := pauseRecord("sha256:later", ts.Add(2*time.Hour), event.ByCLI)
	startOnly := event.PauseRecord{RecordType: event.RecordTypePause, Time: ts, Action: event.PauseStart, Hash: pause.Hash}
	cases := []struct {
		name string
		// together writes the pause lines and the retention record in one batch.
		together bool
		lines    []PauseLine
		want     []Pause
	}{
		{
			name:  "pause started and resumed in removed segments is forgotten",
			lines: []PauseLine{{Record: pause, Segment: firstSegment}, {Record: resume, Segment: firstSegment}},
			want:  []Pause{},
		},
		{
			name: "pause in the same batch as the retention record that removed it is forgotten", together: true,
			lines: []PauseLine{{Record: pause, Segment: firstSegment}, {Record: resume, Segment: firstSegment}},
			want:  []Pause{},
		},
		{
			name:  "pause whose resume is kept keeps the time and hash of its start",
			lines: []PauseLine{{Record: pause, Segment: firstSegment}, {Record: resume, Segment: secondSegment}},
			want:  []Pause{{Start: startOnly, End: resume.Time, EndedBy: event.ByTimer}},
		},
		{
			name:  "open pause whose start is removed stays open",
			lines: []PauseLine{{Record: pause, Segment: firstSegment}},
			want:  []Pause{{Start: startOnly}},
		},
		{
			name:  "pause ended by the next one starting is forgotten with its start",
			lines: []PauseLine{{Record: pause, Segment: firstSegment}, {Record: later, Segment: secondSegment}},
			want:  []Pause{{Start: *later}},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			if c.together {
				s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Pauses: c.lines, Retentions: []RetentionLine{retentionThrough(firstSegment)}}))
			} else {
				s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Pauses: c.lines}))
				s.writeRetentionThrough(firstSegment)
			}

			pauses, err := s.ix.Pauses(s.T().Context(), ts.Add(-time.Hour), ts.Add(3*time.Hour))
			s.Require().NoError(err)
			s.Equal(c.want, append([]Pause{}, pauses...))
			s.NotContains(s.column("SELECT name FROM segments"), firstSegment)
		})
	}
}

// writePauses writes each record in a batch of its own, all into the first segment.
func (s *IndexSuite) writePauses(records ...*event.PauseRecord) {
	for _, rec := range records {
		s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Pauses: []PauseLine{{Record: rec, Segment: firstSegment}}}))
	}
}

func pauseRecord(hash string, at time.Time, by event.PausedBy) *event.PauseRecord {
	return &event.PauseRecord{RecordType: event.RecordTypePause, Time: at, Action: event.PauseStart, By: by, Hash: hash}
}

func resumeRecord(pause *event.PauseRecord, at time.Time, by event.PausedBy) *event.PauseRecord {
	return &event.PauseRecord{
		RecordType: event.RecordTypePause, Time: at, Action: event.PauseEnd, By: by,
		Paused: pause.Hash, Since: pause.Time, Hash: "sha256:resume-" + pause.Hash,
	}
}
