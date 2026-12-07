package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/termcolor"
)

// staleAfter is how old the health file may be before dashcamd counts as stopped: dashcamd
// rewrites it every 10 s.
const staleAfter = 30 * time.Second

// The recording states status reports.
const (
	stateRecording = "recording"
	stateDegraded  = "degraded"
	stateStopped   = "stopped"
)

// stateColor is the colour of each recording state in a terminal.
var stateColor = map[string]string{
	stateRecording: termcolor.Green,
	stateDegraded:  termcolor.Orange,
	stateStopped:   termcolor.Red,
}

// recordingView is whether dashcamd records into the store, as status prints it in JSON.
type recordingView struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Dashcamd is the health file dashcamd last wrote, nil when there is none.
	Dashcamd *health.File `json:"dashcamd"`
}

func (a *app) recording() recordingView {
	f, err := health.Read(a.dataDir)
	if errors.Is(err, health.ErrNoFile) {
		return recordingView{State: stateStopped, Reason: "dashcamd has not run on this store"}
	}
	if err != nil {
		return recordingView{State: stateStopped, Reason: "dashcamd's health file is unreadable: " + err.Error()}
	}
	v := recordingView{State: stateRecording, Dashcamd: &f}
	switch {
	case !f.Stopped.IsZero():
		v.State, v.Reason = stateStopped, "dashcamd stopped at "+f.Stopped.In(a.loc).Format(fullTime)
	case a.now().Sub(f.Written) > staleAfter:
		v.State, v.Reason = stateStopped, "dashcamd last reported at "+f.Written.In(a.loc).Format(fullTime)
	case f.Collector.State == string(eslogger.StateNoFullDiskAccess):
		v.State, v.Reason = stateDegraded, "eslogger has no Full Disk Access"
	case f.Collector.State != string(eslogger.StateRunning):
		v.State, v.Reason = stateDegraded, "eslogger is "+f.Collector.State
	case f.Network != nil && f.Network.State == health.NetworkDegraded:
		v.State, v.Reason = stateDegraded, "network: "+strings.Join(f.Network.Problems, "; ")
	}
	return v
}

func (a *app) recordingFields(v recordingView) []field {
	state := termcolor.Paint(v.State, stateColor[v.State], a.color)
	if v.Reason != "" {
		state += ": " + v.Reason
	}
	fields := []field{{"Recording", []string{state}}}
	f := v.Dashcamd
	if f == nil {
		return fields
	}
	c := f.Collector
	fields = append(fields,
		field{"dashcamd", []string{fmt.Sprintf("pid %d, started %s", f.PID, f.Started.In(a.loc).Format(fullTime))}},
		field{"eslogger", []string{fmt.Sprintf("%.1f events/s, %s events, %s decode errors, %s dropped by macOS, restarts: %s",
			c.EventsPerSec, thousands64(c.Events), thousands64(c.DecodeErrors), thousands64(c.Dropped), thousands64(c.Restarts))}},
		field{"Agent filter", []string{fmt.Sprintf("kept %s, dropped %s, tracking %d processes",
			thousands64(f.Filter.Kept), thousands64(f.Filter.Dropped), f.Filter.Tracked)}},
	)
	if n := f.Network; n != nil {
		fields = append(fields, field{"Network", []string{networkLine(n)}})
	}
	if len(c.Missing) > 0 {
		fields = append(fields, field{"Not on this macOS", []string{strings.Join(c.Missing, ", ")}})
	}
	return fields
}

// networkLine sums up network recording: off, or the flows followed and the parts running.
func networkLine(n *health.Network) string {
	if n.State == health.NetworkOff {
		return "off"
	}
	return fmt.Sprintf("%s: %d flows open, %s connects, %s over the cap, %s untracked, nettop restarts: %d, DNS on %d interfaces, %s names",
		n.State, n.Flows, thousands64(n.Connects), thousands64(n.Dropped), thousands64(n.Untracked),
		n.NettopRestarts, n.DNSInterfaces, thousands(n.Names))
}

// storeRetention is the retention dashcamd applies, from its health file, or the default when
// dashcamd has not reported one.
func (a *app) storeRetention() store.Retention {
	if f, err := health.Read(a.dataDir); err == nil && f.Retention.MaxAgeSeconds > 0 && f.Retention.MaxBytes > 0 {
		return f.Retention.Store()
	}
	return a.retention
}

func thousands64(n int64) string {
	return thousands(int(n))
}
