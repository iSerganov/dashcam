package index

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/event/synth"
)

// benchEvents is the store size Gate 0 is measured at (doc/phase-0.md, G3).
const (
	benchEvents = 1_000_000
	batchSize   = 1000
	pageSize    = 50
)

var benchStart = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

type benchStore struct {
	ix            *Index
	lastTS        int64
	latestSession string
}

// loadStore builds a 1M-event index in the benchmark's temp dir. BenchmarkQuery runs only
// sub-benchmarks, so Go calls it once and every query shares this store.
func loadStore(b *testing.B) *benchStore {
	b.Helper()
	ix, err := Open(b.Context(), filepath.Join(b.TempDir(), "index.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = ix.Close() })

	s := &benchStore{ix: ix}
	g := synth.New(1, benchStart)
	began := time.Now()
	for done := 0; done < benchEvents; done += batchSize {
		last, err := insertBatch(ix, g, done)
		if err != nil {
			b.Fatal(err)
		}
		s.lastTS = last.Time.UnixNano()
	}
	sessions := g.Sessions()
	for _, rec := range sessions {
		if err := ix.Write(b.Context(), Batch{Sessions: []SessionLine{{Record: rec, Segment: testSegment}}}); err != nil {
			b.Fatal(err)
		}
	}
	s.latestSession = sessions[len(sessions)-1].ID
	b.Logf("loaded %d events and %d sessions in %s", benchEvents, len(sessions), time.Since(began).Round(time.Millisecond))
	return s
}

func insertBatch(ix *Index, g *synth.Generator, offset int) (*event.Event, error) {
	entries := make([]Entry, batchSize)
	for i := range entries {
		entries[i] = Entry{Event: g.Next(), Segment: "bench.ndjson", Offset: int64(offset+i) * 600}
	}
	return entries[len(entries)-1].Event, ix.Write(context.Background(), Batch{Events: entries, Heads: map[string]Head{"": {Hash: entries[len(entries)-1].Event.Hash}}})
}

func BenchmarkInsert(b *testing.B) {
	ix, err := Open(b.Context(), filepath.Join(b.TempDir(), "insert.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = ix.Close() }()
	g := synth.New(2, benchStart)
	done := 0
	for b.Loop() {
		if _, err := insertBatch(ix, g, done); err != nil {
			b.Fatal(err)
		}
		done += batchSize
	}
	b.ReportMetric(float64(done)/b.Elapsed().Seconds(), "events/s")
}

// countQueries are the --group-by queries over every level, as Gate 0 timed them.
var countQueries = []struct {
	name  string
	since time.Duration
	by    GroupBy
}{
	{"group-by agent since 30d", 30 * 24 * time.Hour, GroupAgent},
	{"group-by model since 30d", 30 * 24 * time.Hour, GroupModel},
	{"group-by session since 24h", 24 * time.Hour, GroupSession},
}

func BenchmarkQuery(b *testing.B) {
	s := loadStore(b)
	for _, cq := range countQueries {
		b.Run(cq.name, func(b *testing.B) {
			q := Query{Since: time.Unix(0, s.lastTS-cq.since.Nanoseconds())}
			query, args := countSQL(q, cq.by)
			b.Logf("plan: %s", queryPlan(b, s.ix, query, args))
			sessionsQuery, sessionsArgs := groupSQL(q, cq.by, "COUNT(DISTINCT session_id)", "")
			b.Logf("sessions plan: %s", queryPlan(b, s.ix, sessionsQuery, sessionsArgs))
			var groups []Group
			for b.Loop() {
				var err error
				if groups, err = s.ix.Count(b.Context(), q, cq.by); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(groups)), "groups")
		})
	}
	b.Run("sessions since 24h", func(b *testing.B) {
		f := SessionFilter{Since: time.Unix(0, s.lastTS-(24*time.Hour).Nanoseconds()), Limit: pageSize}
		var sessions []event.SessionRecord
		for b.Loop() {
			var err error
			if sessions, err = s.ix.Sessions(b.Context(), f); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(len(sessions)), "rows")
	})
}

func queryPlan(tb testing.TB, ix *Index, query string, args []any) string {
	tb.Helper()
	rows, err := ix.db.QueryContext(tb.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var steps []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			tb.Fatal(err)
		}
		steps = append(steps, detail)
	}
	if err := rows.Err(); err != nil {
		tb.Fatal(err)
	}
	return strings.Join(steps, " | ")
}
