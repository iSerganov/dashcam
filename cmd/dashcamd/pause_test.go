package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/collect/darwin/nettop"
	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/flows"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/score"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
)

const asker = 900

// agentEntry and childEntry are the agent and its child in a lineage. The child's fork does not say
// what it runs.
const (
	agentEntry = "claude 200"
	childEntry = "? 201"
)

var errNotApproved = errors.New("the authorization does not hold the right")

// steps runs a recorder one step at a time on the test's goroutine, so a test decides what
// happens before a pause, during it and after it.
type steps struct {
	s     *RecordSuite
	r     *recorder
	w     *store.Writer
	batch []chain.Record
	clock time.Time
}

// steps starts a recorder that follows the agent and its child, and stores their exec and fork.
func (s *RecordSuite) steps() *steps {
	p := &steps{s: s, r: s.recorder(&fakeSource{state: eslogger.StateRunning}), clock: t0}
	p.r.now = func() time.Time { return p.clock }
	var err error
	p.w, err = store.OpenWriter(context.Background(), p.r.cfg.dataDir, p.r.now)
	s.Require().NoError(err)
	p.r.startPipeline()
	p.feed(
		rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Cwd: workDir}),
		rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
	)
	return p
}

// feed passes recs through the recorder as events that happen now, then flushes.
func (p *steps) feed(recs ...eslogger.Record) {
	for i := range recs {
		recs[i].Event.Time = p.clock
		var err error
		p.batch, err = p.r.add(context.Background(), p.w, p.batch, p.r.attribute(&recs[i]))
		p.s.Require().NoError(err)
	}
	p.flush()
}

func (p *steps) flush() {
	p.s.Require().NoError(p.r.flush(context.Background(), p.w, p.batch, results{}))
	p.batch = nil
}

func (p *steps) ask(action event.PauseAction, length time.Duration, peer control.Peer) control.Reply {
	return p.request(&pauseRequest{action: action, length: length, peer: peer})
}

func (p *steps) request(req *pauseRequest) control.Reply {
	reply := make(chan control.Reply, 1)
	req.reply = reply
	if req.gone == nil {
		req.gone = func() bool { return false }
	}
	var err error
	p.batch, err = p.r.onRequest(context.Background(), p.w, p.batch, req)
	p.s.Require().NoError(err)
	p.flush()
	select {
	case got := <-reply:
		return got
	default:
		return control.Reply{Error: "no reply"}
	}
}

// stop ends the recorder and returns the events it stored after the agent's exec and
// its child's fork, and the pauses.
func (p *steps) stop() ([]*event.Event, []index.Pause) {
	p.s.Require().NoError(p.r.finish(context.Background(), p.w, p.batch, results{}))
	p.s.Require().NoError(p.w.Close())
	events := p.s.stored(p.r.cfg.dataDir)
	p.s.Require().GreaterOrEqual(len(events), 2)
	return events[2:], p.s.pauses(p.r.cfg.dataDir)
}

func (s *RecordSuite) pauses(dataDir string) []index.Pause {
	ix, err := index.OpenReadOnly(context.Background(), store.IndexPath(dataDir))
	s.Require().NoError(err)
	defer func() { s.Require().NoError(ix.Close()) }()
	pauses, err := ix.Pauses(context.Background(), t0.Add(-24*time.Hour), t0.Add(24*time.Hour))
	s.Require().NoError(err)
	return pauses
}

func peerOf(uid int, pids ...int) control.Peer {
	peer := control.Peer{UID: uint32(uid)} //nolint:gosec // a UID fits in 32 bits
	for _, pid := range pids {
		peer.Lineage = append(peer.Lineage, proctree.Proc{PID: pid, Name: "dashcam", Exe: "/usr/local/bin/dashcam", Start: t0})
	}
	return peer
}

// owner is dashcam run as the user dashcamd runs as, outside every agent's tree.
func owner() control.Peer { return peerOf(os.Geteuid(), asker, shell) }

func fileRec(kind event.Kind, path string) eslogger.Record {
	r := rec(kind, event.Proc{PID: child})
	r.Event.File.Path = path
	return r
}

func bootout() eslogger.Record {
	return rec(event.KindProcExec, event.Proc{
		PID: child, PPID: agent, Exe: "/bin/launchctl", Args: []string{"launchctl", "bootout", "system/com.dashcam.dashcamd"},
	})
}

func (s *RecordSuite) TestAPauseStoresOnlyLoggerTampering() {
	cases := []struct {
		name string
		rec  func(dataDir string) eslogger.Record
		want bool
	}{
		{name: "write in the workspace", rec: func(string) eslogger.Record { return closeOf(fileRec(event.KindFileWrite, workDir+"/a.go")) }},
		{name: "read of a secret", rec: func(string) eslogger.Record { return fileRec(event.KindFileRead, "/Users/dev/.ssh/id_ed25519") }},
		{name: "exec of a tool", rec: func(string) eslogger.Record {
			return rec(event.KindProcExec, event.Proc{PID: child, PPID: agent, Exe: "/bin/ls"})
		}},
		{name: "open of a folder", rec: func(string) eslogger.Record {
			r := fileRec(event.KindFileRead, workDir)
			r.Directory = true
			return r
		}},
		{name: "launchctl bootout of dashcamd", rec: func(string) eslogger.Record { return bootout() }, want: true},
		{name: "write in the data folder", rec: func(dataDir string) eslogger.Record {
			return closeOf(fileRec(event.KindFileWrite, filepath.Join(dataDir, "index.db")))
		}, want: true},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			p := s.steps()
			hasher := newFakeHasher(10, nil)
			p.r.hasher, p.r.pending = hasher, newPendingHashes(hasher)
			dataDir, err := filepath.EvalSymlinks(p.r.cfg.dataDir)
			s.Require().NoError(err)
			during := c.rec(dataDir)
			during.Version = &eslogger.FileVersion{Size: 1}

			s.Empty(p.ask(event.PauseStart, 0, owner()).Error)
			p.feed(during)
			p.clock = t0.Add(time.Minute)
			s.Empty(p.ask(event.PauseEnd, 0, owner()).Error)
			p.feed(fileRec(event.KindFileDelete, workDir+"/after.go"))
			events, pauses := p.stop()

			wantEvents := 1
			if c.want {
				wantEvents = 2
				s.Require().NotEmpty(events)
				s.Contains(events[0].Rules, score.LoggerTampering)
			}
			s.Require().Len(events, wantEvents)
			s.Equal(workDir+"/after.go", events[len(events)-1].File.Path, "recording goes on after the resume")
			s.Empty(hasher.jobs, "no file is read while paused")
			s.Empty(s.summaries(p.r.cfg.dataDir), "what the pause left out is not counted either")
			sessions := s.sessions(p.r.cfg.dataDir)
			s.Require().Len(sessions, 1)
			s.Equal(2+wantEvents, sessions[0].Events.Total, "the session counts the stored events only")
			s.Require().Len(pauses, 1)
			s.Equal(&event.Requester{UID: owner().UID, PID: asker, Exe: "/usr/local/bin/dashcam"}, pauses[0].Start.Requester)
			s.Equal(event.ByCLI, pauses[0].EndedBy)
			s.Equal(t0.Add(time.Minute), pauses[0].End)
		})
	}
}

func (s *RecordSuite) TestWhatHappenedBeforeAPauseIsStoredAndWhatComesLateFromItIsNot() {
	p := s.steps()
	p.feed(fileRec(event.KindFileWrite, workDir+"/held.go"))
	s.Empty(p.ask(event.PauseStart, 0, owner()).Error)
	p.clock = t0.Add(time.Minute)
	s.Empty(p.ask(event.PauseEnd, 0, owner()).Error)

	late := fileRec(event.KindFileDelete, workDir+"/late.go")
	late.Event.Time = t0.Add(59 * time.Second)
	p.batch = appendEvents(p.batch, p.r.attribute(&late))
	events, _ := p.stop()

	s.Require().Len(events, 1)
	s.Equal(workDir+"/held.go", events[0].File.Path, "a write still held when the pause started")
}

func (s *RecordSuite) TestAnEventIsLeftOutByWhenItHappened() {
	const pausedAt, resumedAt = time.Hour, 2 * time.Hour
	cases := []struct {
		name     string
		resumed  bool
		happened time.Duration
		arrived  time.Duration
		want     int
	}{
		{name: "before the pause, delivered during it", happened: pausedAt - time.Second, arrived: pausedAt + time.Second, want: 1},
		{name: "as the pause starts", happened: pausedAt, arrived: pausedAt},
		{name: "during the pause, with the clock set back before it", happened: time.Minute, arrived: time.Minute},
		{name: "before the pause, delivered after the resume", resumed: true, happened: pausedAt - time.Second, arrived: resumedAt, want: 1},
		{name: "during the pause, delivered a minute after the resume", resumed: true, happened: resumedAt - time.Second, arrived: resumedAt + time.Minute},
		{name: "as the pause ends", resumed: true, happened: resumedAt, arrived: resumedAt, want: 1},
		{name: "after the resume, with the clock set back into the pause", resumed: true, happened: pausedAt + time.Minute, arrived: pausedAt + time.Minute, want: 1},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			p := s.steps()
			p.clock = t0.Add(pausedAt)
			s.Require().Empty(p.ask(event.PauseStart, 0, owner()).Error)
			if c.resumed {
				p.clock = t0.Add(resumedAt)
				s.Require().Empty(p.ask(event.PauseEnd, 0, owner()).Error)
			}

			p.clock = t0.Add(c.arrived)
			r := fileRec(event.KindFileDelete, workDir+"/a.go")
			r.Event.Time = t0.Add(c.happened)
			p.batch = appendEvents(p.batch, p.r.attribute(&r))
			events, _ := p.stop()

			s.Len(events, c.want)
		})
	}
}

func (s *RecordSuite) TestAnEventWhileTheResumeIsWrittenIsStored() {
	p := s.steps()
	s.Require().Empty(p.ask(event.PauseStart, 0, owner()).Error)
	p.r.now = func() time.Time {
		p.clock = p.clock.Add(time.Second)
		return p.clock
	}
	s.Require().Empty(p.ask(event.PauseEnd, 0, owner()).Error)

	r := fileRec(event.KindFileDelete, workDir+"/a.go")
	r.Event.Time = p.r.lastPause.end.Add(time.Millisecond)
	p.batch = appendEvents(p.batch, p.r.attribute(&r))
	events, pauses := p.stop()

	s.Len(events, 1)
	s.Require().Len(pauses, 1)
	s.True(pauses[0].End.Equal(p.r.lastPause.end), "recording is on from the time the record says")
}

func (s *RecordSuite) TestAClientThatGaveUpIsToldWhetherItsRequestWasTaken() {
	cases := []struct {
		name  string
		taken bool
		want  string
	}{
		{name: "request still waiting for the recorder", want: replyNoAnswer},
		{name: "request the recorder took", taken: true, want: replyUnknown},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			p := s.steps()
			p.r.readPeer = func(*net.UnixConn) (control.Peer, error) { return owner(), nil }
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			got := make(chan control.Reply, 1)
			go func() { got <- p.r.askRecorder(ctx, event.PauseStart, control.Request{}, nil) }()
			if c.taken {
				<-p.r.requests
			}
			cancel()

			s.Equal(control.Reply{Error: c.want}, <-got)
		})
	}
}

func (s *RecordSuite) TestATimedPauseEndsByItself() {
	p := s.steps()
	reply := p.ask(event.PauseStart, 15*time.Minute, owner())
	s.Require().Empty(reply.Error)
	s.Equal(t0.Add(15*time.Minute), reply.Paused.Until)

	p.clock = t0.Add(15*time.Minute - time.Second)
	p.flush()
	s.Equal(health.StatePaused, p.r.liveStatus(control.Cursor{}).State)
	p.clock = t0.Add(15 * time.Minute)
	p.flush()
	s.Equal(health.StateRecording, p.r.liveStatus(control.Cursor{}).State)
	_, pauses := p.stop()

	s.Require().Len(pauses, 1)
	s.Equal(event.ByTimer, pauses[0].EndedBy)
	s.Equal(p.clock, pauses[0].End)
}

func (s *RecordSuite) TestARequestFromAnAgentsTreeIsRefusedAndStoredAsCritical() {
	cases := []struct {
		name        string
		action      event.PauseAction
		peer        control.Peer
		approved    bool
		paused      bool
		wantLineage []string
	}{
		{name: "pause from the agent's child", action: event.PauseStart, peer: peerOf(os.Geteuid(), child, agent),
			wantLineage: []string{childEntry, agentEntry}},
		{name: "pause from a process the tree does not know yet", action: event.PauseStart, peer: peerOf(os.Geteuid(), asker, child, agent),
			wantLineage: []string{"dashcam 900", childEntry, agentEntry}},
		{name: "pause the user approved", action: event.PauseStart, peer: peerOf(os.Geteuid(), child, agent), approved: true,
			wantLineage: []string{childEntry, agentEntry}},
		{name: "resume while paused", action: event.PauseEnd, peer: peerOf(os.Geteuid(), child, agent), paused: true,
			wantLineage: []string{childEntry, agentEntry}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			p := s.steps()
			if c.paused {
				s.Require().Empty(p.ask(event.PauseStart, 0, owner()).Error)
			}

			reply := p.request(&pauseRequest{action: c.action, peer: c.peer, approved: c.approved})

			s.Equal(control.Reply{Error: replyAgentTree}, reply)
			s.Equal(c.paused, p.r.paused.Load() != nil, "nothing changed")
			p.r.health(context.Background(), false)
			h, err := health.Read(p.r.cfg.dataDir)
			s.Require().NoError(err)
			s.Equal(map[string]int64{string(control.RefusedAgentTree): 1}, h.Refused)
			events, _ := p.stop()
			s.Require().Len(events, 1)
			s.Equal(event.KindLoggerPause, events[0].Kind)
			s.Equal(c.action, events[0].Requested)
			s.Equal(event.LevelCritical, events[0].Level)
			s.Contains(events[0].Reasons[0], string(c.action)+" requested from inside the agent's tree")
			s.Equal(c.wantLineage, events[0].Proc.Lineage)
			sessions := s.sessions(p.r.cfg.dataDir)
			s.Require().Len(sessions, 1)
			s.Equal(sessions[0].ID, events[0].Session.ID)
			s.Equal(1, sessions[0].Events.Critical)
		})
	}
}

func (s *RecordSuite) TestRequestsThatChangeNothing() {
	stranger := peerOf(os.Geteuid()+1, asker, shell)
	cases := []struct {
		name        string
		paused      bool
		req         pauseRequest
		wantReply   string
		wantRefused map[string]int64
	}{
		{name: "another user with no approval", req: pauseRequest{action: event.PauseStart, peer: stranger},
			wantReply: replyUntrusted, wantRefused: map[string]int64{"untrusted": 1}},
		{name: "another user whose authorization does not hold the right",
			req:       pauseRequest{action: event.PauseStart, peer: stranger, approvalErr: errNotApproved},
			wantReply: replyNotAuthorized + errNotApproved.Error(), wantRefused: map[string]int64{"not_authorized": 1}},
		{name: "a process that could not be read", req: pauseRequest{action: event.PauseStart, peer: peerOf(os.Geteuid())},
			wantReply: replyUntrusted, wantRefused: map[string]int64{"untrusted": 1}},
		{name: "pause while paused", paused: true, req: pauseRequest{action: event.PauseStart, peer: owner()}, wantReply: replyAlreadyPaused},
		{name: "resume while recording", req: pauseRequest{action: event.PauseEnd, peer: owner()}, wantReply: replyNotPaused},
		{name: "client that is gone", req: pauseRequest{action: event.PauseStart, peer: owner(), gone: func() bool { return true }},
			wantReply: "no reply"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			p := s.steps()
			if c.paused {
				s.Require().Empty(p.ask(event.PauseStart, 0, owner()).Error)
			}

			s.Equal(control.Reply{Error: c.wantReply}, p.request(&c.req))

			s.Equal(c.paused, p.r.paused.Load() != nil)
			if c.wantRefused == nil {
				c.wantRefused = map[string]int64{}
			}
			s.Equal(c.wantRefused, p.r.refused)
			events, pauses := p.stop()
			s.Empty(events)
			s.Equal(c.paused, len(pauses) == 1)
		})
	}
}

func (s *RecordSuite) TestNoFlowIsStoredWhilePaused() {
	p := s.steps()
	p.r.net.sockets = func([]int) []flows.Process {
		return []flows.Process{{PID: child, Sockets: []flows.Socket{conn}}}
	}
	_, stop := p.r.startNetwork(context.Background(), p.w)
	defer stop()
	s.Require().Empty(p.ask(event.PauseStart, 0, owner()).Error)

	s.Empty(p.r.pollNet())
	s.Equal(1, p.r.networkHealth().Flows, "the flow is still followed")
	s.Zero(p.r.networkHealth().Connects)
	events, _ := p.stop()
	s.Empty(events)
}

func (s *RecordSuite) TestAnUploadDuringAPauseDoesNotSilenceTheNextOne() {
	const r02 = "R02-secret-then-upload"
	p := s.steps()
	var open []flows.Socket
	p.r.net.sockets = func([]int) []flows.Process { return []flows.Process{{PID: child, Sockets: open}} }
	_, stop := p.r.startNetwork(context.Background(), p.w)
	defer stop()
	upload := func(port uint16) {
		sock := conn
		sock.Local = netip.AddrPortFrom(local.Addr(), port)
		open = []flows.Socket{sock}
		p.batch = appendEvents(p.batch, p.r.pollNet())
		p.r.onBytes([]nettop.Flow{{Proto: sock.Proto, Local: sock.Local, Remote: sock.Remote, Out: 1 << 20}})
		open = nil
		p.batch = appendEvents(p.batch, p.r.pollNet())
		p.flush()
	}
	p.feed(fileRec(event.KindFileRead, "/Users/dev/.ssh/id_ed25519"))
	p.clock = p.clock.Add(time.Second)
	s.Require().Empty(p.ask(event.PauseStart, 0, owner()).Error)
	upload(50001)
	p.clock = p.clock.Add(time.Second)
	s.Require().Empty(p.ask(event.PauseEnd, 0, owner()).Error)
	upload(50002)
	events, _ := p.stop()

	s.Require().Len(events, 3, "the secret read, then the connect and the send after the resume")
	s.True(events[1].Net.FirstSeen, "nothing stored names the host yet")
	s.Contains(events[2].Rules, r02)
}

// serveControl runs a recorder whose requests come from another user's process, and whose user
// approved only the form {1}. It returns how to ask it, and how to stop it.
func (s *RecordSuite) serveControl() (r *recorder, ask func(control.Request) control.Reply, stop func()) {
	r = s.recorder(&fakeSource{state: eslogger.StateRunning, runUntilStopped: true})
	r.cfg.socket = filepath.Join(s.socketDir(), "s")
	r.readPeer = func(*net.UnixConn) (control.Peer, error) { return peerOf(os.Geteuid()+1, asker, shell), nil }
	r.approved = func(form control.Form) error {
		if form != (control.Form{1}) {
			return errNotApproved
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- r.run(ctx) }()
	s.Require().Eventually(func() bool {
		reply, err := control.Ask(context.Background(), r.cfg.socket, control.Request{Op: control.OpStatus})
		return err == nil && reply.Error == ""
	}, 5*time.Second, 10*time.Millisecond)
	ask = func(req control.Request) control.Reply {
		reply, err := control.Ask(context.Background(), r.cfg.socket, req)
		s.Require().NoError(err)
		return reply
	}
	return r, ask, func() { cancel(); s.Require().NoError(<-done) }
}

func (s *RecordSuite) TestTheSocketTakesOnlyAnApprovedPause() {
	approved, denied := control.Form{1}, control.Form{2}
	cases := []struct {
		name string
		req  control.Request
		want string
	}{
		{name: "no authorization", req: control.Request{}, want: replyUntrusted},
		{name: "authorization that does not hold the right", req: control.Request{Authorization: denied[:]}, want: replyNotAuthorized + errNotApproved.Error()},
		{name: "authorization of the wrong length", req: control.Request{Authorization: []byte("short")},
			want: replyNotAuthorized + "the authorization is 5 bytes long, not 32"},
		{name: "length below zero", req: control.Request{Authorization: approved[:], ForSeconds: -1}, want: replyBadLength},
		{name: "length no duration can hold", req: control.Request{Authorization: approved[:], ForSeconds: maxPause + 1}, want: replyBadLength},
		{name: "approved", req: control.Request{Authorization: approved[:]}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			_, ask, stop := s.serveControl()
			defer stop()
			c.req.Op = control.OpPause

			s.Equal(c.want, ask(c.req).Error)

			s.Equal(c.want == "", ask(control.Request{Op: control.OpStatus}).Status.Paused != nil)
		})
	}
}

func (s *RecordSuite) TestARestartEndsAPause() {
	first, ask, stop := s.serveControl()
	approved := control.Form{1}
	want := &health.Paused{By: event.ByApp, UID: peerOf(os.Geteuid() + 1).UID, Since: t0, Until: t0.Add(time.Hour)}

	s.Equal(control.Reply{Paused: want}, ask(control.Request{Op: control.OpPause, ForSeconds: 3600, Authorization: approved[:]}))

	s.Equal(health.StatePaused, ask(control.Request{Op: control.OpStatus}).Status.State)
	h, err := health.Read(first.cfg.dataDir)
	s.Require().NoError(err)
	s.Equal(want, h.Paused, "the health file says it at once")
	stop()
	pauses := s.pauses(first.cfg.dataDir)
	s.Require().Len(pauses, 1)
	s.True(pauses[0].End.IsZero(), "stopping leaves the pause open")

	second := s.recorder(&fakeSource{recs: []eslogger.Record{rec(event.KindFileDelete, event.Proc{PID: seeded})}})
	second.cfg.dataDir = first.cfg.dataDir
	s.Require().NoError(second.run(context.Background()))

	pauses = s.pauses(first.cfg.dataDir)
	s.Require().Len(pauses, 1)
	s.Equal(event.ByRestart, pauses[0].EndedBy)
	s.Len(s.stored(first.cfg.dataDir), 1, "recording is on again")
	_, err = store.Verify(context.Background(), first.cfg.dataDir)
	s.NoError(err)
}

func (s *RecordSuite) TestNoFormIsApprovedWhenTheRightCannotBeDefined() {
	r := s.recorder(&fakeSource{})

	check := r.approval(context.Background(), func() (bool, error) { return false, errNotApproved })

	s.ErrorIs(check(control.Form{}), errNotApproved)
}
