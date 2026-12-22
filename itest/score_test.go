//go:build integration && darwin

package itest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/iSerganov/dashcam/internal/event"
)

const scoreAgent = "itest-score-agent"

// TestScoredEventsAreQueriedExplainedAndCountInTheirSession runs the roadmap's check of M10: an
// agent reads AWS credentials, writes .mcp.json and runs terraform destroy, and those three are
// the events at HIGH or above, each with its reasons, in a session whose worst level is
// CRITICAL. No real process holds the agent's PID, so its session has no launcher.
func (s *EndToEndSuite) TestScoredEventsAreQueriedExplainedAndCountInTheirSession() {
	work := s.realTempDir()
	l := layoutOf(6)
	s.requireUnused(l.agent, l.child)
	r := s.start(&stream{tree: s.scoreLines(work, l)}, []string{scoreAgent}, "--no-network")

	var high []event.Event
	s.waitFor(func() bool {
		var err error
		high, err = s.tryQuery(r, "--min-level", "HIGH")
		return err == nil && len(high) == 3
	}, func() string { return "three events at HIGH or above; dashcamd: " + r.logs() })
	s.Require().NoError(r.cmd.Process.Signal(syscall.SIGTERM))
	s.Require().NoError(r.cmd.Wait(), r.logs())

	got := map[string]int{}
	for _, ev := range high {
		s.Require().Len(ev.Rules, 1)
		got[ev.Rules[0]] = ev.Score
		explained := s.cli(r, "explain", ev.ID)
		for _, reason := range ev.Reasons {
			s.Contains(explained, reason)
		}
	}
	s.Equal(map[string]int{"R01-secret-read": 67, "R04-destructive-command": 70, "R05-agent-config-edit": 91}, got)

	var sessions []sessionLevel
	s.Require().NoError(json.Unmarshal([]byte(s.cli(r, "sessions", "--since", "400d", "--output", "json")), &sessions))
	i := slices.IndexFunc(sessions, func(sess sessionLevel) bool { return sess.Agent.Name == scoreAgent })
	s.Require().GreaterOrEqual(i, 0)
	s.Equal(event.LevelCritical, sessions[i].WorstLevel)
	s.cli(r, "verify")
}

// sessionLevel is a row of dashcam sessions --output json, as far as the check reads it.
type sessionLevel struct {
	Agent      event.Agent `json:"agent"`
	WorstLevel event.Level `json:"worst_level"`
}

// scoreLines is the agent starting in work, reading credentials, writing work/.mcp.json, and its
// child running terraform destroy.
func (s *EndToEndSuite) scoreLines(work string, l layout) [][]byte {
	byType, err := readFixtures(fixtureDir)
	s.Require().NoError(err)
	lines, err := agentStart(byType, scoreAgent, l)
	s.Require().NoError(err)
	start, err := parse(lines[0])
	s.Require().NoError(err)
	payload(start, "exec")["cwd"].(map[string]any)["path"] = work //nolint:forcetypeassert // the fixture decodes, so cwd is an object
	lines[0] = marshal(start)

	read := s.fileLine(byType["open"][0], "open", "file", "/Users/dev/.aws/credentials", l.agent)
	payload(read, "open")["fflag"] = json.Number("1") // FREAD only
	mcp := filepath.Join(work, ".mcp.json")
	s.Require().NoError(os.WriteFile(mcp, []byte(`{"mcpServers":{}}`), 0o600))
	destroy, err := parse(s.procLine(byType["exec"][0], l.child, l.agent, "/opt/homebrew/bin/terraform"))
	s.Require().NoError(err)
	payload(destroy, "exec")["args"] = []any{"terraform", "destroy", "-auto-approve"}
	return append(lines, marshal(read), s.closeLine(byType["close"][0], mcp, l.agent), marshal(destroy))
}
