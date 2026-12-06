// Package flows follows the sockets of agent processes from one poll to the next and turns them
// into network events: a net.connect when a flow is first seen, and a net.send with its byte
// totals and duration when it closes, and every minute while it stays open. The totals of a
// net.send are cumulative since the net.connect, not since the previous net.send, and a duration
// ends at the last poll that saw the flow, so it can fall short by up to one poll interval. The
// package does no I/O and has no clock of its own: the caller gives it each poll and the time.
package flows

import (
	"cmp"
	"maps"
	"net/netip"
	"slices"
	"strings"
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
	// are returned so the caller can count them. Their flows are still followed, but report
	// nothing, so a process cannot get past the cap through net.send events. A dropped event
	// leaves FirstSeen unset and does not mark its host as contacted.
	Dropped []*event.Event
	// Untracked is how many sockets this poll saw that are not followed because the tracker is
	// full. They report nothing, and are counted again by each poll that sees them.
	Untracked int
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
	// silent is true when the flow's net.connect was dropped: it then reports no net.send.
	silent bool
}

type listenKey struct {
	proto string
	port  uint16
}

type capKey struct {
	pid    int
	minute time.Time
}

// holders lists, in process order, the PIDs that hold each flow and each listener.
type holders struct {
	flows     map[flowKey][]int
	listeners map[listenKey][]int
}

// Tracker follows flows across polls. It is not safe for concurrent use.
type Tracker struct {
	resolver  Resolver
	flows     map[flowKey]*flow
	listeners map[listenKey]int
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
		flows: map[flowKey]*flow{}, listeners: map[listenKey]int{}, starts: map[int]time.Time{},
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
		if f := t.flows[flowKey{c.Proto, unmap(c.Local), unmap(c.Remote)}]; f != nil {
			f.in, f.out = max(f.in, c.In), max(f.out, c.Out)
		}
	}
}

// Flows returns how many flows the tracker follows.
func (t *Tracker) Flows() int {
	return len(t.flows)
}

// Poll takes the sockets of the processes at now and returns the events they cause. A process
// absent from procs is taken to have exited, so every flow it held closes. Within a poll, events
// of flows that close come first, then those of new flows, then the summaries, each group ordered
// by protocol, local address and remote address.
func (t *Tracker) Poll(now time.Time, procs []Process) Result {
	var res Result
	valid := t.validPIDs(procs)
	held := holdersOf(procs)
	t.closeGone(now, held.flows, valid, &res)
	t.moveListeners(held.listeners, valid)
	t.pruneCounts(now)
	for _, p := range procs {
		for _, s := range p.Sockets {
			t.observe(now, p.PID, s, &res)
		}
	}
	t.summarize(now, &res)
	return res
}

func holdersOf(procs []Process) holders {
	h := holders{flows: map[flowKey][]int{}, listeners: map[listenKey][]int{}}
	for _, p := range procs {
		for _, s := range p.Sockets {
			switch {
			case isListener(s):
				k := listenKey{s.Proto, s.Local.Port()}
				h.listeners[k] = append(h.listeners[k], p.PID)
			case isFlow(s):
				k := keyOf(s)
				h.flows[k] = append(h.flows[k], p.PID)
			}
		}
	}
	return h
}

// owner returns the PID that should hold something: the current one while it still holds it and
// is still the same process, else the first holder that is. A socket shared with another process,
// as a forked child shares its parent's, stays open and moves to that process.
func owner(current int, holding []int, valid map[int]bool) (int, bool) {
	if valid[current] && slices.Contains(holding, current) {
		return current, true
	}
	for _, pid := range holding {
		if valid[pid] {
			return pid, true
		}
	}
	return 0, false
}

// closeGone closes the flows whose socket is no longer held, or whose process exited or was
// replaced by a new one with the same PID.
func (t *Tracker) closeGone(now time.Time, held map[flowKey][]int, valid map[int]bool, res *Result) {
	for _, k := range t.sortedFlows() {
		f := t.flows[k]
		pid, ok := owner(f.pid, held[k], valid)
		if !ok {
			t.closeFlow(now, k, f, res)
			continue
		}
		f.pid, f.last = pid, now
	}
}

// moveListeners hands each listener to its holder, and forgets those nobody holds any more, so
// that a listener that comes back, or is bound again by a new process, is reported anew.
func (t *Tracker) moveListeners(held map[listenKey][]int, valid map[int]bool) {
	for k, pid := range t.listeners {
		if next, ok := owner(pid, held[k], valid); ok {
			t.listeners[k] = next
		} else {
			delete(t.listeners, k)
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

func (t *Tracker) sortedFlows() []flowKey {
	keys := slices.Collect(maps.Keys(t.flows))
	slices.SortFunc(keys, func(a, b flowKey) int {
		return cmp.Or(strings.Compare(a.proto, b.proto), a.local.Compare(b.local), a.remote.Compare(b.remote))
	})
	return keys
}

func (t *Tracker) closeFlow(now time.Time, k flowKey, f *flow, res *Result) {
	delete(t.flows, k)
	if f.silent {
		return
	}
	if f.last.Sub(f.started) >= MinReported || f.in+f.out > 0 {
		res.Events = append(res.Events, t.sendEvent(now, k, f))
	}
}

func (t *Tracker) observe(now time.Time, pid int, s Socket, res *Result) {
	switch {
	case isListener(s):
		t.observeListener(now, pid, s, res)
	case isFlow(s):
		t.observeFlow(now, pid, s, res)
	}
}

func (t *Tracker) observeListener(now time.Time, pid int, s Socket, res *Result) {
	k := listenKey{s.Proto, s.Local.Port()}
	if _, known := t.listeners[k]; known {
		return
	}
	t.listeners[k] = pid
	res.Events = append(res.Events, &event.Event{
		RecordType: event.RecordTypeEvent, Time: now, Source: Source, Kind: event.KindNetListen,
		Proc: event.Proc{PID: pid}, Net: &event.Net{Proto: s.Proto, LocalPort: int(s.Local.Port())},
	})
}

func (t *Tracker) observeFlow(now time.Time, pid int, s Socket, res *Result) {
	k := keyOf(s)
	if t.flows[k] != nil {
		return
	}
	if len(t.flows) >= maxFlows {
		res.Untracked++
		return
	}
	f := &flow{pid: pid, started: now, last: now, summary: now, names: t.names(k.remote.Addr())}
	t.flows[k] = f
	ev := &event.Event{
		RecordType: event.RecordTypeEvent, Time: now, Source: Source, Kind: event.KindNetConnect,
		Proc: event.Proc{PID: pid}, Net: t.netOf(k, f),
	}
	ev.Net.Started = now
	ck := capKey{pid, now.Truncate(time.Minute)}
	if t.counts[ck] >= ConnectsPerMinute {
		f.silent = true
		res.Dropped = append(res.Dropped, ev)
		return
	}
	t.counts[ck]++
	ev.Net.FirstSeen = t.firstSeen(f.names, k.remote.Addr())
	res.Events = append(res.Events, ev)
}

// summarize writes the totals so far of every flow that has been open for SummaryEvery since its
// last summary.
func (t *Tracker) summarize(now time.Time, res *Result) {
	for _, k := range t.sortedFlows() {
		if f := t.flows[k]; !f.silent && now.Sub(f.summary) >= SummaryEvery {
			f.summary = now
			res.Events = append(res.Events, t.sendEvent(now, k, f))
		}
	}
}

func (t *Tracker) sendEvent(now time.Time, k flowKey, f *flow) *event.Event {
	if f.names.DNS == "" || f.names.SNI == "" {
		learned := t.names(k.remote.Addr())
		f.names = Names{DNS: cmp.Or(f.names.DNS, learned.DNS), SNI: cmp.Or(f.names.SNI, learned.SNI)}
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
		LocalPort: int(k.local.Port()), DNSName: f.names.DNS, TLSSNI: f.names.SNI,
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
	host := cmp.Or(n.DNS, n.SNI, addr.String())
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

// keyOf names a flow by its endpoints, with IPv4-mapped IPv6 addresses written as plain IPv4 so
// that one host is not two.
func keyOf(s Socket) flowKey {
	return flowKey{s.Proto, unmap(s.Local), unmap(s.Remote)}
}

func unmap(a netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
}

func isListener(s Socket) bool {
	return s.Proto == "tcp" && s.State == "LISTEN"
}

func isFlow(s Socket) bool {
	return s.Remote.Port() != 0 && !closing(s)
}

// closing reports whether a TCP socket is already shut down, though its socket still exists.
func closing(s Socket) bool {
	return s.Proto == "tcp" && (s.State == "CLOSED" || s.State == "TIME_WAIT")
}
