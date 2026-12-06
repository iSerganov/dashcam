package summary

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
)

type SummarySuite struct {
	suite.Suite
}

func TestSummarySuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(SummarySuite))
}

var t0 = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

// by is an event of pid at sec seconds after t0.
func by(pid, sec int) *event.Event {
	return &event.Event{
		Time: t0.Add(time.Duration(sec) * time.Second), Session: &event.Session{ID: "s1"},
		Proc: event.Proc{PID: pid, Exe: "/usr/bin/git"},
	}
}

func (s *SummarySuite) TestDueWritesARecordPerProcessMinuteThatLeftSomethingOut() {
	tr := New()
	for range 5 {
		tr.Read(by(1, 3))
	}
	tr.Merged(by(1, 3))
	tr.Merged(by(1, 4))
	tr.Directory(by(1, 5))
	tr.Read(by(2, 10)) // read and stored: nothing left out
	tr.Read(by(3, 70)) // the next minute
	tr.Directory(by(3, 70))

	s.Empty(tr.Due(t0.Add(59*time.Second)), "the minute has not ended")
	due := tr.Due(t0.Add(time.Minute))

	s.Require().Len(due, 1, "the process that left nothing out has no record, and the next minute has not ended")
	s.Equal(&event.SummaryRecord{
		RecordType: event.RecordTypeSummary, Window: event.WindowMinute, Start: t0, SessionID: "s1",
		PID: 1, Process: "git", Reads: 5, Merged: 2, Directories: 1,
	}, due[0])
	s.Empty(tr.Due(t0.Add(time.Minute)), "a record is written once")
}

func (s *SummarySuite) TestFlushWritesTheMinuteThatHasNotEnded() {
	tr := New()
	tr.Directory(by(1, 3))
	tr.Directory(by(1, 65))

	flushed := tr.Flush()

	s.Require().Len(flushed, 2)
	s.Equal(t0, flushed[0].Start)
	s.Equal(t0.Add(time.Minute), flushed[1].Start)
	s.Empty(tr.Flush())
}

func (s *SummarySuite) TestAProcessInTwoSessionsIsCountedApart() {
	tr := New()
	other := by(1, 3)
	other.Session = &event.Session{ID: "s2"}
	tr.Directory(by(1, 3))
	tr.Directory(other)

	s.Len(tr.Flush(), 2)
}

func (s *SummarySuite) TestConnectsOverTheCapAreCountedUnderTheProcessName() {
	tests := []struct {
		name string
		proc event.Proc
		want string
	}{
		{"a network event is named by its lineage", event.Proc{PID: 7, Lineage: []string{"node 7", "claude 1"}}, "node"},
		{"a name with a space keeps it", event.Proc{PID: 7, Lineage: []string{"Code Helper 7"}}, "Code Helper"},
		{"an executable wins over the lineage", event.Proc{PID: 7, Exe: "/usr/bin/curl", Lineage: []string{"node 7"}}, "curl"},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			tr := New()
			ev := &event.Event{Time: t0, Session: &event.Session{ID: "s1"}, Proc: tc.proc}
			tr.NetDropped(ev)
			tr.NetDropped(ev)

			flushed := tr.Flush()

			s.Require().Len(flushed, 1, "a minute with only dropped connects still gets a record")
			s.Equal(2, flushed[0].NetDropped)
			s.Equal(tc.want, flushed[0].Process)
			s.Zero(flushed[0].Reads)
		})
	}
}
