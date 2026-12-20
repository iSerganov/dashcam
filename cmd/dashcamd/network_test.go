package main

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/dnscap"
	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/collect/darwin/nettop"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/flows"
)

const (
	apiHost     = "api.example.com"
	established = "ESTABLISHED"
	tcp         = "tcp"
)

var (
	local  = netip.MustParseAddrPort("192.0.2.10:50000")
	remote = netip.MustParseAddrPort("198.51.100.7:443")
	conn   = flows.Socket{Proto: tcp, Local: local, Remote: remote, State: established}
)

func (s *RecordSuite) TestAFlowOfATrackedProcessIsRecordedUnderItsSession() {
	socks := newFakeSockets()
	socks.set(seeded, conn)
	socks.set(other, flows.Socket{Proto: tcp, Local: netip.MustParseAddrPort("192.0.2.10:50001"), Remote: remote, State: established})
	counter := &fakeCounter{sample: []nettop.Flow{{PID: seeded, Proto: tcp, Local: local, Remote: remote, In: 4096, Out: 1024}}, running: true}
	r, stop := s.startNetRecorder(&fakeSource{runUntilStopped: true}, network{
		sockets: socks.snapshot,
		counter: counter,
		capture: &fakeCapture{obs: []dnscap.Observation{{Addr: remote.Addr(), Name: apiHost, TTL: time.Hour}}, stats: dnscap.Stats{State: dnscap.StateRunning}},
	})
	s.Eventually(func() bool { return len(s.netEvents(r, event.KindNetConnect)) == 1 }, 5*time.Second, 5*time.Millisecond)
	s.waitForBytesCounted(counter)
	socks.set(seeded)
	s.Eventually(func() bool { return len(s.netEvents(r, event.KindNetSend)) == 1 }, 5*time.Second, 5*time.Millisecond)
	stop()

	connect, send := s.netEvents(r, event.KindNetConnect)[0], s.netEvents(r, event.KindNetSend)[0]
	for _, ev := range []*event.Event{connect, send} {
		s.Equal(seeded, ev.Proc.PID, "the untracked process's flow is not recorded")
		s.Require().NotNil(ev.Session)
		s.Equal(fmt.Sprintf("claude %d", seeded), ev.Proc.Lineage[0])
		s.Equal(flows.Source, ev.Source)
		s.Equal(int(local.Port()), ev.Net.LocalPort)
	}
	s.True(connect.Net.FirstSeen)
	s.Equal(apiHost, send.Net.DNSName, "a name learned after the connect names the send")
	s.Equal(int64(4096), send.Net.BytesIn)
	s.Equal(int64(1024), send.Net.BytesOut)
	s.True(send.Net.BytesPartial)

	sessions := s.sessions(r.cfg.dataDir)
	s.Require().Len(sessions, 1)
	s.Equal(event.NetTotals{Hosts: 1, BytesIn: 4096, BytesOut: 1024}, sessions[0].Net)

	h, err := health.Read(r.cfg.dataDir)
	s.Require().NoError(err)
	s.Equal(health.NetworkRecording, h.Network.State)
	s.Equal(int64(1), h.Network.Connects)
}

func (s *RecordSuite) TestAFlowStillOpenWhenTheSessionEndsCountsInItsLastRecord() {
	agentExec := rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe})
	src := &gatedSource{first: []eslogger.Record{agentExec}, gate: make(chan struct{}),
		then: []eslogger.Record{rec(event.KindProcExit, event.Proc{PID: agent})}}
	socks := newFakeSockets()
	socks.set(agent, conn)
	counter := &fakeCounter{sample: []nettop.Flow{{PID: agent, Proto: tcp, Local: local, Remote: remote, In: 10, Out: 20}}, running: true}
	r, stop := s.startNetRecorder(src, network{sockets: socks.snapshot, counter: counter})
	s.Eventually(func() bool { return len(s.netEvents(r, event.KindNetConnect)) == 1 }, 5*time.Second, 5*time.Millisecond)
	s.waitForBytesCounted(counter)
	socks.remove(agent)
	close(src.gate)
	s.Eventually(func() bool { return len(s.netEvents(r, event.KindNetSend)) == 1 }, 5*time.Second, 5*time.Millisecond)
	stop()

	var last event.SessionRecord
	for _, rec := range s.sessions(r.cfg.dataDir) {
		if rec.Agent.Name == "claude-code" && !rec.Ended.IsZero() {
			last = rec
		}
	}
	s.Require().False(last.Ended.IsZero(), "the agent's session ended")
	s.Equal(event.NetTotals{Hosts: 1, BytesIn: 10, BytesOut: 20}, last.Net)
	s.Equal(last.ID, s.netEvents(r, event.KindNetSend)[0].Session.ID)
}

func (s *RecordSuite) TestConnectsOverTheCapAreCountedInTheSummary() {
	socks := newFakeSockets()
	many := make([]flows.Socket, flows.ConnectsPerMinute+3)
	for i := range many {
		many[i] = flows.Socket{Proto: tcp, Local: netip.AddrPortFrom(local.Addr(), uint16(40000+i)), Remote: remote, State: established}
	}
	socks.set(seeded, many...)
	r, stop := s.startNetRecorder(&fakeSource{runUntilStopped: true}, network{sockets: socks.snapshot})
	s.Eventually(func() bool { return len(s.netEvents(r, event.KindNetConnect)) == flows.ConnectsPerMinute }, 5*time.Second, 5*time.Millisecond)
	stop()

	dropped := 0
	for _, sum := range s.summaries(r.cfg.dataDir) {
		dropped += sum.NetDropped
		s.Equal("claude", sum.Process)
	}
	s.Equal(3, dropped)
	h, err := health.Read(r.cfg.dataDir)
	s.Require().NoError(err)
	s.Equal(int64(3), h.Network.Dropped)
}

func (s *RecordSuite) TestAHostTheStoreHasSeenIsNotFirstSeen() {
	socks := newFakeSockets()
	socks.set(seeded, conn)
	net := network{sockets: socks.snapshot}
	first, stop := s.startNetRecorder(&fakeSource{runUntilStopped: true}, net)
	s.Eventually(func() bool { return len(s.netEvents(first, event.KindNetConnect)) == 1 }, 5*time.Second, 5*time.Millisecond)
	stop()

	second := s.recorder(&fakeSource{runUntilStopped: true})
	second.cfg.dataDir = first.cfg.dataDir
	stop = s.runNet(second, net)
	s.Eventually(func() bool { return len(s.netEvents(second, event.KindNetConnect)) == 2 }, 5*time.Second, 5*time.Millisecond)
	stop()

	connects := s.netEvents(second, event.KindNetConnect)
	s.True(connects[0].Net.FirstSeen)
	s.False(connects[1].Net.FirstSeen)
}

func (s *RecordSuite) TestNetworkHealth() {
	tests := []struct {
		name      string
		noNetwork bool
		net       network
		state     string
		problems  int
	}{
		{"every part running", false, network{
			sockets: newFakeSockets().snapshot, counter: &fakeCounter{running: true},
			capture: &fakeCapture{stats: dnscap.Stats{State: dnscap.StateRunning, Interfaces: 2}},
		}, health.NetworkRecording, 0},
		{"no DNS capture without root", false, network{
			sockets: newFakeSockets().snapshot, counter: &fakeCounter{running: true},
			capture: &fakeCapture{stats: dnscap.Stats{State: dnscap.StateUnavailable, Reason: "no permission"}},
		}, health.NetworkDegraded, 1},
		{"nettop down after restarts and no socket reader", false, network{
			counter: &fakeCounter{restarts: 2},
			capture: &fakeCapture{stats: dnscap.Stats{State: dnscap.StateRunning}},
		}, health.NetworkDegraded, 2},
		{"turned off by flag", true, network{sockets: newFakeSockets().snapshot}, health.NetworkOff, 0},
		{"a system with no network parts", false, network{}, health.NetworkOff, 0},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			src := &fakeSource{recs: []eslogger.Record{rec(event.KindFileWrite, event.Proc{PID: seeded})}}
			r := s.recorder(src)
			r.cfg.noNetwork, r.net = tc.noNetwork, tc.net
			s.Require().NoError(r.run(context.Background()))

			h, err := health.Read(r.cfg.dataDir)
			s.Require().NoError(err)
			s.Equal(tc.state, h.Network.State)
			s.Len(h.Network.Problems, tc.problems)
			s.Len(s.stored(r.cfg.dataDir), 1, "a degraded network does not stop recording")
		})
	}
}

// startNetRecorder runs a recorder with net and a real clock until stop is called.
func (s *RecordSuite) startNetRecorder(src source, net network) (*recorder, func()) {
	r := s.recorder(nil)
	r.src = src
	return r, s.runNet(r, net)
}

func (s *RecordSuite) runNet(r *recorder, net network) func() {
	r.net, r.now = net, time.Now
	r.cfg.timing.pollEvery = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.run(ctx) }()
	return func() {
		cancel()
		s.Require().NoError(<-done)
	}
}

// waitForBytesCounted waits until the recorder has passed a sample sent from now on to its flows.
// The byte channel holds 4 samples, so once 5 more were sent the recorder has taken at least one
// of them; a flow that closes before any sample reaches it has no bytes, and no send event.
func (s *RecordSuite) waitForBytesCounted(counter *fakeCounter) {
	from := counter.sent.Load()
	s.Eventually(func() bool { return counter.sent.Load() >= from+5 }, 5*time.Second, 5*time.Millisecond)
}

func (s *RecordSuite) netEvents(r *recorder, kind event.Kind) []*event.Event {
	var out []*event.Event
	for _, ev := range s.storedSoFar(r.cfg.dataDir) {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

// fakeSockets reports the sockets set for each PID; a PID with none set has exited.
type fakeSockets struct {
	mu    sync.Mutex
	procs map[int][]flows.Socket
}

func newFakeSockets() *fakeSockets {
	return &fakeSockets{procs: map[int][]flows.Socket{}}
}

func (f *fakeSockets) set(pid int, socks ...flows.Socket) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.procs[pid] = socks
}

func (f *fakeSockets) remove(pid int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.procs, pid)
}

func (f *fakeSockets) snapshot(pids []int) []flows.Process {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []flows.Process
	for _, pid := range pids {
		if socks, alive := f.procs[pid]; alive {
			out = append(out, flows.Process{PID: pid, Sockets: slices.Clone(socks)})
		}
	}
	return out
}

// fakeCounter sends its sample every few milliseconds until stopped.
type fakeCounter struct {
	sample   []nettop.Flow
	running  bool
	restarts int
	sent     atomic.Int64
}

func (f *fakeCounter) Run(ctx context.Context, out chan<- []nettop.Flow) {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if len(f.sample) > 0 {
				select {
				case out <- slices.Clone(f.sample):
					f.sent.Add(1)
				case <-ctx.Done():
					return
				}
			}
		}
	}
}

func (f *fakeCounter) Running() bool { return f.running }
func (f *fakeCounter) Restarts() int { return f.restarts }

// fakeCapture sends its names once, then waits to be stopped.
type fakeCapture struct {
	obs   []dnscap.Observation
	stats dnscap.Stats
}

func (f *fakeCapture) Run(ctx context.Context, out chan<- []dnscap.Observation) {
	if len(f.obs) > 0 {
		out <- f.obs
	}
	<-ctx.Done()
}

func (f *fakeCapture) Stats() dnscap.Stats { return f.stats }

// gatedSource sends first, waits for gate to close, sends then, and waits to be stopped.
type gatedSource struct {
	first, then []eslogger.Record
	gate        chan struct{}
}

func (g *gatedSource) Run(ctx context.Context, out chan<- eslogger.Record) {
	for _, r := range g.first {
		out <- r
	}
	select {
	case <-g.gate:
	case <-ctx.Done():
		return
	}
	for _, r := range g.then {
		out <- r
	}
	<-ctx.Done()
}

func (g *gatedSource) Stats() eslogger.Stats { return eslogger.Stats{} }
