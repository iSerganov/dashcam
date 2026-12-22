package score

import (
	"strings"
	"testing"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/event/synth"
)

// BenchmarkScore scores one event an iteration. The target is under 2 µs an event, so the 10,000
// events a second of the quality targets take under 2% of one core. synth's mix is mostly events
// no rule matches, so the other cases measure what the mix hides: a scored event, and an agent's
// shell command, whose script is one long argument.
func BenchmarkScore(b *testing.B) {
	g := synth.New(1, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	mix := make([]*event.Event, 10_000)
	for i := range mix {
		mix[i] = g.Next()
	}
	shell := strings.Repeat("cd /Users/dev/work/project && go test ./... | tail -5; ", 150)
	cases := []struct {
		name   string
		events []*event.Event
	}{
		{name: "synth mix", events: mix},
		{name: "secret read", events: []*event.Event{fileEvent(event.KindFileRead, "/Users/dev/.aws/credentials", event.PathSecret)}},
		{name: "exec no rule matches", events: []*event.Event{exec("ls", "-la", workspace)}},
		{name: "terraform destroy", events: []*event.Event{exec("terraform", "destroy", "-auto-approve")}},
		{name: "8 KiB shell script", events: []*event.Event{exec("zsh", "-c", shell)}},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			e, err := New(Config{DataDir: dataDir, PID: dashcamd})
			if err != nil {
				b.Fatal(err)
			}
			i := 0
			for b.Loop() {
				e.Score(c.events[i%len(c.events)])
				i++
			}
		})
	}
}
