//go:build integration && darwin

package itest

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
)

const pauseAgent = "itest-pause-agent"

// TestRecordingPausesFromOutsideAnAgentsTreeAndNotFromInside runs the roadmap's check of M11: a
// pause request from an agent's child is refused and stored as a CRITICAL event of its session,
// while one from outside every tree pauses recording. Meanwhile only an attack on the recorder is
// stored, and the pause and its end are on the record.
func (s *EndToEndSuite) TestRecordingPausesFromOutsideAnAgentsTreeAndNotFromInside() {
	l := layoutOf(7)
	s.requireUnused(l.agent, l.child)
	byType, err := readFixtures(fixtureDir)
	s.Require().NoError(err)
	st := &stream{later: [][]byte{}}
	st.tree, err = agentStart(byType, pauseAgent, l)
	s.Require().NoError(err)
	socket := filepath.Join(s.socketDir(), "s")
	helper := s.startNetAgent()
	r := s.start(st, []string{pauseAgent, netAgent}, "--no-network", "--socket", socket)
	s.waitForState(r, health.StateRecording)

	refused := s.pauseFromInside(r, helper, socket)

	s.Equal("0", s.outside(r, "pause", "--for", "15m", "--socket", socket))
	s.waitForState(r, health.StatePaused)
	const ordinary, attack = "/usr/bin/true", "/usr/bin/pkill"
	st.later = [][]byte{
		s.execNow(byType["exec"][0], l, ordinary, "true"),
		s.execNow(byType["exec"][0], l, attack, "pkill", "dashcamd"),
	}
	s.sendLater(r, st)
	s.waitFor(func() bool { return s.ran(r, attack) }, func() string { return "the attack to be stored; dashcamd: " + r.logs() })
	s.False(s.ran(r, ordinary), "an event sent before the attack is left out")

	s.Equal("0", s.outside(r, "resume", "--socket", socket))
	s.waitForState(r, health.StateRecording)
	s.checkNotRecorded(r, refused.Session.ID)
	s.cli(r, "verify")
}

// pauseFromInside has helper, an agent, run dashcam pause, requires that it is refused, and returns
// the one event stored about it.
func (s *EndToEndSuite) pauseFromInside(r *run, helper *netAgentProc, socket string) event.Event {
	out := filepath.Join(s.T().TempDir(), "out")
	helper.do(strings.Join([]string{"run", out, filepath.Join(s.bin, "dashcam"), "pause", "--for", "15m", "--socket", socket}, " "))
	said, err := os.ReadFile(out) //nolint:gosec // the test's own temp folder
	s.Require().NoError(err)
	s.Contains(string(said), "the request comes from an agent session")

	var refused []event.Event
	s.waitFor(func() bool {
		refused, err = s.tryQuery(r, "--min-level", "CRITICAL")
		return err == nil && len(refused) > 0
	}, func() string { return "the refused request to be stored; dashcamd: " + r.logs() })
	s.Require().Len(refused, 1)
	s.Equal(event.KindLoggerPause, refused[0].Kind)
	s.Equal([]string{"R10-logger-tampering"}, refused[0].Rules)
	s.Require().NotNil(refused[0].Session)
	s.NotEqual(health.StatePaused, health.State(s.status(r).State))
	return refused[0]
}

// checkNotRecorded requires dashcam sessions to list one pause, with its end, in the session id.
func (s *EndToEndSuite) checkNotRecorded(r *run, id string) {
	var sessions []struct {
		ID          string `json:"id"`
		NotRecorded []struct {
			From time.Time `json:"from"`
			To   time.Time `json:"to"`
		} `json:"not_recorded"`
	}
	s.Require().NoError(json.Unmarshal([]byte(s.cli(r, "sessions", "--since", "400d", "--output", "json")), &sessions))
	for _, sess := range sessions {
		if sess.ID == id {
			s.Require().Len(sess.NotRecorded, 1)
			s.True(sess.NotRecorded[0].From.Before(sess.NotRecorded[0].To))
			return
		}
	}
	s.Fail("dashcam sessions does not list the session")
}

// outside runs dashcam with args as a process of launchd's, outside every agent's tree, and returns
// its exit status. The test may itself run in an agent's session, whose processes dashcamd refuses.
// The inner shell waits until its parent has exited before it runs dashcam.
func (s *EndToEndSuite) outside(r *run, args ...string) string {
	const detach = `(sh -c 'while [ "$(ps -o ppid= -p $$ | tr -d " ")" != 1 ]; do sleep 0.05; done
		"$@"; echo $? > "$STATUS.new"; mv "$STATUS.new" "$STATUS"' sh "$@" >"$STATUS.out" 2>&1 &)`
	status := filepath.Join(s.T().TempDir(), "status")
	args = slices.Concat([]string{"-c", detach, "sh", filepath.Join(s.bin, "dashcam")}, args)
	cmd := exec.CommandContext(s.T().Context(), "sh", args...) //nolint:gosec // the test's own build
	cmd.Env = append(os.Environ(), "HOME="+r.home, "STATUS="+status)
	s.Require().NoError(cmd.Run())
	var code []byte
	s.waitFor(func() bool {
		var err error
		code, err = os.ReadFile(status) //nolint:gosec // the test's own temp folder
		return err == nil
	}, func() string { return fmt.Sprintf("dashcam %v to end; dashcamd: %s", args, r.logs()) })
	return strings.TrimSpace(string(code))
}

// execNow is the child of l running exe with args now.
func (s *EndToEndSuite) execNow(base map[string]any, l layout, exe string, args ...string) []byte {
	m, err := parse(s.procLine(base, l.child, l.agent, exe))
	s.Require().NoError(err)
	m["time"] = time.Now().UTC().Format(time.RFC3339Nano)
	payload(m, "exec")["args"] = args
	return marshal(m)
}

// ran reports whether r stored an exec of exe.
func (s *EndToEndSuite) ran(r *run, exe string) bool {
	events, err := s.tryQuery(r, "--kind", "proc.exec")
	return err == nil && slices.ContainsFunc(events, func(ev event.Event) bool { return ev.Proc.Exe == exe })
}

func (s *EndToEndSuite) waitForState(r *run, want health.State) {
	s.waitFor(func() bool {
		rec, err := s.tryStatus(r)
		return err == nil && rec.State == string(want)
	}, func() string { return fmt.Sprintf("dashcamd to be %s; dashcamd: %s", want, r.logs()) })
}

// socketDir returns a new folder for a socket. A path under T.TempDir can be longer than the 104
// bytes macOS allows a socket.
func (s *EndToEndSuite) socketDir() string {
	dir, err := os.MkdirTemp("", "itest")
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(os.RemoveAll(dir)) })
	return dir
}
