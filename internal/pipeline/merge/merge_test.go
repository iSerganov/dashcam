package merge

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
)

type MergeSuite struct {
	suite.Suite
}

func TestMergeSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(MergeSuite))
}

var t0 = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

const (
	pathA = "/Users/dev/work/a.go"
	pathB = "/Users/dev/work/b.go"
)

func inSession(ev *event.Event, id string) *event.Event {
	ev.Session = &event.Session{ID: id}
	return ev
}

// read is a read of path by pid, ms milliseconds after t0.
func read(ms, pid int, path string) *event.Event {
	return &event.Event{
		Time: t0.Add(time.Duration(ms) * time.Millisecond), Kind: event.KindFileRead,
		Proc: event.Proc{PID: pid}, File: &event.File{Path: path},
	}
}

func (s *MergeSuite) TestAddFoldsRepeatsInsideTheWindowIntoTheFirstRead() {
	cases := []struct {
		name       string
		events     []*event.Event
		wantStored int
		wantCount  int
	}{
		{"a read alone is held with no count", []*event.Event{read(0, 1, pathA)}, 1, 0},
		{"three reads of one file by one process are one event with count 3", []*event.Event{
			read(0, 1, pathA), read(100, 1, pathA), read(900, 1, pathA),
		}, 1, 3},
		{"a read of another path is not merged", []*event.Event{read(0, 1, pathA), read(100, 1, pathB)}, 2, 0},
		{"a read by another process is not merged", []*event.Event{read(0, 1, pathA), read(100, 2, pathA)}, 2, 0},
		{"a read by the same pid in another session is not merged", []*event.Event{
			inSession(read(0, 1, pathA), "s1"), inSession(read(100, 1, pathA), "s2"),
		}, 2, 0},
		{"a read after the window starts a new event", []*event.Event{read(0, 1, pathA), read(1000, 1, pathA)}, 2, 0},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			m := New(DefaultWindow)
			var stored []*event.Event
			for _, ev := range c.events {
				ready, _ := m.Add(ev)
				stored = append(stored, ready...)
			}
			stored = append(stored, m.Flush()...)

			s.Require().Len(stored, c.wantStored)
			s.Equal(c.wantCount, stored[0].Count)
			s.Equal(t0, stored[0].Time, "the merged event keeps the time of the first read")
		})
	}
}

func (s *MergeSuite) TestAddReportsWhichEventsWereFolded() {
	m := New(DefaultWindow)

	_, first := m.Add(read(0, 1, pathA))
	_, second := m.Add(read(10, 1, pathA))

	s.False(first)
	s.True(second)
}

func (s *MergeSuite) TestJoinsSaysWhatAddWouldFoldWithoutChangingIt() {
	m := New(DefaultWindow)
	s.False(m.Joins(read(0, 1, pathA)), "nothing is held yet")
	m.Add(read(0, 1, pathA))

	s.True(m.Joins(read(500, 1, pathA)), "a repeat inside the window")
	s.False(m.Joins(read(1000, 1, pathA)), "a repeat after the window")
	s.False(m.Joins(read(500, 1, pathB)), "another path")
	s.Require().Len(m.Flush(), 1)
	s.Zero(m.Flush(), "Joins held nothing")
}

func (s *MergeSuite) TestNothingButAnInfoReadIsHeld() {
	scored := read(0, 1, pathA)
	scored.Level = event.LevelLow
	write := read(0, 1, pathA)
	write.Kind = event.KindFileWrite
	noFile := read(0, 1, pathA)
	noFile.File = nil
	cases := []struct {
		name string
		ev   *event.Event
	}{
		{"an event above INFO", scored},
		{"a write", write},
		{"an event with no file", noFile},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			m := New(DefaultWindow)
			ready, merged := m.Add(c.ev)
			again, mergedAgain := m.Add(c.ev)

			s.Equal([]*event.Event{c.ev}, ready)
			s.Equal([]*event.Event{c.ev}, again)
			s.False(merged || mergedAgain)
			s.Empty(m.Flush())
		})
	}
}

func (s *MergeSuite) TestDueReleasesOnlyWindowsThatEndedAndOldestFirst() {
	m := New(DefaultWindow)
	m.Add(read(500, 1, pathB))
	m.Add(read(0, 1, pathA))

	s.Empty(m.Due(t0.Add(900 * time.Millisecond)))
	due := m.Due(t0.Add(1000 * time.Millisecond))
	s.Require().Len(due, 1)
	s.Equal(pathA, due[0].File.Path)
	s.Len(m.Due(t0.Add(2*time.Second)), 1)
	s.Empty(m.Flush())
}

func (s *MergeSuite) TestReleaseSessionLetsGoOnlyThatSessionsEvents() {
	m := New(DefaultWindow)
	m.Add(inSession(read(0, 1, pathA), "s1"))
	m.Add(inSession(read(0, 2, pathA), "s2"))

	released := m.ReleaseSession("s1")

	s.Require().Len(released, 1)
	s.Equal("s1", released[0].Session.ID)
	s.Len(m.Flush(), 1)
}

func (s *MergeSuite) TestEventsWithTheSameTimeAreReleasedInPidThenPathOrder() {
	m := New(DefaultWindow)
	m.Add(read(0, 2, pathA))
	m.Add(read(0, 1, pathB))
	m.Add(read(0, 1, pathA))

	got := m.Flush()

	s.Require().Len(got, 3)
	s.Equal([]string{pathA, pathB, pathA}, []string{got[0].File.Path, got[1].File.Path, got[2].File.Path})
	s.Equal([]int{1, 1, 2}, []int{got[0].Proc.PID, got[1].Proc.PID, got[2].Proc.PID})
}
