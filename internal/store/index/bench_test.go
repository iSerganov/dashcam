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

const listColumns = `SELECT id, ts, kind, level, score, path, segment, offset FROM events`

func since(s *benchStore, d time.Duration) int64 { return s.lastTS - d.Nanoseconds() }

// benchQueries mirrors the dashcam query options, each with the CLI defaults
// (--since 24h, --min-level LOW, --sort time, --order desc) unless the option overrides them.
var benchQueries = []benchQuery{
	{"defaults", listColumns + ` WHERE ts >= ? AND level >= 1 ORDER BY ts DESC LIMIT 50`,
		func(s *benchStore) []any { return []any{since(s, 24*time.Hour)} }},
	{"session latest", listColumns + ` WHERE session_id = ? AND level >= 1 ORDER BY ts DESC LIMIT 50`,
		func(s *benchStore) []any { return []any{s.latestSession} }},
	{"agent codex-cli since 7d", listColumns + ` WHERE agent = ? AND ts >= ? AND level >= 1 ORDER BY ts DESC LIMIT 50`,
		func(s *benchStore) []any { return []any{"codex-cli", since(s, 7*24*time.Hour)} }},
	{"provider openai model gpt-5* since 30d", listColumns +
		` WHERE provider = ? AND model GLOB ? AND ts >= ? AND level >= 1 ORDER BY ts DESC LIMIT 50`,
		func(s *benchStore) []any { return []any{"openai", "gpt-5*", since(s, 30*24*time.Hour)} }},
	{"min-level HIGH since 7d sort level", listColumns +
		` WHERE level >= 3 AND ts >= ? ORDER BY level DESC, score DESC, ts DESC LIMIT 50`,
		func(s *benchStore) []any { return []any{since(s, 7*24*time.Hour)} }},
	{"kind net.* since 30d order asc", listColumns + ` WHERE kind GLOB ? AND ts >= ? AND level >= 1 ORDER BY ts ASC LIMIT 50`,
		func(s *benchStore) []any { return []any{"net.*", since(s, 30*24*time.Hour)} }},
	{"path ~/.aws/* since 30d", listColumns + ` WHERE path GLOB ? AND ts >= ? AND level >= 1 ORDER BY ts DESC LIMIT 50`,
		func(s *benchStore) []any { return []any{"/Users/dev/.aws/*", since(s, 30*24*time.Hour)} }},
	{"unexplained since 7d", listColumns + ` WHERE tool_use_id IS NULL AND ts >= ? AND level >= 1 ORDER BY ts DESC LIMIT 50`,
		func(s *benchStore) []any { return []any{since(s, 7*24*time.Hour)} }},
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
	for _, q := range benchQueries {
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
