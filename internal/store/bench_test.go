package store

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/event/synth"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

const (
	benchEvents = 1_000_000
	benchBatch  = 1_000
	pageSize    = 50
	walkSize    = 5000
	agentClaude = "claude-code"
)

type benchStore struct {
	lastTS        int64
	latestSession string
}

// listQueries mirrors the dashcam query options, each with the CLI defaults (--since 24h,
// --min-level LOW, --sort time, --order desc, --limit 50) unless the option overrides them. A
// query marked walk is also read to its end at walkSize events a page, as dashcam query --all does.
var listQueries = []struct {
	name  string
	query func(s *benchStore) index.Query
	walk  bool
}{
	{"defaults", func(s *benchStore) index.Query { return page(s, 24*time.Hour, index.Query{}) }, false},
	{"session latest", func(s *benchStore) index.Query { return page(s, 0, index.Query{Session: s.latestSession}) }, false},
	{"agent codex-cli since 7d", func(s *benchStore) index.Query {
		return page(s, 7*24*time.Hour, index.Query{Agent: "codex-cli"})
	}, false},
	{"agent claude-code since 7d min-level INFO", func(s *benchStore) index.Query {
		return everyLevel(page(s, 7*24*time.Hour, index.Query{Agent: agentClaude}))
	}, false},
	{"provider anthropic model claude-* since 30d min-level INFO", func(s *benchStore) index.Query {
		return everyLevel(page(s, 30*24*time.Hour, index.Query{Provider: "anthropic", Model: "claude-*"}))
	}, false},
	{"provider openai model gpt-5* since 30d", func(s *benchStore) index.Query {
		return page(s, 30*24*time.Hour, index.Query{Provider: "openai", Model: "gpt-5*"})
	}, true},
	{"min-level HIGH since 7d sort level", func(s *benchStore) index.Query {
		return page(s, 7*24*time.Hour, index.Query{MinLevel: event.LevelHigh, Sort: index.SortLevel})
	}, false},
	{"kind net.* since 30d order asc", func(s *benchStore) index.Query {
		return page(s, 30*24*time.Hour, index.Query{Kind: "net.*", Ascending: true})
	}, true},
	{"path ~/.aws/* since 30d", func(s *benchStore) index.Query {
		return page(s, 30*24*time.Hour, index.Query{Path: "/Users/dev/.aws/*"})
	}, false},
	{"unexplained since 7d", func(s *benchStore) index.Query {
		return page(s, 7*24*time.Hour, index.Query{Unexplained: true})
	}, false},
}

func page(s *benchStore, since time.Duration, q index.Query) index.Query {
	if since > 0 {
		q.Since = time.Unix(0, s.lastTS-since.Nanoseconds())
	}
	q.MinLevel = max(q.MinLevel, event.LevelLow)
	q.Limit = pageSize
	return q
}

// everyLevel makes q select INFO events too, about 95 of 100.
func everyLevel(q index.Query) index.Query {
	q.MinLevel = event.LevelInfo
	return q
}

// BenchmarkQueryFullRecords is roadmap M3's check: the first page of every dashcam query filter,
// with each event's full record read from the segments, over 1M events in about a month of
// hourly, compressed segments.
func BenchmarkQueryFullRecords(b *testing.B) {
	dir := b.TempDir()
	s := writeBenchStore(b, dir)
	r, err := OpenReader(b.Context(), dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = r.Close() })

	for _, lq := range listQueries {
		b.Run(lq.name, func(b *testing.B) {
			q := lq.query(s)
			var got Page
			for b.Loop() {
				if got, err = r.Events(b.Context(), q); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(got.Events)), "events")
		})
		if !lq.walk {
			continue
		}
		b.Run("all "+lq.name, func(b *testing.B) {
			q := lq.query(s)
			q.Limit = walkSize
			n := 0
			for b.Loop() {
				n = walk(b, r, q)
			}
			b.ReportMetric(float64(n), "events")
		})
	}
}

// BenchmarkSize writes six hours of the generator's mix of levels at 50 events a second, the
// target, through the writer, and reports the bytes an event takes in the index and in the
// compressed segments of the hours that are over, to check the estimates of the disk the defaults
// use. Each chain's last hour is left out, as it stays plain until the hour ends.
func BenchmarkSize(b *testing.B) {
	const rate, hours = 50, 6
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	for b.Loop() {
		dir := b.TempDir()
		clock := start
		w, err := OpenWriter(b.Context(), dir, func() time.Time { return clock })
		if err != nil {
			b.Fatal(err)
		}
		g := synth.New(1, start)
		for range rate * hours * 3600 / benchBatch {
			recs := make([]chain.Record, benchBatch)
			for i := range recs {
				ev := g.Next()
				ev.Time = clock
				recs[i] = ev
			}
			if err := w.Append(b.Context(), recs...); err != nil {
				b.Fatal(err)
			}
			clock = clock.Add(benchBatch * time.Second / rate)
		}
		if err := w.Close(); err != nil {
			b.Fatal(err)
		}
		segments, err := DiskSize(EventsDir(dir))
		if err != nil {
			b.Fatal(err)
		}
		all, err := DiskSize(dir)
		if err != nil {
			b.Fatal(err)
		}
		compressed, err := compressedSize(EventsDir(dir))
		if err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(all-segments)/(rate*hours*3600), "index-B/event")
		b.ReportMetric(float64(compressed)/(rate*(hours-1)*3600), "segment-B/event")
	}
}

// BenchmarkAppend times Writer.Append, the path dashcamd writes through, one batch of the
// generator's mix of levels per iteration. The writer's clock runs at rate events a second, so
// it syncs and starts segments as often as dashcamd would: a 250 ms flush at the 50 events a
// second target, and full batches at 10,000 a second.
func BenchmarkAppend(b *testing.B) {
	for _, c := range []struct{ size, rate int }{{16, 50}, {1000, 10_000}} {
		b.Run(fmt.Sprintf("batch %d at %d a second", c.size, c.rate), func(b *testing.B) {
			g := synth.New(1, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
			clock := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
			w, err := OpenWriter(b.Context(), b.TempDir(), func() time.Time { return clock })
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = w.Close() })
			for b.Loop() {
				b.StopTimer()
				recs := make([]chain.Record, c.size)
				for i := range recs {
					recs[i] = g.Next()
				}
				clock = clock.Add(time.Duration(c.size) * time.Second / time.Duration(c.rate))
				b.StartTimer()
				if err := w.Append(b.Context(), recs...); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(b.N*c.size)/b.Elapsed().Seconds(), "events/s")
		})
	}
}

// BenchmarkRebuild times building the index again from 1M events in about a month of hourly,
// compressed segments, as dashcamd does when the index is lost.
func BenchmarkRebuild(b *testing.B) {
	dir := b.TempDir()
	writeBenchStore(b, dir)
	for b.Loop() {
		if _, err := Rebuild(b.Context(), dir); err != nil {
			b.Fatal(err)
		}
	}
}

func walk(b *testing.B, r *Reader, q index.Query) int {
	b.Helper()
	n := 0
	for {
		got, err := r.Events(b.Context(), q)
		if err != nil {
			b.Fatal(err)
		}
		n += len(got.Events)
		if got.Next == nil {
			return n
		}
		q.After = got.Next
	}
}

func writeBenchStore(b *testing.B, dir string) *benchStore {
	b.Helper()
	g := synth.New(1, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	var clock time.Time
	w, err := segment.Open(EventsDir(dir), func() time.Time { return clock })
	if err != nil {
		b.Fatal(err)
	}
	ix, err := index.Open(b.Context(), IndexPath(dir))
	if err != nil {
		b.Fatal(err)
	}
	s := &benchStore{}
	for done := 0; done < benchEvents; done += benchBatch {
		evs := make([]*event.Event, benchBatch)
		for i := range evs {
			evs[i] = g.Next()
		}
		clock = evs[len(evs)-1].Time
		if err := appendAndIndex(b, w, ix, evs); err != nil {
			b.Fatal(err)
		}
		s.lastTS = clock.UnixNano()
	}
	sessions := g.Sessions()
	for _, rec := range sessions {
		if err := ix.Write(b.Context(), index.Batch{Sessions: []index.SessionLine{{Record: rec, Segment: ""}}}); err != nil {
			b.Fatal(err)
		}
	}
	s.latestSession = sessions[len(sessions)-1].ID
	if err := w.Close(); err != nil {
		b.Fatal(err)
	}
	if err := ix.Close(); err != nil {
		b.Fatal(err)
	}
	return s
}

func appendAndIndex(b *testing.B, w *segment.Writer, ix *index.Index, evs []*event.Event) error {
	b.Helper()
	recs := make([]chain.Record, len(evs))
	for i, ev := range evs {
		recs[i] = ev
	}
	locs, err := w.Append(recs...)
	if err != nil {
		return err
	}
	entries := make([]index.Entry, len(evs))
	for i, ev := range evs {
		entries[i] = index.Entry{Event: ev, Segment: locs[i].Segment, Offset: locs[i].Offset}
	}
	return ix.Write(b.Context(), index.Batch{Events: entries, Heads: map[string]index.Head{"": {Hash: w.Head()}}})
}

// compressedSize returns the bytes the compressed segments under dir take.
func compressedSize(dir string) (int64, error) {
	var size int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(d.Name(), ".zst") {
			return err
		}
		n, err := fileSize(d)
		size += n
		return err
	})
	return size, err
}
