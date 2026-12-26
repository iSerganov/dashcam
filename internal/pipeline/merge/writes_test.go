package merge

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
)

type WritesSuite struct {
	suite.Suite
}

func TestWritesSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(WritesSuite))
}

// fileEv is an event of kind on pathA by pid, sec seconds after t0, with a stat of size when it
// is not negative.
func fileEv(kind event.Kind, sec, pid int, size int64) *event.Event {
	ev := &event.Event{
		Time: t0.Add(time.Duration(sec) * time.Second), Kind: kind,
		Proc: event.Proc{PID: pid}, File: &event.File{Path: pathA},
	}
	if size >= 0 {
		ev.File.Stat = &event.FileStat{Size: size}
	}
	return ev
}

// step is one event given to a Writes: observed, and added or closed when it is a write.
type step struct {
	ev        *event.Event
	start     time.Time
	truncates bool
	closed    bool
}

const pathC = "/Users/dev/work/c.go"

func size(n int64) *int64 { return new(n) }

// at is st on path instead of pathA.
func at(path string, st step) step {
	st.ev.File.Path = path
	return st
}

func readOf(n int64) step { return step{ev: fileEv(event.KindFileRead, 0, 2, n)} }

func truncating() step { return step{ev: fileEv(event.KindFileOpen, 1, 1, 0), truncates: true} }

// open is an open for writing at t0.
func open(size int64) step           { return step{ev: fileEv(event.KindFileOpen, 0, 1, size)} }
func write(sec int, size int64) step { return step{ev: fileEv(event.KindFileWrite, sec, 1, size)} }
func closing(sec int, size int64) step {
	return step{ev: fileEv(event.KindFileWrite, sec, 1, size), closed: true}
}

func (s *WritesSuite) TestOneEventPerOpenFile() {
	cases := []struct {
		name       string
		steps      []step
		wantCount  int
		wantBefore *int64
		wantAfter  int64
	}{
		{"two writes and a close are one event with both sizes", []step{open(100), write(1, 120), write(2, 140), closing(3, 140)}, 2, size(100), 140},
		{"a create then a write starts from 0", []step{{ev: fileEv(event.KindFileCreate, 0, 1, 0)}, write(1, 10), closing(2, 10)}, 0, size(0), 10},
		{"a write on a file opened before dashcamd has no size before", []step{write(1, 10), closing(2, 10)}, 0, nil, 10},
		{"a close with no write before it is the event", []step{open(100), closing(3, 80)}, 0, size(100), 80},
		{"a truncating open takes the last size seen, not its own", []step{readOf(500), truncating(), write(2, 3), closing(3, 3)}, 0, size(500), 3},
		{"a truncating open of a file never seen has no size before", []step{truncating(), write(2, 3), closing(3, 3)}, 0, nil, 3},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			got := run(NewWrites(WriteWindow, 100), c.steps)

			s.Require().Len(got, 1)
			s.Equal(event.KindFileWrite, got[0].Kind)
			s.Equal(c.wantCount, got[0].Count)
			s.Equal(c.wantBefore, got[0].File.SizeBefore)
			s.Equal(c.wantAfter, got[0].File.Stat.Size)
		})
	}
}

func (s *WritesSuite) TestALimitOfOneRemembersTheSizesOfTheLastTwoPaths() {
	elsewhere := func(path string) step { return at(path, open(7)) }
	cases := []struct {
		name       string
		steps      []step
		wantBefore *int64
	}{
		{"a size read one path ago is kept", []step{readOf(500), at(pathB, readOf(7)), truncating(), closing(3, 3)}, size(500)},
		{"a size read two paths ago is forgotten", []step{readOf(500), at(pathB, readOf(7)), at(pathC, readOf(7)), truncating(), closing(3, 3)}, nil},
		{"a size at an open one open ago is kept", []step{open(100), elsewhere(pathB), closing(3, 80)}, size(100)},
		{"a size at an open two opens ago is forgotten", []step{open(100), elsewhere(pathB), elsewhere(pathC), closing(3, 80)}, nil},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			got := run(NewWrites(WriteWindow, 1), c.steps)

			s.Require().Len(got, 1)
			s.Equal(c.wantBefore, got[0].File.SizeBefore)
		})
	}
}

func (s *WritesSuite) TestAWriteWithNoCloseIsReleasedEachWindowAndAtExit() {
	w := NewWrites(WriteWindow, 100)
	s.Empty(run(w, []step{open(0), write(1, 10), write(30, 20)}))
	s.Empty(w.Due(t0.Add(60*time.Second)), "the window of the first write has not ended")

	first := w.Due(t0.Add(61 * time.Second))
	s.Empty(run(w, []step{write(90, 30)}))
	last := w.ReleaseProcess(1)

	s.Require().Len(first, 1)
	s.Equal(int64(20), first[0].File.Stat.Size)
	s.Require().Len(last, 1)
	s.Equal(size(20), last[0].File.SizeBefore, "the next window starts where the last ended")
	s.Equal(int64(30), last[0].File.Stat.Size)
	s.Empty(w.Flush())
}

func (s *WritesSuite) TestAWriteAfterAFlushStartsWhereTheFlushedOneEnded() {
	w := NewWrites(WriteWindow, 100)
	s.Empty(run(w, []step{open(5), write(1, 20)}))
	s.Len(w.Flush(), 1)

	s.Empty(run(w, []step{write(2, 30)}))
	last := w.Flush()

	s.Require().Len(last, 1)
	s.Equal(size(20), last[0].File.SizeBefore)
}

func (s *WritesSuite) TestAReusedPIDDoesNotJoinTheOldProcessWrite() {
	w := NewWrites(WriteWindow, 100)
	later := t0.Add(time.Hour)
	s.Empty(run(w, []step{open(5), write(1, 6)}))
	s.Empty(run(w, []step{{ev: fileEv(event.KindFileWrite, 2, 1, 7), start: later}}))

	s.Len(w.Flush(), 2)
}

func (s *WritesSuite) TestReleaseSessionLetsGoOnlyThatSessionsWrites() {
	w := NewWrites(WriteWindow, 100)
	mine, theirs := fileEv(event.KindFileWrite, 1, 1, 1), fileEv(event.KindFileWrite, 1, 2, 1)
	w.Add(inSession(mine, "s1"), t0)
	w.Add(inSession(theirs, "s2"), t0)

	s.Equal([]*event.Event{mine}, w.ReleaseSession("s1"))
	s.Equal([]*event.Event{theirs}, w.Flush())
}

// run notes every step and adds the writes, and returns what was ready.
func run(w *Writes, steps []step) []*event.Event {
	var out []*event.Event
	for _, st := range steps {
		start := st.start
		if start.IsZero() {
			start = t0
		}
		w.Observe(st.ev, start, st.truncates)
		switch {
		case st.ev.Kind != event.KindFileWrite:
		case st.closed:
			out = append(out, w.Close(st.ev, start))
		default:
			w.Add(st.ev, start)
		}
	}
	return out
}
