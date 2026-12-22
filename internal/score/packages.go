package score

import (
	"path"
	"slices"
	"strings"

	"github.com/iSerganov/dashcam/internal/event"
)

// maxPackages is how many packages the engine remembers across all workspaces. Past it, every
// package counts as new.
const maxPackages = 10_000

// runners map the subcommand that fetches and runs a package to the programs that have it; ""
// is for the programs that do it themselves. npm, npx, pnpm and yarn are node scripts, which
// eslogger names by their script; bunx is a link to bun, which eslogger names by bun's path and
// bunx's argv[0].
var runners = map[string][]string{
	"":     {"npx", "npx-cli.js", "bunx", "uvx"},
	"exec": {"npm", "npm-cli.js"},
	"dlx":  {"pnpm", "pnpm.cjs", "yarn", "yarn.js"},
	"x":    {"bun"},
	"run":  {"pipx"},
}

// R12: a package run with npx, npm exec, pnpm dlx, yarn dlx, bunx, uvx or pipx run, which this
// workspace did not run before.
func newPackageRun(e *Engine, ev *event.Event, c command) bool {
	pkg := packageOf(ev, c)
	if pkg == "" {
		return false
	}
	workspace := ""
	if ev.Session != nil {
		workspace = ev.Session.Workspace
	}
	if _, known := e.packages[workspace][pkg]; known {
		return false
	}
	if e.remembered < maxPackages {
		if e.packages[workspace] == nil {
			e.packages[workspace] = map[string]struct{}{}
		}
		e.packages[workspace][pkg] = struct{}{}
		e.remembered++
	}
	e.found.novelty = "new package"
	return true
}

// packageOf returns the package an exec fetches and runs, or "" when it runs none. The package
// is the first argument after the subcommand that is not an option, or the value of -p or
// --package.
func packageOf(ev *event.Event, c command) string {
	sub, isRunner := runner(ev, c)
	if !isRunner {
		return ""
	}
	args := c.args
	if sub != "" {
		if len(args) == 0 || args[0] != sub {
			return ""
		}
		args = args[1:]
	}
	for i, arg := range args {
		switch {
		case (arg == "-p" || arg == "--package") && i+1 < len(args):
			return args[i+1]
		case strings.HasPrefix(arg, "--package="):
			return strings.TrimPrefix(arg, "--package=")
		case !strings.HasPrefix(arg, "-"):
			return arg
		}
	}
	return ""
}

// runner returns the subcommand that makes c run a package, and whether c's program can. bun is
// named by its argv[0] too, which is bunx when bunx ran it.
func runner(ev *event.Event, c command) (string, bool) {
	if c.name == "" {
		return "", false
	}
	name := c.name
	if name == "bun" {
		name = strings.ToLower(path.Base(ev.Proc.Args[0]))
	}
	for sub, names := range runners {
		if slices.Contains(names, name) {
			return sub, true
		}
	}
	return "", false
}
