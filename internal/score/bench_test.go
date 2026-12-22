package score

import (
	"testing"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/event/synth"
)

// BenchmarkScore scores the synthetic mix of events, one event an iteration. The target is under
// 2 µs an event, so the 10,000 events a second of the quality targets take under 2% of one core.
func BenchmarkScore(b *testing.B) {
	g := synth.New(1, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	events := make([]event.Event, 10_000)
	for i := range events {
		events[i] = *g.Next()
	}
	e := New(Config{DataDir: dataDir, PID: dashcamd})
	i := 0
	for b.Loop() {
		ev := events[i%len(events)]
		ev.Score, ev.Level, ev.Rules, ev.Reasons = 0, event.LevelInfo, nil, nil
		e.Score(&ev)
		i++
	}
}
