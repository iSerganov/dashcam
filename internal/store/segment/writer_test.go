package segment

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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

	data, err := fs.ReadFile(os.DirFS(s.dir), seg(firstAt10))
	s.Require().NoError(err)
	for i, loc := range append(first, second...) {
		s.Equal(seg(firstAt10), loc.Segment)
		line, _, _ := bytes.Cut(data[loc.Offset:], []byte("\n"))
		var ev event.Event
		s.Require().NoError(json.Unmarshal(line, &ev))
		s.Equal(eventID(i+1), ev.ID)
	}
}

const (
	firstAt10  = "00000001-2026112710"
	secondAt11 = "00000002-2026112711"
)

type step struct {
	at          time.Time
	reopenFirst bool
}

type chainCase struct {
	name         string
	steps        []step
	emptySegment string
	want         []string
}

func chainCases() []chainCase {
	return []chainCase{
		{
			name:  "batches in one hour share a segment",
			steps: []step{{at: hm(10, 58)}, {at: hm(10, 59)}},
			want:  []string{firstAt10},
		},
		{
			name:  "batch in a new hour starts the next segment",
			steps: []step{{at: hm(10, 59)}, {at: hm(11, 0)}},
			want:  []string{firstAt10, secondAt11},
		},
		{
			name:  "reopened store appends to the segment of the hour",
			steps: []step{{at: hm(10, 58)}, {at: hm(10, 59), reopenFirst: true}},
			want:  []string{firstAt10},
		},
		{
			name:  "reopened store links a new hour to the last record",
			steps: []step{{at: hm(10, 59)}, {at: hm(11, 0), reopenFirst: true}},
			want:  []string{firstAt10, secondAt11},
		},
		{
			name:         "reopened store skips an empty newest segment",
			steps:        []step{{at: hm(10, 59)}, {at: hm(12, 0), reopenFirst: true}},
			emptySegment: secondAt11,
			want:         []string{firstAt10, secondAt11, "00000003-2026112712"},
		},
		{
			name:  "clock stepping back starts a segment for its own hour",
			steps: []step{{at: hm(11, 0)}, {at: hm(10, 59)}},
			want:  []string{"00000001-2026112711", "00000002-2026112710"},
		},
		{
			name:  "reopened store with a clock behind its newest segment starts a segment for its own hour",
			steps: []step{{at: hm(11, 0)}, {at: hm(10, 59), reopenFirst: true}},
			want:  []string{"00000001-2026112711", "00000002-2026112710"},
		},
		{
			name:  "clock jumping ahead and back misnames only the batch written in between",
			steps: []step{{at: hm(10, 0)}, {at: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)}, {at: hm(10, 5)}},
			want:  []string{firstAt10, "00000002-2099010100", "00000003-2026112710"},
		},
	}
}

func (s *WriterSuite) TestChainContinuesAcrossBatchesHoursAndRestarts() {
	for _, c := range chainCases() {
		s.Run(c.name, func() {
			w := s.open()
			for _, st := range c.steps {
				if st.reopenFirst {
					s.Require().NoError(w.Close())
					if c.emptySegment != "" {
						s.Require().NoError(os.WriteFile(filepath.Join(s.dir, seg(c.emptySegment)), nil, fileMode))
					}
					w = s.open()
				}
				s.clock = st.at
				s.append(w, 3)
			}
			s.Require().NoError(w.Close())

			s.Equal(segs(c.want...), s.segmentFiles())
			s.Equal(3*len(c.steps), s.verifyStore())
		})
	}
}

func (s *WriterSuite) TestOpenCutsAPartialLastLineAndContinuesTheChain() {
	cases := []struct {
		name      string
		partialIn string
		reopenAt  time.Time
		want      []string
	}{
		{
			name:      "partial line after complete lines is cut",
			partialIn: firstAt10,
			reopenAt:  hm(10, 30),
			want:      []string{firstAt10},
		},
		{
			name:      "segment holding only a partial line is cut to empty",
			partialIn: secondAt11,
			reopenAt:  hm(11, 30),
			want:      []string{firstAt10, secondAt11},
		},
	}
	partial := []byte(`{"record_type":"event","id":"01JDX7Q8T2B3`)
	for _, c := range cases {
		s.Run(c.name, func() {
			w := s.open()
			s.append(w, 2)
			s.Require().NoError(w.Close())
			f, err := os.OpenFile(filepath.Join(s.dir, seg(c.partialIn)), os.O_WRONLY|os.O_CREATE|os.O_APPEND, fileMode)
			s.Require().NoError(err)
			_, err = f.Write(partial)
			s.Require().NoError(errors.Join(err, f.Close()))

			s.clock = c.reopenAt
			w = s.open()
			s.Equal(int64(len(partial)), w.Dropped())
			s.append(w, 1)
			s.Require().NoError(w.Close())

			s.Equal(segs(c.want...), s.segmentFiles())
			s.Equal(3, s.verifyStore())
		})
	}
}

func (s *WriterSuite) TestOpenIgnoresFilesThatAreNotSegments() {
	for _, name := range []string{"events-old.ndjson", "events-2026112710.ndjson", "events-1-2026112710.ndjson", "notes.txt"} {
		s.Require().NoError(os.WriteFile(filepath.Join(s.dir, name), []byte("not a record\n"), fileMode))
	}
	w := s.open()
	locs := s.append(w, 1)
	s.Require().NoError(w.Close())

	s.Equal(seg(firstAt10), locs[0].Segment)
}

func (s *WriterSuite) TestOpenFindsSegmentsInAFolderWhoseNameHasGlobCharacters() {
	s.dir = filepath.Join(s.dir, "store[1]")
	for range 2 {
		w := s.open()
		s.append(w, 1)
		s.Require().NoError(w.Close())
	}
	s.Equal(2, s.verifyStore())
}

func (s *WriterSuite) TestOpenRefusesASecondWriterUntilTheFirstCloses() {
	w := s.open()
	_, err := Open(s.dir, s.now)
	s.Require().ErrorIs(err, ErrLocked)
	s.Require().NoError(w.Close())

	s.Require().NoError(s.open().Close())
}

func (s *WriterSuite) TestAppendRefusesALineOverTheLimitAndKeepsTheChain() {
	w := s.open()
	s.append(w, 1)
	big := &event.Event{
		RecordType: event.RecordTypeEvent, ID: eventID(99), Time: s.clock, Kind: event.KindFileWrite,
		Intent: &event.Intent{Tool: "Write", Input: strings.Repeat("x", maxLineLen)},
	}
	_, err := w.Append(big)
	s.Require().ErrorIs(err, ErrTooLong)
	s.append(w, 1)
	s.Require().NoError(w.Close())

	s.Equal(2, s.verifyStore())
}

func (s *WriterSuite) TestAppendKeepsFailingAfterAWriteItCouldNotCutBack() {
	w := s.open()
	s.append(w, 1)
	s.Require().NoError(w.file.Close())
	rec := &event.Event{RecordType: event.RecordTypeEvent, ID: eventID(99), Time: s.clock}

	_, first := w.Append(rec)
	s.Require().ErrorIs(first, os.ErrClosed)
	_, second := w.Append(rec)
	s.Equal(first, second)
	s.Require().Error(w.Close())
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

var storeFile = regexp.MustCompile(`^events-\d{8}-\d{10}\.ndjson(\.zst)?(\.tmp)?$`)

func (s *WriterSuite) storeFiles() []string {
	entries, err := os.ReadDir(s.dir)
	s.Require().NoError(err)
	var names []string
	for _, e := range entries {
		if storeFile.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

func (s *WriterSuite) segmentFiles() []string {
	names := s.storeFiles()
	for i, name := range names {
		names[i] = strings.TrimSuffix(name, zstExt)
	}
	return names
}

func (s *WriterSuite) verifyStore() int {
	v := chain.NewVerifier(chain.Genesis, "")
	count := 0
	s.Require().NoError(Scan(s.dir, func(loc Location, line []byte) error {
		if err := v.Check(line); err != nil {
			return fmt.Errorf("%s, record %d: %w", loc.Segment, count, err)
		}
		count++
		return nil
	}))
	return count
}

func hm(hour, minute int) time.Time {
	return time.Date(2026, 11, 27, hour, minute, 0, 0, time.UTC)
}

func eventID(n int) string {
	return fmt.Sprintf("01JDX7Q8T2B3C4D5E6F7G8%04d", n)
}

func seg(seqAndHour string) string {
	return "events-" + seqAndHour + ".ndjson"
}

func segs(seqsAndHours ...string) []string {
	names := make([]string, len(seqsAndHours))
	for i, sh := range seqsAndHours {
		names[i] = seg(sh)
	}
	return names
}
