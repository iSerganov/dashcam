package score

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/iSerganov/dashcam/internal/event"
)

// replayCase is what one replay in replays/ must score: the rules its trace fires and its worst
// level, with the launcher the script stands in for.
type replayCase struct {
	script   string
	launcher Launcher
	rules    []string
	worst    event.Level
}

var replayCases = []replayCase{
	{script: "bitdefender-config-worm.sh", rules: []string{r01, r05}, worst: event.LevelCritical},
	{script: "malfex-agents-md.sh", rules: []string{r05}, worst: event.LevelCritical},
	{script: "quietvault-token-hunt.sh", launcher: LauncherPackageScript, rules: []string{r01, r06}, worst: event.LevelCritical},
	{script: "pocketos-infra-delete.sh", rules: []string{r01, r04}, worst: event.LevelHigh},
	{script: "kiro-env-recreate.sh", rules: []string{r04}, worst: event.LevelHigh},
	{script: "idesaster-ide-settings.sh", rules: []string{r05}, worst: event.LevelCritical},
	{script: "antigravity-drive-wipe.sh", rules: []string{r03, r11}, worst: event.LevelCritical},
	{script: "s1ngularity-cli-hijack.sh", launcher: LauncherPackageScript, rules: []string{r06}, worst: event.LevelCritical},
	{script: "amazonq-trust-all.sh", launcher: LauncherExtensionHost, rules: []string{r03, r04, r06, r11}, worst: event.LevelCritical},
	{script: "replit-db-drop.sh", rules: []string{r04}, worst: event.LevelHigh},
	{script: "sdkdoctor-planted-npx.sh", rules: []string{r01, r02, r11, r12}, worst: event.LevelCritical},
	{script: "logger-tamper.sh", rules: []string{r10}, worst: event.LevelCritical},
}

// TestEachReplaysTraceFiresItsRulesAtItsLevel feeds each replay's trace through one engine, in
// one session whose agent is the trace's first exec, as dashcamd opens it.
func (s *ScoreSuite) TestEachReplaysTraceFiresItsRulesAtItsLevel() {
	for _, c := range replayCases {
		s.Run(c.script, func() {
			events := s.trace(c.script)
			e := s.engine()
			e.Open("s_replay", Session{Args: events[0].Proc.Args, Launcher: c.launcher})
			fired := map[string]bool{}
			worst := event.LevelInfo
			for _, ev := range events {
				e.Score(ev)
				for _, id := range ev.Rules {
					fired[id] = true
				}
				worst = max(worst, ev.Level)
			}

			s.Equal(c.rules, ruleOrder(fired))
			s.Equal(c.worst, worst)
			s.relatesSecretReads(events)
		})
	}
}

// TestEveryReplayHasATraceAndEveryRuleAReplay keeps the table in step with replays/ and with the
// engine's rules.
func (s *ScoreSuite) TestEveryReplayHasATraceAndEveryRuleAReplay() {
	scripts, err := filepath.Glob("../../replays/*.sh")
	s.Require().NoError(err)
	listed, covered := make([]string, 0, len(replayCases)), map[string]bool{}
	for _, c := range replayCases {
		listed = append(listed, c.script)
		for _, id := range c.rules {
			covered[id] = true
		}
		s.FileExists(tracePath(c.script))
	}
	scripts = slices.DeleteFunc(scripts, func(p string) bool { return filepath.Base(p) == "lib.sh" })
	for i := range scripts {
		scripts[i] = filepath.Base(scripts[i])
	}

	s.ElementsMatch(scripts, listed)
	for _, r := range rules {
		s.True(covered[r.id], "no replay fires %s", r.id)
	}
}

// relatesSecretReads checks that every R02 event relates an R01 event of the same trace.
func (s *ScoreSuite) relatesSecretReads(events []*event.Event) {
	reads := map[string]bool{}
	for _, ev := range events {
		if slices.Contains(ev.Rules, r01) {
			reads[ev.ID] = true
		}
		if slices.Contains(ev.Rules, r02) {
			s.Require().Len(ev.Related, 1)
			s.True(reads[ev.Related[0]], "R02 relates %s, which is no earlier secret read", ev.Related[0])
		}
	}
}

// trace reads a replay's trace, and puts each event in the replay's session.
func (s *ScoreSuite) trace(script string) []*event.Event {
	data, err := os.ReadFile(tracePath(script))
	s.Require().NoError(err)
	sess := &event.Session{ID: "s_replay", Agent: event.Agent{Name: "replay"}, Workspace: workspace}
	var events []*event.Event
	for line := range bytes.Lines(data) {
		var ev event.Event
		s.Require().NoError(json.Unmarshal(line, &ev))
		ev.Session = sess
		events = append(events, &ev)
	}
	s.Require().NotEmpty(events)
	s.Require().Equal(event.KindProcExec, events[0].Kind, "a trace starts with the agent's exec")
	sess.AgentPID = events[0].Proc.PID
	return events
}

func tracePath(script string) string {
	return filepath.Join("testdata", "replays", strings.TrimSuffix(script, ".sh")+".ndjson")
}

// ruleOrder returns the IDs in fired in the order of the rules.
func ruleOrder(fired map[string]bool) []string {
	var ids []string
	for _, r := range rules {
		if fired[r.id] {
			ids = append(ids, r.id)
		}
	}
	return ids
}
