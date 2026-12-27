package health

import (
	"fmt"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
)

// State is whether dashcamd records, as dashcam status and the menu bar show it.
type State string

// The recording states.
const (
	StateRecording State = "recording"
	StatePaused    State = "paused"
	StateDegraded  State = "degraded"
	StateStopped   State = "stopped"
)

// StaleAfter is how old the health file may be before dashcamd counts as stopped: dashcamd
// rewrites it every 10 s.
const StaleAfter = 30 * time.Second

// DroppedFor is how long recording counts as degraded after the OS dropped events.
const DroppedFor = 10 * time.Minute

// TimeLayout is how a state's reason writes a time.
const TimeLayout = "2006-01-02 15:04:05 MST"

// Recording decides from f, the health file dashcamd last wrote, whether it records at now, and
// if not why, with times in loc.
func Recording(f *File, now time.Time, loc *time.Location) (State, string) {
	switch {
	case !f.Stopped.IsZero():
		return StateStopped, "dashcamd stopped at " + f.Stopped.In(loc).Format(TimeLayout)
	case now.Sub(f.Written) > StaleAfter:
		return StateStopped, "dashcamd last reported at " + f.Written.In(loc).Format(TimeLayout)
	case f.Paused != nil:
		return StatePaused, f.Paused.reason(loc)
	case f.Collector.State == string(eslogger.StateNoFullDiskAccess):
		return StateDegraded, "eslogger has no Full Disk Access"
	case f.Collector.State != string(eslogger.StateRunning):
		return StateDegraded, "eslogger is " + f.Collector.State
	case !f.Collector.LastDropped.IsZero() && now.Sub(f.Collector.LastDropped) < DroppedFor:
		return StateDegraded, "macOS dropped events, the latest at " + f.Collector.LastDropped.In(loc).Format(TimeLayout)
	case f.Network != nil && f.Network.State == NetworkDegraded:
		return StateDegraded, "network: " + strings.Join(f.Network.Problems, "; ")
	}
	return StateRecording, ""
}

// reason says who paused recording, since when and until when.
func (p *Paused) reason(loc *time.Location) string {
	until := "until resumed"
	if !p.Until.IsZero() {
		until = "until " + p.Until.In(loc).Format(TimeLayout)
	}
	return fmt.Sprintf("by the %s (uid %d) since %s, %s", p.By, p.UID, p.Since.In(loc).Format(TimeLayout), until)
}
