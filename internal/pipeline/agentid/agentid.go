// Package agentid tells which AI coding agent a process is, from its code signature, its command
// name and the folder it was installed in.
package agentid

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/iSerganov/dashcam/internal/event"
)

// knownAgent is one row of the table of agents Dashcam recognizes.
type knownAgent struct {
	name   string
	vendor string
	// commands are the base names a process, its script or its first argument can carry.
	commands []string
	// signatures are the code signatures that vouch for a binary. Each pairs a signing ID, which
	// names the agent, with the Team ID that signed it. Both must match, since anyone can sign a
	// binary with any signing ID.
	signatures []signature
}

type signature struct {
	signingID string
	teamID    string
}

// agents is the table. Only the agents whose signature was recorded have signing IDs; the rest
// match by command name until their signatures are known.
var agents = []knownAgent{
	{
		name: "claude-code", vendor: "anthropic", commands: []string{"claude"},
		signatures: []signature{{signingID: "com.anthropic.claude-code", teamID: "Q6L2SF6YDW"}},
	},
	{name: "codex-cli", commands: []string{"codex"}},
	{name: "gemini-cli", commands: []string{"gemini"}},
	{name: "cursor", commands: []string{"cursor-agent"}},
	{name: "grok-cli", commands: []string{"grok"}},
	{name: "aider", commands: []string{"aider"}},
}

// versionDir is the folder an agent installs each release under, as in .../versions/2.1.337.
const versionDir = "versions"

var semver = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// Detector recognizes agents. The zero value knows only the table.
type Detector struct {
	extra []string
}

// New returns a Detector that also treats a process with one of the extra command names as an
// agent, named after the command, with no vendor and no signer.
func New(extraCommands []string) *Detector {
	return &Detector{extra: slices.Clone(extraCommands)}
}

// Identify returns the agent that p is, and false when it is none. script is the script a shebang
// line ran for p, as in "node /opt/bin/codex", or empty.
//
// A process whose signing ID and Team ID both match a table row is that agent, and Signer holds
// its Team ID. A process that only matches by command name, through its executable, its script
// or its first argument, is still that agent but has no Signer and no Vendor, so a record shows
// it was not verified. Version is read from the install path when it holds one.
func (d *Detector) Identify(p *event.Proc, script string) (event.Agent, bool) {
	if row := bySignature(p); row != nil {
		return agentOf(row, p, p.TeamID), true
	}
	names := []string{filepath.Base(p.Exe), filepath.Base(script), filepath.Base(firstArg(p.Args))}
	for i := range agents {
		if slices.ContainsFunc(names, func(n string) bool { return slices.Contains(agents[i].commands, n) }) {
			return agentOf(&agents[i], p, ""), true
		}
	}
	for _, n := range names {
		if n != "." && n != "" && slices.Contains(d.extra, n) {
			return event.Agent{Name: n, Version: versionOf(p.Exe)}, true
		}
	}
	return event.Agent{}, false
}

func bySignature(p *event.Proc) *knownAgent {
	if p.SigningID == "" || p.TeamID == "" {
		return nil
	}
	for i := range agents {
		if slices.Contains(agents[i].signatures, signature{signingID: p.SigningID, teamID: p.TeamID}) {
			return &agents[i]
		}
	}
	return nil
}

// agentOf describes row's agent for p. The vendor comes with the signer, since a command name
// alone does not show who made the binary.
func agentOf(row *knownAgent, p *event.Proc, signer string) event.Agent {
	a := event.Agent{Name: row.name, Version: versionOf(p.Exe), Signer: signer}
	if signer != "" {
		a.Vendor = row.vendor
	}
	return a
}

// versionOf returns the release folder's name when path sits under .../versions/<x.y.z>, and
// "" otherwise. It never runs the agent to ask.
func versionOf(path string) string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == versionDir && semver.MatchString(parts[i+1]) {
			return parts[i+1]
		}
	}
	return ""
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}
