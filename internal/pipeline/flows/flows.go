// Package flows follows the sockets of agent processes from one poll to the next and turns them
// into network events: a net.connect when a flow is first seen, and a net.send with its byte
// totals and duration when it closes, and every minute while it stays open. It does no I/O and
// has no clock of its own: the caller gives it each poll and the time.
package flows

import (
	"net/netip"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

// Limits of the tracker.
const (
	// Source is the event source of every flow event.
	Source = "darwin.libproc"
	// MinReported is the shortest flow that gets a net.send when it carries no bytes: the
	// roadmap records connections of this length and longer.
	MinReported = time.Second
	// SummaryEvery is how often an open flow gets a net.send with its totals so far.
	SummaryEvery = time.Minute
	// ConnectsPerMinute is the most net.connect events one process gets in a minute. The rest are
	// returned as dropped, to be counted in the minute's summary record.
	ConnectsPerMinute = 200
	maxFlows          = 10_000
	maxHosts          = 100_000
)

// Socket is one socket of a process, as the socket reader reports it.
type Socket struct {
	Proto  string
	Local  netip.AddrPort
	Remote netip.AddrPort
	// State is the TCP state, such as "ESTABLISHED"; anything for UDP.
	State string
}

// Process is a process and its sockets at one poll.
type Process struct {
	PID int
	// Start is when the process was created, zero when unknown. A start that differs from the
	// last poll's is a new process that reuses the PID.
	Start   time.Time
	Sockets []Socket
}

// Bytes is the byte count of one TCP flow, as the byte counter reports it.
type Bytes struct {
	Proto         string
	Local, Remote netip.AddrPort
	In, Out       int64
}

// Names are the host names known for an address.
type Names struct {
	DNS, SNI string
}

// Resolver names the host behind an address, from DNS answers and TLS server names.
type Resolver interface {
	Resolve(addr netip.Addr) Names
}

// Result is what one poll produced.
type Result struct {
	// Events are the flow events to store, in order.
	Events []*event.Event
	// Dropped are the net.connect events left out because their process was over its cap. They
	// are returned so the caller can count them; their flows are still followed.
	Dropped []*event.Event
}

type flowKey struct {
	proto         string
	local, remote netip.AddrPort
}

type flow struct {
	pid                    int
	started, last, summary time.Time
	names                  Names
	in, out                int64
}

type listenKey struct {
	pid   int
	proto string
	port  uint16
}

type capKey struct {
	pid    int
	minute time.Time
}

// Tracker follows flows across polls. It is not safe for concurrent use.
type Tracker struct {
	resolver  Resolver
	flows     map[flowKey]*flow
	listeners map[listenKey]bool
	starts    map[int]time.Time
	counts    map[capKey]int
	hosts     map[string]struct{}
}

// Option changes how a Tracker is made.
type Option func(*Tracker)

// WithResolver sets how hosts are named. By default none is.
func WithResolver(r Resolver) Option {
	return func(t *Tracker) { t.resolver = r }
}

// WithKnownHosts sets the hosts contacted before, so that they are not reported as first seen.
func WithKnownHosts(hosts []string) Option {
	return func(t *Tracker) {
		for _, h := range hosts {
			t.addHost(h)
		}
	}
}

// New returns a Tracker with no flows.
func New(opts ...Option) *Tracker {
	t := &Tracker{
		flows: map[flowKey]*flow{}, listeners: map[listenKey]bool{}, starts: map[int]time.Time{},
		counts: map[capKey]int{}, hosts: map[string]struct{}{},
	}
	for _, opt := range opts {
		opt(t)
	}
	return t
}

// SetBytes records the latest byte counts of TCP flows. A count only grows, so a flow whose
// counter restarted keeps its larger total. Counts of flows that are not followed are ignored.
func (t *Tracker) SetBytes(counts []Bytes) {
	for _, c := range counts {
		if f := t.flows[flowKey{c.Proto, c.Local, c.Remote}]; f != nil {
			f.in, f.out = max(f.in, c.In), max(f.out, c.Out)
		}
	}
}

// Flows returns how many flows the tracker follows.
func (t *Tracker) Flows() int {
	return len(t.flows)
}

// Poll takes the sockets of the processes at now and returns the events they cause. A process
// absent from procs is taken to have exited, so every flow it held closes.
func (t *Tracker) Poll(now time.Time, procs []Process) Result {
	var res Result
	owners, listening := t.index(procs)
	t.closeGone(now, procs, owners, &res)
	t.pruneCounts(now)
	for _, p := range procs {
		for _, s := range p.Sockets {
			t.observe(now, p.PID, s, &res)
		}
	}
	t.forgetListeners(listening)
	t.summarize(now, &res)
	return res
}

// index returns the process that holds each connected socket, the first in procs when several
// share one, and the listeners that exist.
func (t *Tracker) index(procs []Process) (map[flowKey]int, map[listenKey]bool) {
	owners := map[flowKey]int{}
	listening := map[listenKey]bool{}
	for _, p := range procs {
		for _, s := range p.Sockets {
			switch {
			case isListener(s):
				listening[listenKey{p.PID, s.Proto, s.Local.Port()}] = true
			case s.Remote.Port() != 0 && !closing(s):
				if _, taken := owners[flowKey{s.Proto, s.Local, s.Remote}]; !taken {
					owners[flowKey{s.Proto, s.Local, s.Remote}] = p.PID
				}
			}
		}
	}
	return owners, listening
}

// closeGone closes the flows whose socket is no longer held, or whose process exited or was
// replaced by a new one with the same PID. A socket shared with another process, as a forked child
// shares its parent's, stays open and moves to that process.
func (t *Tracker) closeGone(now time.Time, procs []Process, owners map[flowKey]int, res *Result) {
	valid := t.validPIDs(procs)
	for k, f := range t.flows {
		pid, held := owners[k]
		switch {
		case held && valid[f.pid]:
			f.last = now
		case held && valid[pid]:
			f.pid, f.last = pid, now
		default:
			t.closeFlow(now, k, f, res)
		}
	}
}

// validPIDs returns the PIDs in procs that still belong to the process they were. It also keeps
// the start time of each process, for the next poll, and forgets those of processes that left.
func (t *Tracker) validPIDs(procs []Process) map[int]bool {
	valid := make(map[int]bool, len(procs))
	seen := make(map[int]bool, len(procs))
	for _, p := range procs {
		old := t.starts[p.PID]
		valid[p.PID] = p.Start.IsZero() || old.IsZero() || p.Start.Equal(old)
		seen[p.PID] = true
		if !p.Start.IsZero() {
			t.starts[p.PID] = p.Start
		}
	}
	for pid := range t.starts {
		if !seen[pid] {
			delete(t.starts, pid)
		}
	}
	return valid
}

func (t *Tracker) closeFlow(now time.Time, k flowKey, f *flow, res *Result) {
	delete(t.flows, k)
	if f.last.Sub(f.started) >= MinReported || f.in+f.out > 0 {
		res.Events = append(res.Events, t.sendEvent(now, k, f))
	}
}

func (t *Tracker) observe(now time.Time, pid int, s Socket, res *Result) {
	switch {
	case isListener(s):
		t.observeListener(now, pid, s, res)
	case s.Remote.Port() != 0 && !closing(s):
		t.observeFlow(now, pid, s, res)
	}
}

func (t *Tracker) observeListener(now time.Time, pid int, s Socket, res *Result) {
	k := listenKey{pid, s.Proto, s.Local.Port()}
	if t.listeners[k] {
		return
	}
	t.listeners[k] = true
	res.Events = append(res.Events, &event.Event{
		RecordType: event.RecordTypeEvent, Time: now, Source: Source, Kind: event.KindNetListen,
		Proc: event.Proc{PID: pid}, Net: &event.Net{Proto: s.Proto, LocalPort: int(s.Local.Port())},
	})
}

func (t *Tracker) forgetListeners(listening map[listenKey]bool) {
	for k := range t.listeners {
		if !listening[k] {
			delete(t.listeners, k)
		}
	}
}

func (t *Tracker) observeFlow(now time.Time, pid int, s Socket, res *Result) {
	k := flowKey{s.Proto, s.Local, s.Remote}
	if t.flows[k] != nil || len(t.flows) >= maxFlows {
		return
	}
	f := &flow{pid: pid, started: now, last: now, summary: now, names: t.names(s.Remote.Addr())}
	t.flows[k] = f
	ev := &event.Event{
		RecordType: event.RecordTypeEvent, Time: now, Source: Source, Kind: event.KindNetConnect,
		Proc: event.Proc{PID: pid}, Net: t.netOf(k, f),
	}
	ev.Net.Started, ev.Net.FirstSeen = now, t.firstSeen(f.names, s.Remote.Addr())
	ck := capKey{pid, now.Truncate(time.Minute)}
	if t.counts[ck] >= ConnectsPerMinute {
		res.Dropped = append(res.Dropped, ev)
		return
	}
	t.counts[ck]++
	res.Events = append(res.Events, ev)
}

// summarize writes the totals so far of every flow that has been open for SummaryEvery since its
// last summary.
func (t *Tracker) summarize(now time.Time, res *Result) {
	for k, f := range t.flows {
		if now.Sub(f.summary) >= SummaryEvery {
			f.summary = now
			res.Events = append(res.Events, t.sendEvent(now, k, f))
		}
	}
}

func (t *Tracker) sendEvent(now time.Time, k flowKey, f *flow) *event.Event {
	if f.names == (Names{}) {
		f.names = t.names(k.remote.Addr())
	}
	n := t.netOf(k, f)
	n.BytesIn, n.BytesOut, n.BytesPartial = f.in, f.out, true
	n.Started, n.DurationMS = f.started, f.last.Sub(f.started).Milliseconds()
	return &event.Event{
		RecordType: event.RecordTypeEvent, Time: now, Source: Source, Kind: event.KindNetSend,
		Proc: event.Proc{PID: f.pid}, Net: n,
	}
}

func (t *Tracker) netOf(k flowKey, f *flow) *event.Net {
	return &event.Net{
		Proto: k.proto, RemoteIP: k.remote.Addr().String(), RemotePort: int(k.remote.Port()),
		DNSName: f.names.DNS, TLSSNI: f.names.SNI,
	}
}

func (t *Tracker) names(addr netip.Addr) Names {
	if t.resolver == nil {
		return Names{}
	}
	return t.resolver.Resolve(addr)
}

// firstSeen reports whether the host behind a flow was never contacted before, and remembers it.
// The host is named by its DNS name, else its server name, else its address.
func (t *Tracker) firstSeen(n Names, addr netip.Addr) bool {
	host := n.DNS
	if host == "" {
		host = n.SNI
	}
	if host == "" {
		host = addr.String()
	}
	if _, known := t.hosts[host]; known {
		return false
	}
	t.addHost(host)
	return true
}

// addHost remembers host, unless the set is full: then a new host is reported as first seen
// every time, which is wrong in the safe direction.
func (t *Tracker) addHost(host string) {
	if len(t.hosts) < maxHosts {
		t.hosts[host] = struct{}{}
	}
}

// pruneCounts forgets the cap counts of minutes before now's.
func (t *Tracker) pruneCounts(now time.Time) {
	minute := now.Truncate(time.Minute)
	for k := range t.counts {
		if k.minute.Before(minute) {
			delete(t.counts, k)
		}
	}
}

func isListener(s Socket) bool {
	return s.Proto == "tcp" && s.State == "LISTEN"
}

// closing reports whether a TCP socket is already shut down, though its socket still exists.
func closing(s Socket) bool {
	return s.Proto == "tcp" && (s.State == "CLOSED" || s.State == "TIME_WAIT")
}
