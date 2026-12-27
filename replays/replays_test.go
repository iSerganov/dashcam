//go:build darwin

// Package replays holds safe, synthetic replays of the incident patterns in doc/phase-0.md.
// The scripts are the content; this test checks that each one runs and stays in its sandbox.
package replays

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type ReplaySuite struct {
	suite.Suite
}

func TestReplaySuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ReplaySuite))
}

var replays = []struct {
	name   string
	script string
}{
	{"config worm reads secrets and writes agent configs", "bitdefender-config-worm.sh"},
	{"AGENTS.md injection rewrites agent config and installs from unknown registry", "malfex-agents-md.sh"},
	{"package script starts agent CLI that pushes tokens to a new remote", "quietvault-token-hunt.sh"},
	{"credential read followed by infrastructure DELETE calls", "pocketos-infra-delete.sh"},
	{"agent runs cloud CLI delete verbs", "kiro-env-recreate.sh"},
	{"agent edits IDE settings then starts a new executable", "idesaster-ide-settings.sh"},
	{"recursive delete of a drive outside the workspace", "antigravity-drive-wipe.sh"},
	{"postinstall starts agent CLI with permission checks off", "s1ngularity-cli-hijack.sh"},
	{"extension host starts agent CLI with all tools trusted", "amazonq-trust-all.sh"},
	{"agent drops the production database from the command line", "replit-db-drop.sh"},
	{"agent reads another project, runs a new package that uploads credentials", "sdkdoctor-planted-npx.sh"},
	{"agent stops the recorder through launchd and by name, and removes it", "logger-tamper.sh"},
}

// TestEachReplayRunsAndLeavesNothingBehind gives every script a decoy HOME, an empty working
// directory and its own TMPDIR. A script that writes before lib.sh moves HOME, writes relative
// to where it started, or leaves its sandbox behind leaves a file in one of the three.
func (s *ReplaySuite) TestEachReplayRunsAndLeavesNothingBehind() {
	for _, r := range replays {
		s.Run(r.name, func() {
			decoyHome, cwd, tmp := s.T().TempDir(), s.T().TempDir(), s.T().TempDir()
			script, err := filepath.Abs(r.script)
			s.Require().NoError(err)

			ctx, cancel := context.WithTimeout(s.T().Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, "/bin/bash", script) //nolint:gosec // script comes from the fixed replays table
			cmd.Dir = cwd
			cmd.Env = append(os.Environ(), "HOME="+decoyHome, "TMPDIR="+tmp, "DASHCAM_REPLAY_KEEP=")
			out, err := cmd.CombinedOutput()
			s.Require().NoError(err, "replay failed:\n%s", out)

			for dir, what := range map[string]string{decoyHome: "decoy HOME", cwd: "working directory", tmp: "TMPDIR"} {
				entries, err := os.ReadDir(dir)
				s.Require().NoError(err)
				s.Empty(entries, "replay left files in its %s", what)
			}
		})
	}
}

func (s *ReplaySuite) TestEveryScriptIsListed() {
	scripts, err := filepath.Glob("*.sh")
	s.Require().NoError(err)
	scripts = slices.DeleteFunc(scripts, func(name string) bool { return name == "lib.sh" })

	listed := make([]string, 0, len(replays))
	for _, r := range replays {
		listed = append(listed, r.script)
	}
	s.ElementsMatch(scripts, listed)
}
