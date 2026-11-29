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
	walkSize    = 5000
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
		if err := ix.UpsertSession(b.Context(), rec); err != nil {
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
	return entries[len(entries)-1].Event, ix.InsertEvents(context.Background(), entries, entries[len(entries)-1].Event.Hash)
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

type benchQuery struct {
	name string
	sql  string
	args func(s *benchStore) []any
}

// listQueries mirrors the dashcam query options, each with the CLI defaults (--since 24h,
// --min-level LOW, --sort time, --order desc, --limit 50) unless the option overrides them. A
// query marked walk is also read to its end at walkSize rows a page, as dashcam query --all does:
// one whose index gives the order, and one that sorts its matches again for each page.
var listQueries = []struct {
	name  string
	query func(s *benchStore) Query
	walk  bool
}{
	{"defaults", func(s *benchStore) Query { return page(s, 24*time.Hour, Query{}) }, false},
	{"session latest", func(s *benchStore) Query { return page(s, 0, Query{Session: s.latestSession}) }, false},
	{"agent codex-cli since 7d", func(s *benchStore) Query { return page(s, 7*24*time.Hour, Query{Agent: "codex-cli"}) }, false},
	{"provider openai model gpt-5* since 30d", func(s *benchStore) Query {
		return page(s, 30*24*time.Hour, Query{Provider: "openai", Model: "gpt-5*"})
	}, true},
	{"min-level HIGH since 7d sort level", func(s *benchStore) Query {
		return page(s, 7*24*time.Hour, Query{MinLevel: event.LevelHigh, Sort: SortLevel})
	}, false},
	{"kind net.* since 30d order asc", func(s *benchStore) Query {
		return page(s, 30*24*time.Hour, Query{Kind: "net.*", Ascending: true})
	}, true},
	{"path ~/.aws/* since 30d", func(s *benchStore) Query { return page(s, 30*24*time.Hour, Query{Path: "/Users/dev/.aws/*"}) }, false},
	{"unexplained since 7d", func(s *benchStore) Query { return page(s, 7*24*time.Hour, Query{Unexplained: true}) }, false},
}

func page(s *benchStore, since time.Duration, q Query) Query {
	if since > 0 {
		q.Since = time.Unix(0, s.lastTS-since.Nanoseconds())
	}
	q.MinLevel = max(q.MinLevel, event.LevelLow)
	q.Limit = pageSize
	return q
}

func since(s *benchStore, d time.Duration) int64 { return s.lastTS - d.Nanoseconds() }

// countQueries are the --group-by and dashcam sessions queries, as hand-written SQL until the
// index has an API for them.
var countQueries = []benchQuery{
	{"group-by agent since 30d", `SELECT agent, level, COUNT(*) FROM events WHERE ts >= ? GROUP BY agent, level`,
		func(s *benchStore) []any { return []any{since(s, 30*24*time.Hour)} }},
	{"group-by model since 30d", `SELECT provider, model, level, COUNT(*) FROM events WHERE ts >= ?
		GROUP BY provider, model, level`,
		func(s *benchStore) []any { return []any{since(s, 30*24*time.Hour)} }},
	{"group-by session since 24h", `SELECT session_id, level, COUNT(*) FROM events WHERE ts >= ?
		GROUP BY session_id, level LIMIT 50`,
		func(s *benchStore) []any { return []any{since(s, 24*time.Hour)} }},
	{"sessions since 24h", `SELECT id, agent, workspace, started_at, worst_score, counts FROM sessions
		WHERE started_at >= ? ORDER BY started_at DESC LIMIT 50`,
		func(s *benchStore) []any { return []any{since(s, 24*time.Hour)} }},
}

func BenchmarkQuery(b *testing.B) {
	s := loadStore(b)
	for _, lq := range listQueries {
		b.Run(lq.name, func(b *testing.B) {
			q := lq.query(s)
			query, args := q.build()
			b.Logf("plan: %s", queryPlan(b, s.ix, query, args))
			var rows []Row
			for b.Loop() {
				var err error
				if rows, err = s.ix.Query(b.Context(), q); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(rows)), "rows")
		})
		if !lq.walk {
			continue
		}
		b.Run("all "+lq.name, func(b *testing.B) {
			q := lq.query(s)
			q.Limit = walkSize
			rows := 0
			for b.Loop() {
				rows = walk(b, s.ix, q)
			}
			b.ReportMetric(float64(rows), "rows")
		})
	}
	for _, q := range countQueries {
		b.Run(q.name, func(b *testing.B) {
			args := q.args(s)
			b.Logf("plan: %s", queryPlan(b, s.ix, q.sql, args))
			rows := 0
			for b.Loop() {
				rows = runQuery(b, s.ix, q.sql, args)
			}
			b.ReportMetric(float64(rows), "rows")
		})
	}
}

func walk(b *testing.B, ix *Index, q Query) int {
	b.Helper()
	n := 0
	for {
		rows, err := ix.Query(b.Context(), q)
		if err != nil {
			b.Fatal(err)
		}
		if len(rows) == 0 {
			return n
		}
		n += len(rows)
		q.After = &rows[len(rows)-1]
	}
}

func runQuery(b *testing.B, ix *Index, query string, args []any) int {
	b.Helper()
	rows, err := ix.db.QueryContext(b.Context(), query, args...)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		b.Fatal(err)
	}
	dest := make([]any, len(cols))
	for i := range dest {
		dest[i] = new(any)
	}
	n := 0
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			b.Fatal(err)
		}
		n++
	}
	if err := rows.Err(); err != nil {
		b.Fatal(err)
	}
	if n > pageSize {
		b.Fatalf("query returned %d rows, more than a page", n)
	}
	return n
}

func queryPlan(b *testing.B, ix *Index, query string, args []any) string {
	b.Helper()
	rows, err := ix.db.QueryContext(b.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var steps []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			b.Fatal(err)
		}
		steps = append(steps, detail)
	}
	if err := rows.Err(); err != nil {
		b.Fatal(err)
	}
	return strings.Join(steps, " | ")
}
