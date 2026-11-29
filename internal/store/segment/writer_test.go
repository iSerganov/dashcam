package segment

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

type WriterSuite struct {
	suite.Suite

	dir   string
	clock time.Time
	ids   int
}

func TestWriterSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(WriterSuite))
}

func (s *WriterSuite) SetupTest() {
	s.dir = s.T().TempDir()
	s.clock = hm(10, 58)
	s.ids = 0
}

func (s *WriterSuite) SetupSubTest() {
	s.SetupTest()
}

func (s *WriterSuite) TestLocationsPointAtTheStartOfEachLine() {
	w := s.open()
	first := s.append(w, 2)
	second := s.append(w, 1)
	s.Require().NoError(w.Close())

	data, err := fs.ReadFile(os.DirFS(s.dir), "events-2026112710.ndjson")
	s.Require().NoError(err)
	for i, loc := range append(first, second...) {
		s.Equal("events-2026112710.ndjson", loc.Segment)
		line, _, _ := bytes.Cut(data[loc.Offset:], []byte("\n"))
		var ev event.Event
		s.Require().NoError(json.Unmarshal(line, &ev))
		s.Equal(eventID(i+1), ev.ID)
	}
}

type step struct {
	at          time.Time
	reopenFirst bool
}

func (s *WriterSuite) TestChainContinuesAcrossBatchesHoursAndRestarts() {
	cases := []struct {
		name         string
		steps        []step
		emptySegment string
		wantSegments int
	}{
		{"batches in one hour share a segment", []step{{hm(10, 58), false}, {hm(10, 59), false}}, "", 1},
		{"batch in a new hour starts a segment linked to the last one", []step{{hm(10, 59), false}, {hm(11, 0), false}}, "", 2},
		{"reopened store appends to the segment of the hour", []step{{hm(10, 58), false}, {hm(10, 59), true}}, "", 1},
		{"reopened store links a new hour to the last record", []step{{hm(10, 59), false}, {hm(11, 0), true}}, "", 2},
		{"reopened store skips an empty newest segment", []step{{hm(10, 59), false}, {hm(12, 0), true}}, "events-2026112711.ndjson", 3},
		{"clock stepping back keeps writing to the newest segment", []step{{hm(11, 0), false}, {hm(10, 59), false}}, "", 1},
		{"reopened store with a clock behind its newest segment appends to that segment", []step{{hm(11, 0), false}, {hm(10, 59), true}}, "", 1},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			w := s.open()
			for _, st := range c.steps {
				if st.reopenFirst {
					s.Require().NoError(w.Close())
					if c.emptySegment != "" {
						s.Require().NoError(os.WriteFile(filepath.Join(s.dir, c.emptySegment), nil, fileMode))
					}
					w = s.open()
				}
				s.clock = st.at
				s.append(w, 3)
			}
			s.Require().NoError(w.Close())

			names, err := segments(s.dir)
			s.Require().NoError(err)
			s.Len(names, c.wantSegments)
			s.Equal(3*len(c.steps), s.verifyStore(names))
		})
	}
}

func (s *WriterSuite) TestOpenRefusesASegmentEndingInAPartialLine() {
	partial := []byte(`{"record_type":"event","id":"01JDX7Q8T2B3`)
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, "events-2026112710.ndjson"), partial, fileMode))

	_, err := Open(s.dir, s.now)
	s.ErrorIs(err, ErrPartialLine)
}

func (s *WriterSuite) open() *Writer {
	w, err := Open(s.dir, s.now)
	s.Require().NoError(err)
	return w
}

func (s *WriterSuite) now() time.Time {
	return s.clock
}

func (s *WriterSuite) append(w *Writer, n int) []Location {
	recs := make([]chain.Record, n)
	for i := range recs {
		s.ids++
		recs[i] = &event.Event{RecordType: event.RecordTypeEvent, ID: eventID(s.ids), Time: s.clock, Kind: event.KindFileRead}
	}
	locs, err := w.Append(recs...)
	s.Require().NoError(err)
	return locs
}

func (s *WriterSuite) verifyStore(names []string) int {
	v := chain.NewVerifier(chain.Genesis)
	count := 0
	for _, name := range names {
		data, err := fs.ReadFile(os.DirFS(s.dir), name)
		s.Require().NoError(err)
		for line := range bytes.Lines(data) {
			s.Require().NoError(v.Check(line), "%s line %d", name, count)
			count++
		}
	}
	return count
}

func hm(hour, minute int) time.Time {
	return time.Date(2026, 11, 27, hour, minute, 0, 0, time.UTC)
}

func eventID(n int) string {
	return fmt.Sprintf("01JDX7Q8T2B3C4D5E6F7G8%04d", n)
}
