// Package proctree follows the process trees of AI coding agents, so that dashcamd stores only the
// events that come from them, and says which session each one belongs to.
package proctree

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/agentid"
)

// maxLineage is the most entries a lineage holds. A longer chain ends in "…".
const maxLineage = 16

// startTolerance is how far apart two start times of one process can be. eslogger and the
// kernel's process table both report microseconds; a reused PID starts seconds later at least.
const startTolerance = time.Second

// Proc is one running process, as listed when the tree is seeded.
type Proc struct {
	PID  int
	PPID int
	// Name is the process's command name, which macOS cuts at 16 characters.
	Name string
	// Exe is the path the process was started from, empty when the kernel would not show it.
	Exe string
	// Args holds at most the first two arguments, empty when the kernel would not show them.
	Args  []string
	Start time.Time
}

// Counts reports the events the tree kept and dropped, and the processes it tracks now.
type Counts struct {
	Kept    int64
	Dropped int64
	Tracked int
}

// Attribution says which session a kept event belongs to.
type Attribution struct {
	SessionID string
	Agent     event.Agent
	// AgentPID is the PID of the agent process that opened the session.
	AgentPID int
	// Lineage is the process and its ancestors up to the agent, as "name pid", nearest first. It
	// ends in "…" when the chain was longer than maxLineage.
	Lineage []string
}

// SessionChange says that a session opened or closed, with no event to carry the news: a seeded
// agent opened it, or the last process of it was forgotten.
type SessionChange struct {
	ID       string
	Agent    event.Agent
	AgentPID int
	// Opened is false when the session closed.
	Opened bool
	// Start is when the agent process was created, set when the session opened; zero when
	// eslogger or the process table gave none.
	Start time.Time
}

type session struct {
	id       string
	agent    event.Agent
	agentPID int
	// live is how many tracked processes belong to the session. It closes at 0.
	live int
}

type member struct {
	// name is the base name of the process's executable, for lineage.
	name string
	// since is when the tree started tracking it, used when its own start time is unknown.
	since time.Time
	// start is when the process was created, zero when unknown.
	start time.Time
	// up lists its ancestors, nearest first, as they were when it was created.
	up   []string
	sess *session
}

// Tree tracks the processes that are agents or descend from one. It is not safe for concurrent
// use.
type Tree struct {
	detector *agentid.Detector
	newID    func(time.Time) string
	members  map[int]*member
	changes  []SessionChange
	kept     int64
	dropped  int64
}

// Option changes how a Tree is made.
type Option func(*Tree)

// WithSessionIDs sets how a session ID is made from the time the session opened. The default is
// "s_" and a ULID.
func WithSessionIDs(newID func(time.Time) string) Option {
	return func(t *Tree) { t.newID = newID }
}

// New returns an empty tree that treats a process as an agent when agentid recognizes it, or when
// its executable, script or first argument has one of the extra command names.
func New(extraAgents []string, opts ...Option) *Tree {
	t := &Tree{detector: agentid.New(extraAgents), newID: ulidSessionID, members: map[int]*member{}}
	for _, opt := range opts {
		opt(t)
	}
	return t
}

func ulidSessionID(at time.Time) string {
	id, err := ulid.New(ulid.Timestamp(at), ulid.DefaultEntropy())
	if err != nil {
		id = ulid.Make()
	}
	return "s_" + id.String()
}

// Seed tracks the running agents and every running descendant of them or of a process already
// tracked, and forgets the tracked processes that are no longer running. A running process is an
// agent when agentid recognizes its executable, its name, its first argument or an absolute second
// argument; the second argument is the script of an interpreter, as in
// "node /opt/homebrew/bin/codex". The kernel's process table has no code signature, so a seeded
// agent is found by name only. An agent running under another agent joins its session.
// A tracked PID now held by a process that started after it was tracked is a reused PID, and is
// forgotten too. A session opened or closed by the seed is reported by Changes.
//
// Seed forgets any process that Keep tracks after running was listed, so list running on the
// goroutine that calls Keep, right before Seed.
func (t *Tree) Seed(running []Proc) {
	old := t.members
	t.members = make(map[int]*member, len(old))
	for _, m := range old {
		m.sess.live = 0
	}
	table := procTable{byPID: make(map[int]*Proc, len(running)), children: map[int][]int{}}
	agents := map[int]event.Agent{}
	var found, queue []int
	for i := range running {
		p := &running[i]
		table.byPID[p.PID] = p
		table.children[p.PPID] = append(table.children[p.PPID], p.PID)
		if m := old[p.PID]; m != nil && m.heldBy(p.Start) {
			t.members[p.PID] = m
			m.sess.live++
			queue = append(queue, p.PID)
		} else if agent, ok := t.detector.Identify(&event.Proc{PID: p.PID, PPID: p.PPID, Exe: exeOf(p), Args: p.Args}, seedScript(p)); ok {
			agents[p.PID] = agent
			found = append(found, p.PID)
		}
	}
	t.grow(queue, &table)
	pendingAgent := func(pid int) bool {
		_, isAgent := agents[pid]
		return isAgent && t.members[pid] == nil
	}
	for _, pid := range found {
		if t.members[pid] == nil && !table.hasAncestorIn(pid, pendingAgent) {
			p := table.byPID[pid]
			t.members[pid] = t.open(pid, name(exeOf(p)), agents[pid], p.Start, p.Start)
			t.grow([]int{pid}, &table)
		}
	}
	closed := map[*session]bool{}
	for _, m := range old {
		if !closed[m.sess] {
			closed[m.sess] = true
			t.closeIfEmpty(m.sess)
		}
	}
}

// procTable is the running processes by PID and the PIDs of each one's children.
type procTable struct {
	byPID    map[int]*Proc
	children map[int][]int
}

// hasAncestorIn reports whether an ancestor of pid satisfies match. The walk stops after as many
// steps as there are processes, so a loop in the table cannot hold it.
func (pt *procTable) hasAncestorIn(pid int, match func(pid int) bool) bool {
	for range len(pt.byPID) {
		p := pt.byPID[pid]
		if p == nil || p.PPID == pid {
			return false
		}
		pid = p.PPID
		if match(pid) {
			return true
		}
	}
	return false
}

// Keep applies the change rec makes to the tree, and reports whether rec comes from a tracked
// process, with the session it belongs to. The exec that starts an agent, the fork of a tracked
// parent and the exit of a tracked process are all kept. So is an exec whose parent is tracked,
// since posix_spawn reports an exec with no fork before it.
//
// A process that started an agent inside another agent's tree stays in that tree's session.
// A tracked PID whose process started at another time than the tracked one is a reused PID, and
// is forgotten.
func (t *Tree) Keep(rec *eslogger.Record) (Attribution, bool) {
	p := &rec.Event.Proc
	m := t.members[p.PID]
	if m != nil && !m.heldBy(rec.Start) {
		t.forget(p.PID)
		m = nil
	}
	if rec.Event.Kind == event.KindProcExec {
		m = t.onExec(rec, m)
	}
	if rec.Event.Kind == event.KindProcFork {
		m = t.onFork(rec)
	}
	if m == nil {
		t.dropped++
		return Attribution{}, false
	}
	t.kept++
	attribution := m.attribution(p.PID)
	if rec.Event.Kind == event.KindProcExit {
		t.forget(p.PID)
	}
	return attribution, true
}

// Lookup returns the attribution of the tracked process pid, created at start, and false when
// the tree does not track it or tracks another process under that PID. It changes nothing, so the
// network poller can ask about the processes it saw.
func (t *Tree) Lookup(pid int, start time.Time) (Attribution, bool) {
	m := t.members[pid]
	if m == nil || !m.heldBy(start) {
		return Attribution{}, false
	}
	return m.attribution(pid), true
}

// PIDs returns the PIDs of the tracked processes, in ascending order.
func (t *Tree) PIDs() []int {
	return slices.Sorted(maps.Keys(t.members))
}

// Changes returns the sessions opened and closed since the last call, in order, and forgets them.
func (t *Tree) Changes() []SessionChange {
	changes := t.changes
	t.changes = nil
	return changes
}

// Counts returns the tree's counts so far.
func (t *Tree) Counts() Counts {
	return Counts{Kept: t.kept, Dropped: t.dropped, Tracked: len(t.members)}
}

// grow tracks every running descendant of the tracked processes in queue, in the session of the
// process it descends from.
func (t *Tree) grow(queue []int, table *procTable) {
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		parent := t.members[pid]
		for _, childPID := range table.children[pid] {
			if _, tracked := t.members[childPID]; !tracked {
				c := table.byPID[childPID]
				t.members[childPID] = t.join(parent, pid, name(exeOf(c)), c.Start, c.Start)
				queue = append(queue, childPID)
			}
		}
	}
}

// onExec returns the member an exec belongs to: the process itself when it is tracked, a child of
// a tracked parent, or the root of a new session when it starts an agent; nil otherwise.
func (t *Tree) onExec(rec *eslogger.Record, m *member) *member {
	p, at := &rec.Event.Proc, rec.Event.Time
	switch parent := t.members[p.PPID]; {
	case m != nil:
		m.name = name(p.Exe)
		return m
	case parent != nil:
		m = t.join(parent, p.PPID, name(p.Exe), at, rec.Start)
	default:
		agent, ok := t.detector.Identify(p, rec.Script)
		if !ok {
			return nil
		}
		m = t.open(p.PID, name(p.Exe), agent, at, rec.Start)
	}
	t.members[p.PID] = m
	return m
}

// onFork returns the child a fork made when its parent is tracked, and nil otherwise. A tracked
// PID the fork reuses is forgotten first.
func (t *Tree) onFork(rec *eslogger.Record) *member {
	p := &rec.Event.Proc
	t.forget(p.PID)
	parent := t.members[p.PPID]
	if parent == nil {
		return nil
	}
	m := t.join(parent, p.PPID, name(p.Exe), rec.Event.Time, rec.Start)
	t.members[p.PID] = m
	return m
}

// open starts a session with the agent process pid as its root.
func (t *Tree) open(pid int, procName string, agent event.Agent, at, start time.Time) *member {
	s := &session{id: t.newID(at), agent: agent, agentPID: pid, live: 1}
	t.changes = append(t.changes, SessionChange{ID: s.id, Agent: agent, AgentPID: pid, Opened: true, Start: start})
	return &member{name: procName, since: at, start: start, sess: s}
}

// join makes a new member of parent's session, whose PID is parentPID.
func (t *Tree) join(parent *member, parentPID int, procName string, at, start time.Time) *member {
	parent.sess.live++
	return &member{name: procName, since: at, start: start, sess: parent.sess, up: parent.childUp(parentPID)}
}

// forget stops tracking pid, and closes its session when it was the last process in it.
func (t *Tree) forget(pid int) {
	m := t.members[pid]
	if m == nil {
		return
	}
	delete(t.members, pid)
	m.sess.live--
	t.closeIfEmpty(m.sess)
}

func (t *Tree) closeIfEmpty(s *session) {
	if s.live <= 0 {
		t.changes = append(t.changes, SessionChange{ID: s.id, Agent: s.agent, AgentPID: s.agentPID})
	}
}

// heldBy reports whether a process created at start is the one m tracks. An unknown start counts
// as the same process.
func (m *member) heldBy(start time.Time) bool {
	switch {
	case start.IsZero():
		return true
	case !m.start.IsZero():
		return start.Sub(m.start).Abs() < startTolerance
	default:
		return !start.After(m.since)
	}
}

func (m *member) attribution(pid int) Attribution {
	return Attribution{
		SessionID: m.sess.id, Agent: m.sess.agent, AgentPID: m.sess.agentPID,
		Lineage: append([]string{entry(m.name, pid)}, m.up...),
	}
}

// childUp returns the ancestors of a child of m, whose PID is pid: m first, then m's own.
func (m *member) childUp(pid int) []string {
	up := make([]string, 0, min(len(m.up)+1, maxLineage-1))
	up = append(up, entry(m.name, pid))
	up = append(up, m.up...)
	if len(up) > maxLineage-1 {
		up = append(up[:maxLineage-2], "…")
	}
	return up
}

func entry(procName string, pid int) string {
	return fmt.Sprintf("%s %d", procName, pid)
}

func name(exe string) string {
	if exe == "" {
		return "?"
	}
	return filepath.Base(exe)
}

// exeOf returns the path p was started from, or its command name when the path is unknown.
func exeOf(p *Proc) string {
	if p.Exe != "" {
		return p.Exe
	}
	return p.Name
}

func seedScript(p *Proc) string {
	if script := arg(p.Args, 1); filepath.IsAbs(script) {
		return script
	}
	return ""
}

func arg(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}
