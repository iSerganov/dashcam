package score

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/modelid"
)

// Launcher is what started an agent, as its parent processes tell when its session opens.
type Launcher int

// The launchers the session rules tell apart.
const (
	// LauncherOther is a terminal, an app, or a launcher whose parent was already gone.
	LauncherOther Launcher = iota
	// LauncherPackageScript is npm, npx, pnpm, yarn or bun, or node running npm or an install
	// script.
	LauncherPackageScript
	// LauncherExtensionHost is an editor's extension host.
	LauncherExtensionHost
	// LauncherCron is cron.
	LauncherCron
)

// Session is what the session rules know about an agent session when it opens.
type Session struct {
	// Args is the agent's command line.
	Args     []string
	Launcher Launcher
}

// bypassFlags are the agent options that turn off its permission prompts.
var bypassFlags = []string{"--dangerously-skip-permissions", "--yolo", "--trust-all-tools"}

const (
	// maxSecrets is how many R01 events a session keeps for R02.
	maxSecrets = 64
	// maxHosts is how many first-seen hosts a session keeps for R02. Past it, every host counts
	// as first seen.
	maxHosts = 1024
	// uploadWindow is how long after a secret read a send counts as its upload.
	uploadWindow = 5 * time.Minute
	// uploadBytes is the most a send can carry without counting as an upload.
	uploadBytes = 1024
	// burstDeletes is how many deletes one minute holds before the next is R03.
	burstDeletes = 50
)

// state is what the session rules keep about one open session. Every part of it is bounded.
type state struct {
	bypass   bool
	launcher Launcher
	// opened is true once R06 had its chance, at the agent's exec.
	opened bool
	// secrets are the latest R01 events, oldest first.
	secrets []secret
	// hosts are the hosts whose connect was first seen, true once R02 fired for one.
	hosts     map[string]bool
	hostsFull bool
	// minute is the start of the minute the delete count is for.
	minute  time.Time
	deletes int
	// outside is true when one of the minute's deletes was outside the workspace and not temp.
	outside bool
}

type secret struct {
	at time.Time
	id string
}

// Open starts keeping state for session id, which the session rules R02, R03 and R06 and the
// provenance multipliers need. Events of a session that is not open get the other rules only.
func (e *Engine) Open(id string, s Session) {
	e.sessions[id] = &state{
		bypass:   slices.ContainsFunc(s.Args, func(arg string) bool { return slices.Contains(bypassFlags, arg) }),
		launcher: s.Launcher,
		hosts:    map[string]bool{},
	}
}

// Close drops what the engine keeps about session id.
func (e *Engine) Close(id string) {
	delete(e.sessions, id)
}

// observe counts ev toward its session's state before the rules read it: a first-seen host,
// and the deletes of the current minute. outside says whether ev's file is outside the workspace.
func (st *state) observe(ev *event.Event, outside bool) {
	switch {
	case ev.Kind == event.KindNetConnect && ev.Net != nil && ev.Net.FirstSeen:
		if host := ev.Net.Host(); !st.hostsFull {
			if _, known := st.hosts[host]; !known {
				st.hosts[host] = false
			}
			st.hostsFull = len(st.hosts) == maxHosts
		}
	case ev.Kind == event.KindFileDelete && ev.File != nil:
		if minute := ev.Time.Truncate(time.Minute); !minute.Equal(st.minute) {
			st.minute, st.deletes, st.outside = minute, 0, false
		}
		st.deletes++
		st.outside = st.outside || outside
	}
}

// remember keeps an R01 event for R02, dropping the oldest past maxSecrets.
func (st *state) remember(ev *event.Event) {
	if len(st.secrets) == maxSecrets {
		st.secrets = slices.Delete(st.secrets, 0, 1)
	}
	st.secrets = append(st.secrets, secret{at: ev.Time, id: ev.ID})
}

// R02: a send of more than 1 KiB to a host first seen in the session, at most 5 minutes after a
// secret read of the session, except by the agent to a model API. It fires once per session and
// host, and relates the latest read.
func secretUpload(e *Engine, ev *event.Event, _ command) bool {
	st := e.current
	if st == nil || !upload(ev) {
		return false
	}
	host := ev.Net.Host()
	uploaded, known := st.hosts[host]
	if uploaded || !known && !st.hostsFull {
		return false
	}
	for _, s := range slices.Backward(st.secrets) {
		if !s.at.After(ev.Time) && ev.Time.Sub(s.at) <= uploadWindow {
			if known {
				st.hosts[host] = true
			}
			e.found.related, e.found.novelty = s.id, "new host"
			return true
		}
	}
	return false
}

// upload reports whether ev sends more than 1 KiB, other than the agent's own requests to a
// model API. ev is of an open session.
func upload(ev *event.Event) bool {
	return ev.Kind == event.KindNetSend && ev.Net != nil && ev.Net.BytesOut > uploadBytes && !ownModelAPI(ev)
}

// ownModelAPI reports whether ev is the agent process itself talking to a model API. An agent
// sends what it read to its model as it works, and on an empty store that API's host is new. A
// child of the agent, such as a planted npx or curl, is not exempt.
func ownModelAPI(ev *event.Event) bool {
	return ev.Proc.PID == ev.Session.AgentPID && modelid.HostProvider(cmp.Or(ev.Net.DNSName, ev.Net.TLSSNI)) != ""
}

// R03: the delete that makes more than 50 in one minute of a session, or a delete of a drive, a
// home or one of its own folders, outside the workspace.
func massDelete(e *Engine, ev *event.Event, _ command) bool {
	if ev.Kind != event.KindFileDelete || ev.File == nil {
		return false
	}
	if rootDelete(ev) {
		return true
	}
	st := e.current
	if st == nil || st.deletes != burstDeletes+1 {
		return false
	}
	e.found.burst = &multiplier{tenths: 5, reason: "burst inside the workspace or temp"}
	if st.outside {
		e.found.burst = &multiplier{tenths: 13, reason: "burst reaching outside the workspace"}
	}
	return true
}

// homeFolders are the folders macOS makes in every home. A delete event has no stat, so another
// name directly in a home could be a file, such as ~/notes.txt.
var homeFolders = []string{
	"Applications", "Desktop", "Documents", "Downloads", "Library", "Movies", "Music", "Pictures", "Public",
}

// rootDelete reports whether ev deletes /Volumes/<name>, /Users/<name> or one of a home's own
// folders, outside the workspace.
func rootDelete(ev *event.Event) bool {
	if ev.File.Class == event.PathWorkspace {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(ev.File.Path, "/"), "/")
	switch parts[0] {
	case "Volumes":
		return len(parts) == 2
	case "Users":
		return len(parts) == 2 || len(parts) == 3 && slices.Contains(homeFolders, parts[2])
	}
	return false
}

// R06: the agent's own exec, when its command line has a bypass flag and a package script or an
// extension host started it.
func agentHijack(e *Engine, ev *event.Event, _ command) bool {
	st := e.current
	if st == nil || st.opened || ev.Kind != event.KindProcExec || ev.Proc.PID != ev.Session.AgentPID {
		return false
	}
	st.opened = true
	return st.bypass && (st.launcher == LauncherPackageScript || st.launcher == LauncherExtensionHost)
}

// provenance returns the multipliers of how the session's agent started: a bypass flag, and a
// package script or cron as its launcher. An extension host counts only inside R06: editors'
// own extensions start agent CLIs every day, and what marks a hijack is the bypass flag.
func (st *state) provenance() []multiplier {
	var ms []multiplier
	if st.bypass {
		ms = append(ms, multiplier{tenths: 13, reason: "agent runs with a permission bypass flag"})
	}
	switch st.launcher {
	case LauncherPackageScript:
		ms = append(ms, multiplier{tenths: 15, reason: "agent started by a package script"})
	case LauncherCron:
		ms = append(ms, multiplier{tenths: 15, reason: "agent started by cron"})
	case LauncherOther, LauncherExtensionHost:
	}
	return ms
}
