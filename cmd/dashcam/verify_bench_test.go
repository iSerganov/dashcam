package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/event/synth"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

const (
	benchEvents = 1_000_000
	benchBatch  = 1_000
)

// BenchmarkVerifyMillionEvents writes 1M synthetic events through the segment writer, about a
// month of hourly segments, then times dashcam verify over them. This is roadmap M2's 1M check.
func BenchmarkVerifyMillionEvents(b *testing.B) {
	dir := b.TempDir()
	writeBenchStore(b, dir)

	var out bytes.Buffer
	for b.Loop() {
		out.Reset()
		if err := verify(b.Context(), &out, dir, false); err != nil {
			b.Fatal(err)
		}
	}
	b.Log(out.String())
}

func writeBenchStore(b *testing.B, dir string) {
	b.Helper()
	g := synth.New(1, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	var clock time.Time
	w, err := segment.Open(store.EventsDir(dir), func() time.Time { return clock })
	if err != nil {
		b.Fatal(err)
	}
	var last *event.Event
	var lastLoc segment.Location
	for done := 0; done < benchEvents; done += benchBatch {
		recs := make([]chain.Record, benchBatch)
		for i := range recs {
			last = g.Next()
			recs[i] = last
		}
		clock = last.Time
		locs, err := w.Append(recs...)
		if err != nil {
			b.Fatal(err)
		}
		lastLoc = locs[len(locs)-1]
	}
	head := w.Head()
	if err := w.Close(); err != nil {
		b.Fatal(err)
	}

	ix, err := index.Open(b.Context(), store.IndexPath(dir))
	if err != nil {
		b.Fatal(err)
	}
	entry := index.Entry{Event: last, Segment: lastLoc.Segment, Offset: lastLoc.Offset}
	if err := ix.Write(b.Context(), index.Batch{Events: []index.Entry{entry}, Heads: map[string]index.Head{"": {Hash: head}}}); err != nil {
		b.Fatal(err)
	}
	if err := ix.Close(); err != nil {
		b.Fatal(err)
	}
}
