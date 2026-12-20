package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

type ReaderSuite struct {
	suite.Suite

	dir      string
	appended []*event.Event
}

func TestReaderSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ReaderSuite))
}

func (s *ReaderSuite) SetupTest() {
	s.dir = s.T().TempDir()
	s.appended = nil
}

func (s *ReaderSuite) SetupSubTest() {
	s.SetupTest()
}

func (s *ReaderSuite) TestEventsReturnsFullRecordsInQueryOrder() {
	s.write()()

	page := s.events(index.Query{Ascending: true})
	s.Equal(s.appended, page.Events)
	s.Nil(page.Next)
}

func (s *ReaderSuite) TestEventsPagesFollowNext() {
	s.write()()

	var got []string
	q := index.Query{Ascending: true, Limit: 2}
	for range len(s.appended) + 1 {
		page := s.events(q)
		for _, ev := range page.Events {
			got = append(got, ev.ID)
		}
		if page.Next == nil {
			break
		}
		q.After = page.Next
	}
	s.Equal(s.ids(), got)
}

func (s *ReaderSuite) TestEventsRefusesAnIndexRowThatPointsAtAnotherRecord() {
	s.write()()
	ix, err := index.Open(s.T().Context(), IndexPath(s.dir))
	s.Require().NoError(err)
	ghost := &event.Event{ID: "ghost", Time: s.appended[0].Time, Kind: event.KindProcExec, Hash: "sha256:ghost"}
	first := s.locate(s.appended[0].ID)
	entry := index.Entry{Event: ghost, Segment: first.Segment, Offset: first.Offset}
	s.Require().NoError(ix.Write(s.T().Context(), index.Batch{Events: []index.Entry{entry}, Heads: map[string]index.Head{"": {Hash: ghost.Hash}}}))
	s.Require().NoError(ix.Close())

	r := s.open()
	defer func() { s.Require().NoError(r.Close()) }()
	_, err = r.Events(s.T().Context(), index.Query{})
	s.Require().ErrorIs(err, ErrIndexMismatch)
}

func (s *ReaderSuite) TestEventsReportsASegmentThatRetentionRemoved() {
	s.write()()
	first := s.locate(s.appended[0].ID)
	s.Require().NoError(os.Remove(filepath.Join(EventsDir(s.dir), first.Segment+".zst")))

	r := s.open()
	defer func() { s.Require().NoError(r.Close()) }()
	_, err := r.Events(s.T().Context(), index.Query{})
	s.Require().ErrorIs(err, ErrRemoved)
}

func (s *ReaderSuite) TestReaderWorksOnAStoreItCannotWrite() {
	cases := []struct {
		name    string
		running bool
	}{
		{"while the writer has the store open", true},
		{"after the writer closed and SQLite removed its WAL files", false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			closeWriter := s.write()
			if !c.running {
				closeWriter()
			}
			s.makeReadOnly()

			s.Equal(s.ids(), idsOf(s.events(index.Query{Ascending: true}).Events))
			if c.running {
				closeWriter()
			}
		})
	}
}

const secondID = "e101"

func (s *ReaderSuite) TestEventFindsAnIDOrTheOneIDThatEndsWithIt() {
	const wholeID = "e111"
	cases := []struct {
		name    string
		id      string
		want    string
		matches []string
		wantErr error
	}{
		{name: "a whole ID", id: wholeID, want: wholeID},
		{name: "a suffix, read from the compressed segment", id: "01", want: secondID},
		{name: "a suffix that ends two IDs", id: "1", matches: []string{secondID, wholeID}},
		{name: "a LIKE wildcard is a plain character", id: "%", wantErr: ErrNoEvent},
		{name: "an ID no event has", id: "e999", wantErr: ErrNoEvent},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.write()()
			r := s.open()
			defer func() { s.Require().NoError(r.Close()) }()
			ev, err := r.Event(s.T().Context(), c.id)
			var amb *AmbiguousIDError
			switch {
			case c.matches != nil:
				s.Require().ErrorAs(err, &amb)
				s.Equal(c.matches, amb.Matches)
			case c.wantErr != nil:
				s.Require().ErrorIs(err, c.wantErr)
			default:
				s.Require().NoError(err)
				s.Equal(c.want, ev.ID)
			}
		})
	}
}

func (s *ReaderSuite) TestDiskSizeAddsUpTheSegmentsAndTheIndex() {
	s.write()()
	var want int64
	for _, dir := range []string{s.dir, EventsDir(s.dir)} {
		entries, err := os.ReadDir(dir)
		s.Require().NoError(err)
		for _, e := range entries {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				want += info.Size()
			}
		}
	}
	got, err := DiskSize(s.dir)
	s.Require().NoError(err)
	s.Positive(got)
	s.Equal(want, got)
}

func (s *ReaderSuite) TestEventsByIDKeepsOrderAndMarksRemovedEventsNil() {
	cases := []struct {
		name string
		ids  []string
		want []string
	}{
		{name: "none asked for", ids: nil, want: []string{}},
		{name: "an ID that is gone between two that are stored", ids: []string{"e111", "e999", secondID}, want: []string{"e111", "", secondID}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.write()()
			r := s.open()
			defer func() { s.Require().NoError(r.Close()) }()
			evs, err := r.EventsByID(s.T().Context(), c.ids)
			s.Require().NoError(err)
			got := make([]string, len(evs))
			for i, ev := range evs {
				if ev != nil {
					got[i] = ev.ID
				}
			}
			s.Equal(c.want, got)
		})
	}
}

type vanishingEntry struct {
	fs.DirEntry

	err error
}

func (v vanishingEntry) Info() (fs.FileInfo, error) { return nil, v.err }

func (s *ReaderSuite) TestFileSizeIgnoresAFileRetentionRemoved() {
	cases := []struct {
		name    string
		err     error
		wantErr error
	}{
		{name: "a file that is gone", err: fs.ErrNotExist},
		{name: "a file that cannot be read", err: fs.ErrPermission, wantErr: fs.ErrPermission},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			n, err := fileSize(vanishingEntry{err: c.err})
			s.Require().ErrorIs(err, c.wantErr)
			s.Zero(n)
		})
	}
}

func (s *ReaderSuite) write() func() {
	// Three events in each of two hours, so the first hour's segment is compressed.
	clock := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	w, err := segment.Open(EventsDir(s.dir), func() time.Time { return clock })
	s.Require().NoError(err)
	ix, err := index.Open(s.T().Context(), IndexPath(s.dir))
	s.Require().NoError(err)
	for _, hour := range []int{10, 11} {
		clock = time.Date(2026, 11, 27, hour, 0, 0, 0, time.UTC)
		evs := make([]*event.Event, 3)
		recs := make([]chain.Record, len(evs))
		for i := range evs {
			evs[i] = &event.Event{RecordType: event.RecordTypeEvent, ID: fmt.Sprintf("e%02d%d", hour, i),
				Time: clock.Add(time.Duration(i) * time.Second), Kind: event.KindFileRead}
			recs[i] = evs[i]
		}
		locs, err := w.Append(recs...)
		s.Require().NoError(err)
		entries := make([]index.Entry, len(evs))
		for i, ev := range evs {
			entries[i] = index.Entry{Event: ev, Segment: locs[i].Segment, Offset: locs[i].Offset}
		}
		s.Require().NoError(ix.Write(s.T().Context(), index.Batch{Events: entries, Heads: map[string]index.Head{"": {Hash: w.Head()}}}))
		s.appended = append(s.appended, evs...)
	}
	return func() { s.Require().NoError(errors.Join(w.Close(), ix.Close())) }
}

func (s *ReaderSuite) makeReadOnly() {
	for _, dir := range []string{EventsDir(s.dir), s.dir} {
		entries, err := os.ReadDir(dir)
		s.Require().NoError(err)
		for _, e := range entries {
			if e.Type().IsRegular() {
				s.Require().NoError(os.Chmod(filepath.Join(dir, e.Name()), 0o400))
			}
		}
		s.Require().NoError(chmodDir(dir, 0o500))
		// Give the folder back its write access, so TempDir's cleanup can remove it.
		s.T().Cleanup(func() { _ = chmodDir(dir, 0o700) })
	}
}

func chmodDir(dir string, mode os.FileMode) error {
	return os.Chmod(dir, mode)
}

func (s *ReaderSuite) open() *Reader {
	r, err := OpenReader(s.T().Context(), s.dir)
	s.Require().NoError(err)
	return r
}

func (s *ReaderSuite) events(q index.Query) Page {
	r := s.open()
	defer func() { s.Require().NoError(r.Close()) }()
	page, err := r.Events(s.T().Context(), q)
	s.Require().NoError(err)
	return page
}

func (s *ReaderSuite) locate(id string) segment.Location {
	var found segment.Location
	s.Require().NoError(segment.Scan(EventsDir(s.dir), func(loc segment.Location, line []byte) error {
		var ev event.Event
		if err := json.Unmarshal(line, &ev); err == nil && ev.ID == id {
			found = loc
		}
		return nil
	}))
	return found
}

func (s *ReaderSuite) ids() []string {
	return idsOf(s.appended)
}

func idsOf(evs []*event.Event) []string {
	ids := make([]string, len(evs))
	for i, ev := range evs {
		ids[i] = ev.ID
	}
	return ids
}
