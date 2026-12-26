package main

import (
	"context"
	"sync"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/dnscap"
	"github.com/iSerganov/dashcam/internal/collect/darwin/nettop"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/flows"
	"github.com/iSerganov/dashcam/internal/pipeline/hostnames"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/store"
)

const (
	// maxKnownHosts is the most hosts read from the store at start, for first_seen.
	maxKnownHosts = 100_000
	// maxNames is the most addresses the host name cache holds.
	maxNames = 50_000
)

// byteCounter sends the byte counts of every flow on the machine once a second; nettop.Supervisor
// is one.
type byteCounter interface {
	Run(ctx context.Context, out chan<- []nettop.Flow)
	Running() bool
	Restarts() int
}

// nameCapture sends the host names it learns from DNS answers and TLS server names;
// dnscap.Capture is one.
type nameCapture interface {
	Run(ctx context.Context, out chan<- []dnscap.Observation)
	Stats() dnscap.Stats
}

// network is what records the network. A nil field is a part this system or build lacks.
type network struct {
	// sockets returns the sockets of the processes pids, with each one's start time.
	sockets func(pids []int) []flows.Process
	counter byteCounter
	capture nameCapture
}

func (n network) any() bool {
	return n.sockets != nil || n.counter != nil || n.capture != nil
}

// netState is the recorder's network state. It lives on the recorder's goroutine, as the tree
// does, so none of it needs a lock.
type netState struct {
	flows *flows.Tracker
	names *hostnames.Cache
	// attrs holds the attribution of each process the last poll saw, for the flows that close
	// after their process left the tree.
	attrs                        map[int]proctree.Attribution
	connects, dropped, untracked int64
}

// netChans are where the network collectors' values arrive. All are nil when network recording
// is off, so the loop never selects them.
type netChans struct {
	bytes <-chan []nettop.Flow
	names <-chan []dnscap.Observation
	poll  <-chan time.Time
}

func (r *recorder) netOn() bool {
	return !r.cfg.noNetwork && r.net.any()
}

// startNetwork reads the hosts the store knows, and starts the byte counter, the name capture and
// the socket poll. stop ends them and returns once they stopped.
func (r *recorder) startNetwork(ctx context.Context, w *store.Writer) (chans netChans, stop func()) {
	if !r.netOn() {
		return netChans{}, func() {}
	}
	known, err := w.Hosts(ctx, maxKnownHosts)
	if err != nil {
		r.logger.WarnContext(ctx, "reading the known hosts failed; every host counts as first seen", "err", err)
	}
	r.netState.names = hostnames.New(maxNames, r.now)
	r.netState.flows = flows.New(flows.WithResolver(r.netState.names), flows.WithKnownHosts(known))
	r.netState.attrs = map[int]proctree.Attribution{}

	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	var wg sync.WaitGroup
	if c := r.net.counter; c != nil {
		bytes := make(chan []nettop.Flow, 4)
		wg.Go(func() { c.Run(runCtx, bytes) })
		chans.bytes = bytes
	}
	if c := r.net.capture; c != nil {
		names := make(chan []dnscap.Observation, 256)
		wg.Go(func() { c.Run(runCtx, names) })
		chans.names = names
	}
	var ticker *time.Ticker
	if r.net.sockets != nil {
		ticker = time.NewTicker(r.cfg.timing.pollEvery)
		chans.poll = ticker.C
	}
	return chans, func() {
		cancel()
		wg.Wait()
		if ticker != nil {
			ticker.Stop()
		}
	}
}

// onBytes passes nettop's counts to the flow tracker, which ignores the flows it does not follow.
func (r *recorder) onBytes(sample []nettop.Flow) {
	counts := make([]flows.Bytes, len(sample))
	for i, f := range sample {
		counts[i] = flows.Bytes{Proto: f.Proto, Local: f.Local, Remote: f.Remote, In: f.In, Out: f.Out}
	}
	r.netState.flows.SetBytes(counts)
}

func (r *recorder) onNames(obs []dnscap.Observation) {
	for _, o := range obs {
		if o.SNI {
			r.netState.names.AddSNI(o.Addr, o.Name)
		} else {
			r.netState.names.AddDNS(o.Addr, o.Name, o.TTL)
		}
	}
}

// pollNet reads the sockets of the tracked processes and returns the flow events they cause,
// stamped with their session and counted in it. A process the tree no longer tracks under its
// start time is left out, so a reused PID is not read as the agent's.
func (r *recorder) pollNet() []*event.Event {
	if !r.netOn() || r.net.sockets == nil {
		return nil
	}
	procs := r.net.sockets(r.tree.PIDs())
	attrs := make(map[int]proctree.Attribution, len(procs))
	tracked := procs[:0]
	for _, p := range procs {
		if att, ok := r.tree.Lookup(p.PID, p.Start); ok {
			attrs[p.PID] = att
			tracked = append(tracked, p)
		}
	}
	return r.netEvents(r.netState.flows.Poll(r.now(), tracked), attrs)
}

// closeNet closes every flow, as dashcamd stops, and returns their last events.
func (r *recorder) closeNet() []*event.Event {
	if !r.netOn() || r.net.sockets == nil {
		return nil
	}
	return r.netEvents(r.netState.flows.Poll(r.now(), nil), map[int]proctree.Attribution{})
}

// netEvents stamps the events of res with the session of their process, from this poll's
// attributions or, for a process that has left, the last poll's. The connects dropped over the
// cap are counted in the summary of their minute.
func (r *recorder) netEvents(res flows.Result, attrs map[int]proctree.Attribution) []*event.Event {
	ns := &r.netState
	prev := ns.attrs
	ns.attrs = attrs
	stamp := func(ev *event.Event) bool {
		att, ok := attrs[ev.Proc.PID]
		if !ok {
			att, ok = prev[ev.Proc.PID]
		}
		if ok {
			r.stampSession(ev, att)
		}
		return ok
	}
	var out []*event.Event
	for _, ev := range res.Events {
		if stamp(ev) {
			if r.leftOut(ev) {
				r.followNet(ev)
				continue
			}
			r.scorer.Score(ev)
			if ev.Kind == event.KindNetConnect {
				ns.connects++
			}
			r.sessions.Observe(ev.Session.ID, ev)
			out = append(out, ev)
		}
	}
	for _, ev := range res.Dropped {
		if stamp(ev) && !r.leftOut(ev) {
			ns.dropped++
			r.summaries.NetDropped(ev)
		}
	}
	ns.untracked += int64(res.Untracked)
	return out
}

// followNet notes the host of a connect that a pause leaves out, so R02 can fire for its flow after
// the resume. The host stays first seen, and a send is not scored: it would use up R02, which fires
// once per session and host.
func (r *recorder) followNet(ev *event.Event) {
	if ev.Kind != event.KindNetConnect {
		return
	}
	r.scorer.Score(ev)
	if ev.Net.FirstSeen {
		r.netState.flows.Forget(ev.Net.Host())
	}
}

// networkHealth reports network recording for the health file.
func (r *recorder) networkHealth() *health.Network {
	h := r.networkState()
	if !r.netOn() {
		return h
	}
	ns := &r.netState
	h.Connects, h.Dropped, h.Untracked = ns.connects, ns.dropped, ns.untracked
	if ns.flows != nil {
		h.Flows, h.Names = ns.flows.Flows(), ns.names.Len()
	}
	return h
}

// networkState reports what the network collectors say of themselves. It reads nothing the
// recorder's goroutine owns, so the control socket's goroutines can call it.
func (r *recorder) networkState() *health.Network {
	if !r.netOn() {
		return &health.Network{State: health.NetworkOff}
	}
	h := &health.Network{State: health.NetworkRecording}
	if r.net.sockets == nil {
		h.Problems = append(h.Problems, "this build cannot read sockets, so no flow is recorded")
	}
	if c := r.net.counter; c == nil {
		h.Problems = append(h.Problems, "no byte counter on this system")
	} else {
		h.NettopRestarts = int64(c.Restarts())
		if !c.Running() && c.Restarts() > 0 {
			h.Problems = append(h.Problems, "nettop is not running, so byte counts are missing")
		}
	}
	if c := r.net.capture; c == nil {
		h.Problems = append(h.Problems, "no DNS capture on this system")
	} else {
		st := c.Stats()
		h.DNSInterfaces = st.Interfaces
		if st.State == dnscap.StateUnavailable {
			h.Problems = append(h.Problems, "DNS capture is unavailable ("+st.Reason+"), so hosts are named only by address")
		}
	}
	if len(h.Problems) > 0 {
		h.State = health.NetworkDegraded
	}
	return h
}
