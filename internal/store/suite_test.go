package store

import (
	"os"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/index"
)

// storeSuite is what the store's suites share: a new store folder for each test and subtest, a
// clock the writer reads, and a snapshot of everything the index answers.
type storeSuite struct {
	suite.Suite

	dir   string
	clock time.Time
}

func (s *storeSuite) SetupTest() {
	s.dir = s.T().TempDir()
}

func (s *storeSuite) SetupSubTest() {
	s.SetupTest()
}

func (s *storeSuite) now() time.Time {
	return s.clock
}

// rowView is an index row without its rowid, which only has to keep the rows' order: after
// retention deletes rows, a rebuilt index numbers them from 1 again.
type rowView struct {
	ID      string
	Time    time.Time
	Level   event.Level
	Score   int
	Segment string
	Offset  int64
}

type indexSnapshot struct {
	rows     []rowView
	counts   map[index.GroupBy][]index.Group
	sessions []event.SessionRecord
	heads    map[string]index.Head
	latest   *event.RetentionRecord
	cuts     []event.RetentionRecord
	pauses   []index.Pause
}

func (s *storeSuite) snapshot() indexSnapshot {
	ctx := s.T().Context()
	ix, err := index.OpenReadOnly(ctx, IndexPath(s.dir))
	s.Require().NoError(err)
	defer func() { s.Require().NoError(ix.Close()) }()

	snap := indexSnapshot{counts: map[index.GroupBy][]index.Group{}}
	q := index.Query{Ascending: true, Limit: 1000}
	for {
		rows, err := ix.Query(ctx, q)
		s.Require().NoError(err)
		for _, r := range rows {
			snap.rows = append(snap.rows, rowView{r.ID, r.Time, r.Level, r.Score, r.Segment, r.Offset})
		}
		if len(rows) < q.Limit {
			break
		}
		q.After = &rows[len(rows)-1]
	}
	for _, by := range []index.GroupBy{index.GroupAgent, index.GroupModel, index.GroupSession} {
		snap.counts[by], err = ix.Count(ctx, index.Query{}, by)
		s.Require().NoError(err)
	}
	snap.sessions, err = ix.Sessions(ctx, index.SessionFilter{})
	s.Require().NoError(err)
	snap.heads = map[string]index.Head{}
	for _, c := range chains {
		snap.heads[c], err = ix.Head(ctx, c)
		s.Require().NoError(err)
	}
	snap.latest, snap.cuts, err = ix.Retention(ctx)
	s.Require().NoError(err)
	snap.pauses, err = ix.Pauses(ctx, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	s.Require().NoError(err)
	return snap
}

// segmentFiles lists the main chain's segments.
func (s *storeSuite) segmentFiles() []string {
	return s.chainFiles("")
}

// chainFiles lists the segments of chain c.
func (s *storeSuite) chainFiles(c string) []string {
	entries, err := os.ReadDir(chainDir(s.dir, c))
	s.Require().NoError(err)
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && e.Name() != "writer.lock" {
			names = append(names, e.Name())
		}
	}
	return names
}
