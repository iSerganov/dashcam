//go:build integration && darwin

package itest

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
)

const (
	// netAgent is the helper's command name, which dashcamd is told is an agent.
	netAgent = "itest-net-agent"
	sent     = 256 << 10
	reply    = 1 << 10
	held     = 3 * time.Second
)

// TestALoopbackConnectionOfAnAgentIsRecorded runs the roadmap's check of M7 on the loopback: a
// connection of 3 s from an agent is recorded with its bytes in and out and its duration, under
// the agent's session. The helper starts before dashcamd, so dashcamd finds it by its name when it
// seeds its tree; the fake eslogger sends nothing. Without root the DNS capture is unavailable,
// so the host is named by its address. When the test itself runs under an agent, the helper joins
// that agent's session, whose other processes may also reach the loopback.
func (s *EndToEndSuite) TestALoopbackConnectionOfAnAgentIsRecorded() {
	long, short := s.server(), s.server()
	agent := s.startNetAgent()
	r := s.start(nil, []string{netAgent})
	s.waitFor(func() bool {
		rec, err := s.tryStatus(r)
		return err == nil && rec.Dashcamd != nil && rec.Dashcamd.Filter.Tracked > 0
	}, func() string { return "dashcamd tracking the helper; dashcamd: " + r.logs() })

	agent.do("hold " + long + " " + strconv.Itoa(sent) + " " + strconv.Itoa(int(held.Milliseconds())))
	agent.do("hold " + long + " 1024 1500")
	agent.do("hold " + short + " 0 100")
	time.Sleep(time.Second) //nolint:forbidigo // lets the poll see the last close
	s.Require().NoError(r.cmd.Process.Signal(syscall.SIGTERM))
	s.Require().NoError(r.cmd.Wait(), r.logs())

	connects, sends := s.flowsOf(r, agent.pid)
	s.Require().Len(sends, 2, "the connections of 3 s and 1.5 s are summed up; the one of 100 ms is not: %+v", sends)
	first, second := sends[0], sends[1]
	s.Equal(long, net.JoinHostPort(first.Net.RemoteIP, strconv.Itoa(first.Net.RemotePort)))
	s.InDelta(held.Milliseconds(), first.Net.DurationMS, 500)
	s.GreaterOrEqual(first.Net.BytesOut, int64(sent*9/10))
	s.GreaterOrEqual(first.Net.BytesIn, int64(reply*9/10))
	s.True(first.Net.BytesPartial)
	s.Require().NotNil(first.Session)
	s.Equal(first.Session.ID, second.Session.ID)

	s.Require().GreaterOrEqual(len(connects), 2)
	if earliest := s.firstConnectTo(r, "127.0.0.1"); earliest == connects[0].ID {
		s.True(connects[0].Net.FirstSeen, "the first connection to the host")
	}
	s.False(connects[1].Net.FirstSeen, "the second connection to the same host")

	var sessions []struct {
		ID  string          `json:"id"`
		Net event.NetTotals `json:"net"`
	}
	s.Require().NoError(json.Unmarshal([]byte(s.cli(r, "sessions", "--output", "json")), &sessions))
	found := false
	for _, sess := range sessions {
		if sess.ID == first.Session.ID {
			found = true
			s.GreaterOrEqual(sess.Net.Hosts, 1)
			s.GreaterOrEqual(sess.Net.BytesOut, first.Net.BytesOut+second.Net.BytesOut)
		}
	}
	s.True(found, "dashcam sessions lists the helper's session")
	s.cli(r, "verify")
	rec := s.status(r)
	s.Require().NotNil(rec.Dashcamd.Network)
	s.NotEqual(health.NetworkOff, rec.Dashcamd.Network.State)
	out := s.cli(r, "query", "--host", "127.0.0.1", "--kind", "net.send", "--since", "1h", "--min-level", "INFO")
	s.Contains(out, "→ "+long)
}

// flowsOf returns the net.connect and net.send events of pid, oldest first.
func (s *EndToEndSuite) flowsOf(r *run, pid int) (connects, sends []event.Event) {
	out := s.cli(r, "query", "--all", "--kind", "net.*", "--output", "ndjson", "--since", "1h", "--min-level", "INFO", "--order", "asc")
	for line := range strings.Lines(out) {
		var ev event.Event
		s.Require().NoError(json.Unmarshal([]byte(line), &ev))
		switch {
		case ev.Proc.PID != pid:
		case ev.Kind == event.KindNetConnect:
			connects = append(connects, ev)
		case ev.Kind == event.KindNetSend:
			sends = append(sends, ev)
		}
	}
	return connects, sends
}

// firstConnectTo returns the ID of the first net.connect stored to host.
func (s *EndToEndSuite) firstConnectTo(r *run, host string) string {
	out := s.cli(r, "query", "--kind", "net.connect", "--host", host, "--output", "ndjson", "--since", "1h",
		"--min-level", "INFO", "--order", "asc", "--limit", "1")
	var ev event.Event
	s.Require().NoError(json.Unmarshal([]byte(out), &ev))
	return ev.ID
}

// server listens on the loopback, sends each connection reply bytes and reads it to the end. It
// returns its address.
func (s *EndToEndSuite) server() string {
	ln, err := new(net.ListenConfig).Listen(s.T().Context(), "tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, _ = conn.Write(make([]byte, reply))
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	return ln.Addr().String()
}

type netAgentProc struct {
	s   *EndToEndSuite
	pid int
	in  io.WriteCloser
	out *bufio.Scanner
}

// startNetAgent builds and starts the helper, named so that dashcamd takes it for an agent.
func (s *EndToEndSuite) startNetAgent() *netAgentProc {
	bin := filepath.Join(s.T().TempDir(), netAgent)
	build := exec.CommandContext(s.T().Context(), "go", "build", "-o", bin, "./testdata/netagent") //nolint:gosec // builds this repository
	out, err := build.CombinedOutput()
	s.Require().NoError(err, string(out))
	cmd := exec.CommandContext(context.WithoutCancel(s.T().Context()), bin) //nolint:gosec // the test's own build
	in, err := cmd.StdinPipe()
	s.Require().NoError(err)
	stdout, err := cmd.StdoutPipe()
	s.Require().NoError(err)
	s.Require().NoError(cmd.Start())
	s.T().Cleanup(func() {
		_ = in.Close()
		_ = cmd.Wait()
	})
	return &netAgentProc{s: s, pid: cmd.Process.Pid, in: in, out: bufio.NewScanner(stdout)}
}

// do sends the helper one command and waits until it is done.
func (a *netAgentProc) do(command string) {
	_, err := io.WriteString(a.in, command+"\n")
	a.s.Require().NoError(err)
	a.s.Require().True(a.out.Scan(), "the helper stopped")
	a.s.Require().Equal("done", a.out.Text())
}
