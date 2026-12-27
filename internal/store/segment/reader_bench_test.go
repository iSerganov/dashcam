package segment

import (
	"io/fs"
	"os"
	"testing"
	"time"

	"github.com/iSerganov/dashcam/internal/event/synth"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

const (
	benchSegmentBytes = 100 << 20
	benchPage         = 50
)

// BenchmarkReadPage times reading one page of records, the way a query fetches what the index
// found, from an hour of about 100 MB of synthetic events, compressed and plain. Of a compressed
// segment a page costs decompressing the frames it touches, so "spread" is the worst case.
func BenchmarkReadPage(b *testing.B) {
	dir := b.TempDir()
	compressed, plain := writeBenchSegments(b, dir)
	logSizes(b, dir)

	r, err := NewReader(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = r.Close() })

	for _, segment := range []struct {
		name string
		locs []Location
	}{{"compressed", compressed}, {"plain", plain}} {
		n := len(segment.locs)
		for _, page := range []struct {
			name string
			locs []Location
		}{
			{"oldest", segment.locs[:benchPage]},
			{"spread", spread(segment.locs)},
			{"newest", segment.locs[n-benchPage:]},
		} {
			b.Run(segment.name+"/"+page.name, func(b *testing.B) {
				for b.Loop() {
					if _, err := r.Read(page.locs); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func writeBenchSegments(b *testing.B, dir string) ([]Location, []Location) {
	b.Helper()
	clock := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	w, err := Open(dir, func() time.Time { return clock })
	if err != nil {
		b.Fatal(err)
	}
	g := synth.New(1, clock)
	fill := func() []Location {
		var locs []Location
		for written := int64(0); written < benchSegmentBytes; {
			recs := make([]chain.Record, 1000)
			for i := range recs {
				recs[i] = g.Next()
			}
			batch, err := w.Append(recs...)
			if err != nil {
				b.Fatal(err)
			}
			locs = append(locs, batch...)
			written = batch[len(batch)-1].Offset
		}
		return locs
	}
	compressed := fill()
	clock = clock.Add(time.Hour)
	plain := fill()
	if err := w.Close(); err != nil {
		b.Fatal(err)
	}
	return compressed, plain
}

func spread(locs []Location) []Location {
	page := make([]Location, benchPage)
	for i := range page {
		page[i] = locs[(i+1)*len(locs)/benchPage-1]
	}
	return page
}

func logSizes(b *testing.B, dir string) {
	b.Helper()
	entries, err := fs.ReadDir(os.DirFS(dir), ".")
	if err != nil {
		b.Fatal(err)
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			b.Logf("%s: %d MB", e.Name(), info.Size()>>20)
		}
	}
}
