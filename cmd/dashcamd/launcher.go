package main

import (
	"path"
	"slices"
	"strings"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/score"
)

// packageManagers are the programs whose scripts can start an agent.
var packageManagers = []string{"npm", "npx", "pnpm", "yarn", "bun"}

// npmWords are the arguments that make node a package manager or its install script, by their
// base name without a script extension, so postinstall.js and npm-cli.js count.
var npmWords = []string{"npm", "npm-cli", "npx-cli", "postinstall", "preinstall", "install"}

// extensionHosts are the editors' extension host processes. The process table cuts names to 16
// bytes, so they are matched by the executable's name.
var extensionHosts = []string{"Code Helper (Plugin)", "Cursor Helper (Plugin)"}

// launcherOf returns what started an agent, from its parents, nearest first. The nearest
// parent that is a package script, an extension host or cron decides.
func launcherOf(parents []proctree.Proc) score.Launcher {
	for _, p := range parents {
		name := p.Name
		if p.Exe != "" {
			name = path.Base(p.Exe)
		}
		args := make([]string, len(p.Args))
		for i, arg := range p.Args {
			args[i] = strings.TrimSuffix(path.Base(arg), path.Ext(arg))
		}
		switch {
		case slices.Contains(packageManagers, name),
			name == "node" && slices.ContainsFunc(args, func(arg string) bool { return slices.Contains(npmWords, arg) }):
			return score.LauncherPackageScript
		case slices.Contains(extensionHosts, name), slices.Contains(p.Args, "--type=extensionHost"):
			return score.LauncherExtensionHost
		case name == "cron":
			return score.LauncherCron
		}
	}
	return score.LauncherOther
}

// scoreSession returns what the scorer needs about the agent agentPID as its session opens: its
// command line, from the exec that opened the session or else from the process table, and what
// started it. Parents are read once, now: a short-lived launcher may be gone already.
func (r *recorder) scoreSession(agentPID int, opener *event.Event) score.Session {
	var s score.Session
	if r.lineage != nil {
		if lineage := r.lineage(agentPID); len(lineage) > 0 {
			s.Args, s.Launcher = lineage[0].Args, launcherOf(lineage[1:])
		}
	}
	if opener != nil && opener.Kind == event.KindProcExec && opener.Proc.PID == agentPID {
		s.Args = opener.Proc.Args
	}
	return s
}
