// Package session keeps the running summary of each agent session and hands it out as session
// records: one when the session starts, a fresh one at most once a minute while it changes, and
// a last one when it ends.
package session

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/flows"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
)

const (
	// rewriteEvery is the least time between two records of one open session.
	rewriteEvery = time.Minute
	// activeGap is the longest gap between two events that still counts as the agent working.
	activeGap = time.Minute
)

// category says which of a session's file counts a kind of event adds its path to.
type category int

const (
	read category = iota + 1
	written
	deleted
)

var fileCategory = map[event.Kind]category{
	event.KindFileRead:   read,
	event.KindFileOpen:   read,
	event.KindFileWrite:  written,
	event.KindFileCreate: written,
	event.KindFileRename: written,
	event.KindFileChmod:  written,
	event.KindFileChown:  written,
	event.KindFileDelete: deleted,
}

// Tracker counts what each open session did. It is not safe for concurrent use.
type Tracker struct {
	maxPaths int
	sessions map[string]*state
}

// New returns a Tracker that counts at most maxPaths distinct paths per session and category.
// Past that, a new path is not counted, so a session that reads a huge tree cannot grow the
// tracker without bound.
func New(maxPaths int) *Tracker {
	return &Tracker{maxPaths: maxPaths, sessions: map[string]*state{}}
}

type state struct {
	agent     event.Agent
	started   time.Time
	ended     time.Time
	workspace string
	lastEvent time.Time
	active    time.Duration
	// live holds the PIDs of the session's running processes; processes counts every one seen.
	live      map[int]struct{}
	processes int
	paths     map[category]map[string]struct{}
	outside   map[string]struct{}
	events    event.LevelCounts
	worst     int
	// hosts holds the hosts the session connected to; flows the totals each flow last reported.
	hosts         map[string]struct{}
	flows         map[flowID]flowTotals
	netIn, netOut int64
	// cpu is the CPU time of the session's processes that exited.
	cpu time.Duration
	// model is the model now stamped on the session's events, nil until one is known. It is
	// replaced, never changed in place, so events already stamped keep theirs.
	model *event.Model
	// models lists every model the session used, in the order first seen.
	models []event.Model
	// changed is true when the session has something its last record lacks.
	changed bool
	// handedOut is when the last record was returned, zero before the first.
	handedOut time.Time
}

// Apply opens or closes a session as the process tree reports. A session opens at the agent's
// own start time when the tree knows it, and at the time given otherwise; it closes at the time
// given. Opening a session twice, or closing one that is not open, does nothing.
func (t *Tracker) Apply(c proctree.SessionChange, at time.Time) {
	if !c.Opened {
		if st := t.sessions[c.ID]; st != nil && st.ended.IsZero() {
			st.ended, st.changed = at, true
		}
		return
	}
	if t.sessions[c.ID] != nil {
		return
	}
	started := c.Start
	if started.IsZero() {
		started = at
	}
	t.sessions[c.ID] = &state{
		agent: c.Agent, started: started, changed: true,
		live: map[int]struct{}{c.AgentPID: {}}, processes: 1,
		paths:   map[category]map[string]struct{}{read: {}, written: {}, deleted: {}},
		outside: map[string]struct{}{},
		hosts:   map[string]struct{}{},
		flows:   map[flowID]flowTotals{},
	}
}

// Observe counts ev in the session sessionID. An event of a session that is not open is ignored.
func (t *Tracker) Observe(sessionID string, ev *event.Event) {
	st := t.sessions[sessionID]
	if st == nil || !st.ended.IsZero() {
		return
	}
	st.changed = true
	st.events.Add(ev.Level, 1)
	st.worst = max(st.worst, ev.Score)
	if ev.Kind != event.KindNetSend {
		// A net.send reports a flow's totals every minute while it stays open, so an idle agent
		// holding a connection would count as working.
		st.touch(ev.Time)
	}
	switch {
	case ev.Kind == event.KindProcExec || ev.Kind == event.KindProcFork:
		st.addProcess(ev.Proc.PID)
		if ev.Kind == event.KindProcExec && st.workspace == "" {
			st.workspace = ev.Proc.Cwd
		}
	case ev.Kind == event.KindProcExit:
		delete(st.live, ev.Proc.PID)
		if ev.Proc.Exit != nil {
			st.cpu += time.Duration(ev.Proc.Exit.CPUMS) * time.Millisecond
		}
	case ev.File != nil:
		st.addPath(fileCategory[ev.Kind], ev.File.Path, t.maxPaths)
	case ev.Net != nil:
		st.addNet(ev, t.maxPaths)
	}
}

// Follow keeps the session sessionID in step with ev without counting it, for an event that is not
// stored because recording is paused: it learns the workspace and which processes run.
func (t *Tracker) Follow(sessionID string, ev *event.Event) {
	st := t.sessions[sessionID]
	if st == nil || !st.ended.IsZero() {
		return
	}
	if ev.Kind == event.KindProcExit {
		delete(st.live, ev.Proc.PID)
	}
	if ev.Kind == event.KindProcExec || ev.Kind == event.KindProcFork {
		st.live[ev.Proc.PID] = struct{}{}
	}
	if ev.Kind == event.KindProcExec && st.workspace == "" {
		st.workspace, st.changed = ev.Proc.Cwd, true
	}
}

// WrittenIn reports whether the session id wrote, created, renamed to, or changed the mode or
// owner of path. It forgets nothing, but stops learning paths once the session has
// written as many as the tracker counts.
func (t *Tracker) WrittenIn(id, path string) bool {
	st := t.sessions[id]
	if st == nil {
		return false
	}
	_, written := st.paths[written][path]
	return written
}

// Workspace returns the workspace of the session id: empty when the session is not open, or its
// workspace is not known yet.
func (t *Tracker) Workspace(id string) string {
	if st := t.sessions[id]; st != nil {
		return st.workspace
	}
	return ""
}

// Due returns the records to write at now: the first of each new session, a fresh one for an open
// session that changed and was last written a minute ago or more, and the last of each session
// that ended. A session that ended is forgotten once its last record is returned. The records
// come ordered by start time, then ID.
func (t *Tracker) Due(now time.Time) []*event.SessionRecord {
	return t.collect(now, false)
}

// Flush returns a record for every session that changed since its last one, without waiting for
// the minute to pass. dashcamd calls it when it stops. The order is Due's.
func (t *Tracker) Flush(now time.Time) []*event.SessionRecord {
	return t.collect(now, true)
}

func (t *Tracker) collect(now time.Time, force bool) []*event.SessionRecord {
	var due []*event.SessionRecord
	for id, st := range t.sessions {
		ended := !st.ended.IsZero()
		if !st.changed || !force && !ended && !st.handedOut.IsZero() && now.Sub(st.handedOut) < rewriteEvery {
			continue
		}
		due = append(due, st.record(id, now))
		st.handedOut, st.changed = now, false
		if ended {
			delete(t.sessions, id)
		}
	}
	slices.SortFunc(due, func(a, b *event.SessionRecord) int {
		return cmp.Or(a.Started.Compare(b.Started), strings.Compare(a.ID, b.ID))
	})
	return due
}

// touch adds the gap since the last event to the active time, when it is shorter than activeGap.
func (st *state) touch(at time.Time) {
	if !at.After(st.lastEvent) {
		return
	}
	if gap := at.Sub(st.lastEvent); !st.lastEvent.IsZero() && gap < activeGap {
		st.active += gap
	}
	st.lastEvent = at
}

func (st *state) addProcess(pid int) {
	if _, running := st.live[pid]; !running {
		st.live[pid] = struct{}{}
		st.processes++
	}
}

// addPath counts path under cat, unless that category is full. A path outside the workspace is
// also counted once as outside, whichever category it came under.
func (st *state) addPath(cat category, path string, limit int) {
	set := st.paths[cat]
	if set == nil || path == "" {
		return
	}
	if _, seen := set[path]; !seen && len(set) < limit {
		set[path] = struct{}{}
	}
	if st.workspace == "" || path == st.workspace || strings.HasPrefix(path, st.workspace+"/") {
		return
	}
	if _, seen := st.outside[path]; !seen && len(st.outside) < limit {
		st.outside[path] = struct{}{}
	}
}

// flowID names one flow among a session's net.send events. It leaves out the PID: a flow
// moves to another process that holds its socket, as a forked child does when its parent exits.
type flowID struct {
	proto, remoteIP       string
	localPort, remotePort int
	started               time.Time
}

type flowTotals struct {
	in, out int64
	seen    time.Time
}

// staleFlow is how long after its last net.send a flow is taken to have closed: an open flow
// reports at least every flows.SummaryEvery.
const staleFlow = 2 * flows.SummaryEvery

// addNet counts the host of a net.connect, and adds what a net.send reports beyond the totals its
// flow reported before, since a flow's net.send events carry totals since it opened.
func (st *state) addNet(ev *event.Event, limit int) {
	n := ev.Net
	if ev.Kind == event.KindNetConnect {
		host := n.Host()
		if _, seen := st.hosts[host]; !seen && len(st.hosts) < limit {
			st.hosts[host] = struct{}{}
		}
	}
	if ev.Kind != event.KindNetSend {
		return
	}
	id := flowID{proto: n.Proto, remoteIP: n.RemoteIP, localPort: n.LocalPort, remotePort: n.RemotePort, started: n.Started}
	last, known := st.flows[id]
	st.netIn += max(0, n.BytesIn-last.in)
	st.netOut += max(0, n.BytesOut-last.out)
	if !known && len(st.flows) >= limit {
		st.forgetClosedFlows(ev.Time)
	}
	if known || len(st.flows) < limit {
		st.flows[id] = flowTotals{in: max(n.BytesIn, last.in), out: max(n.BytesOut, last.out), seen: ev.Time}
	}
}

func (st *state) forgetClosedFlows(now time.Time) {
	for id, f := range st.flows {
		if now.Sub(f.seen) >= staleFlow {
			delete(st.flows, id)
		}
	}
}

func (st *state) record(id string, now time.Time) *event.SessionRecord {
	end := now
	if !st.ended.IsZero() {
		end = st.ended
	}
	return &event.SessionRecord{
		RecordType: event.RecordTypeSession,
		ID:         id,
		Agent:      st.agent,
		Models:     slices.Clone(st.models),
		Workspace:  st.workspace,
		Started:    st.started,
		Ended:      st.ended,
		DurationS:  max(0, int64(end.Sub(st.started).Seconds())),
		ActiveS:    int64(st.active.Seconds()),
		Processes:  st.processes,
		Files: event.FileCounts{
			Read: len(st.paths[read]), Written: len(st.paths[written]), Deleted: len(st.paths[deleted]),
			OutsideWorkspace: len(st.outside),
		},
		Net:        event.NetTotals{Hosts: len(st.hosts), BytesOut: st.netOut, BytesIn: st.netIn},
		CPUS:       st.cpu.Seconds(),
		Events:     st.events,
		WorstScore: st.worst,
	}
}
