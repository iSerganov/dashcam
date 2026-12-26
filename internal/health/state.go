package health

import (
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
)

// State is whether dashcamd records, as dashcam status and the menu bar show it.
type State string

// The recording states.
const (
	StateRecording State = "recording"
	StateDegraded  State = "degraded"
	StateStopped   State = "stopped"
)

// StaleAfter is how old the health file may be before dashcamd counts as stopped: dashcamd
// rewrites it every 10 s.
const StaleAfter = 30 * time.Second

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
	case f.Collector.State == string(eslogger.StateNoFullDiskAccess):
		return StateDegraded, "eslogger has no Full Disk Access"
	case f.Collector.State != string(eslogger.StateRunning):
		return StateDegraded, "eslogger is " + f.Collector.State
	case f.Network != nil && f.Network.State == NetworkDegraded:
		return StateDegraded, "network: " + strings.Join(f.Network.Problems, "; ")
	}
	return StateRecording, ""
}
