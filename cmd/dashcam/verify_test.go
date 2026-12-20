package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

type VerifySuite struct {
	suite.Suite

	dir   string
	clock time.Time
	ids   int
}

func TestVerifySuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(VerifySuite))
}

func (s *VerifySuite) SetupSubTest() {
	s.dir = s.T().TempDir()
	s.ids = 0
}

type verifyCase struct {
	name      string
	unindexed int
	tamper    func(newest string)
	wantErr   error
	wantOut   string
}

func (s *VerifySuite) TestVerify() {
	for _, c := range s.verifyCases() {
		s.Run(c.name, func() {
			c.tamper(s.buildStore(c.unindexed))

			out, err := s.runVerify()
			s.Require().ErrorIs(err, c.wantErr)
			if err != nil {
				out = err.Error()
			}
			s.Contains(out, c.wantOut)
		})
	}
}

func (s *VerifySuite) verifyCases() []verifyCase {
	return []verifyCase{
		{
			name:    "intact store reports its records, segments and head",
			tamper:  func(string) {},
			wantOut: "chain intact: 6 records in 2 segments, ending at head sha256:",
		},
		{
			name:      "batch written but not yet indexed is counted after the head",
			unindexed: 1,
			tamper:    func(string) {},
			wantOut:   "3 records after the head are not indexed yet",
		},
		{
			name: "edited record breaks the chain at its line",
			tamper: func(newest string) {
				data := s.read(newest)
				s.write(newest, bytes.Replace(data, []byte(eventID(5)), []byte(eventID(9)), 1))
			},
			wantErr: chain.ErrBadHash,
			wantOut: "line 2",
		},
		{
			name:    "deleted newest batch leaves a chain that never reaches the head",
			tamper:  func(newest string) { s.write(newest, nil) },
			wantErr: chain.ErrHeadMismatch,
		},
		{
			name:    "store without an index is refused",
			tamper:  func(string) { s.Require().NoError(os.Remove(store.IndexPath(s.dir))) },
			wantErr: store.ErrNoIndex,
		},
		{
			name:    "oldest segment removed by hand, with no retention record, is refused",
			tamper:  func(string) { s.Require().NoError(os.Remove(filepath.Join(store.EventsDir(s.dir), s.oldestSegment()))) },
			wantErr: chain.ErrBrokenLink,
		},
		{
			name:    "store after retention verifies from where the retention left it",
			tamper:  func(string) { s.retain() },
			wantOut: "where the last retention left it",
		},
		{
			name: "segment a retention recorded but did not get to remove is counted, not refused",
			tamper: func(string) {
				oldest := s.oldestSegment()
				data := s.read(oldest)
				s.retain()
				s.write(oldest, data)
			},
			wantOut: "3 records before it are waiting for retention to remove them",
		},
		{
			name:    "store with no records yet is intact",
			tamper:  func(string) { s.emptyStore() },
			wantOut: "the store holds no records yet",
		},
	}
}

func (s *VerifySuite) buildStore(unindexed int) string {
	w, err := segment.Open(store.EventsDir(s.dir), s.now)
	s.Require().NoError(err)
	ix, err := index.Open(s.T().Context(), store.IndexPath(s.dir))
	s.Require().NoError(err)

	var newest string
	for i, hour := range []int{10, 11} {
		s.clock = time.Date(2026, 11, 27, hour, 0, 0, 0, time.UTC)
		locs, entries := s.appendBatch(w)
		s.Require().NoError(ix.Write(s.T().Context(), index.Batch{Events: entries, Heads: map[string]index.Head{"": {Hash: w.Head()}}}), "batch %d", i)
		newest = locs[0].Segment
	}
	for range unindexed {
		s.appendBatch(w)
	}
	s.Require().NoError(w.Close())
	s.Require().NoError(ix.Close())
	return newest
}

func (s *VerifySuite) appendBatch(w *segment.Writer) ([]segment.Location, []index.Entry) {
	evs := make([]*event.Event, 3)
	recs := make([]chain.Record, len(evs))
	for i := range evs {
		s.ids++
		evs[i] = &event.Event{RecordType: event.RecordTypeEvent, ID: eventID(s.ids), Time: s.clock, Kind: event.KindFileRead}
		recs[i] = evs[i]
	}
	locs, err := w.Append(recs...)
	s.Require().NoError(err)
	entries := make([]index.Entry, len(evs))
	for i, ev := range evs {
		entries[i] = index.Entry{Event: ev, Segment: locs[i].Segment, Offset: locs[i].Offset}
	}
	return locs, entries
}

func (s *VerifySuite) oldestSegment() string {
	entries, err := os.ReadDir(store.EventsDir(s.dir))
	s.Require().NoError(err)
	return entries[0].Name()
}

func (s *VerifySuite) retain() {
	w, err := store.OpenWriter(s.T().Context(), s.dir, s.now)
	s.Require().NoError(err)
	removed, err := w.Retain(s.T().Context(), s.clock.Add(30*24*time.Hour), store.DefaultRetention)
	s.Require().NoError(err)
	s.Require().NotEmpty(removed)
	s.Require().NoError(w.Close())
}

func (s *VerifySuite) emptyStore() {
	s.Require().NoError(os.RemoveAll(s.dir))
	w, err := store.OpenWriter(s.T().Context(), s.dir, s.now)
	s.Require().NoError(err)
	s.Require().NoError(w.Close())
}

func (s *VerifySuite) now() time.Time {
	return s.clock
}

func (s *VerifySuite) runVerify() (string, error) {
	var out bytes.Buffer
	root := newRootCmd(env{stdout: &out, stderr: &out})
	root.SetArgs([]string{"verify", "--data-dir", s.dir})
	err := root.ExecuteContext(s.T().Context())
	return out.String(), err
}

func (s *VerifySuite) read(segment string) []byte {
	data, err := fs.ReadFile(os.DirFS(store.EventsDir(s.dir)), segment)
	s.Require().NoError(err)
	return data
}

func (s *VerifySuite) write(segment string, data []byte) {
	s.Require().NoError(os.WriteFile(filepath.Join(store.EventsDir(s.dir), segment), data, 0o600))
}

func eventID(n int) string {
	return fmt.Sprintf("01JDX7Q8T2B3C4D5E6F7G8%04d", n)
}
