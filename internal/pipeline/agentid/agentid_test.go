package agentid

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
)

type AgentIDSuite struct {
	suite.Suite
}

func TestAgentIDSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(AgentIDSuite))
}

const (
	claudeCode = "claude-code"
	myAgent    = "my-agent"
)

var (
	signingID = agents[0].signingIDs[0]
	teamID    = agents[0].teamIDs[0]
)

var identifyCases = []struct {
	name   string
	extra  []string
	proc   event.Proc
	script string
	want   event.Agent
	wantOK bool
}{
	{
		name:   "a signing ID and Team ID that match give the agent, its vendor, its signer and its version",
		proc:   event.Proc{Exe: "/Users/dev/.local/share/claude/versions/2.1.337", SigningID: signingID, TeamID: teamID},
		want:   event.Agent{Name: claudeCode, Version: "2.1.337", Vendor: "anthropic", Signer: teamID},
		wantOK: true,
	},
	{
		name:   "a matching signature wins over a command name that names another agent",
		proc:   event.Proc{Exe: "/opt/bin/codex", SigningID: signingID, TeamID: teamID},
		want:   event.Agent{Name: claudeCode, Vendor: "anthropic", Signer: teamID},
		wantOK: true,
	},
	{
		name:   "the right signing ID with another Team ID is found by name only, with no signer or vendor",
		proc:   event.Proc{Exe: "/Users/dev/bin/claude", SigningID: signingID, TeamID: "OTHERTEAM1"},
		want:   event.Agent{Name: claudeCode},
		wantOK: true,
	},
	{
		name:   "the right signing ID with another Team ID and no known name is no agent",
		proc:   event.Proc{Exe: "/Users/dev/bin/tool", SigningID: signingID, TeamID: "OTHERTEAM1"},
		wantOK: false,
	},
	{
		name:   "an unsigned binary named like an agent is found by name only",
		proc:   event.Proc{Exe: "/usr/local/bin/claude"},
		want:   event.Agent{Name: claudeCode},
		wantOK: true,
	},
	{
		name:   "a script agent is found by the base name of its script",
		proc:   event.Proc{Exe: "/opt/homebrew/bin/node", Args: []string{"node", "/opt/homebrew/bin/codex"}},
		script: "/opt/homebrew/bin/codex",
		want:   event.Agent{Name: "codex-cli"},
		wantOK: true,
	},
	{
		name:   "an agent is found by its first argument",
		proc:   event.Proc{Exe: "/usr/bin/env", Args: []string{"gemini", "--help"}},
		want:   event.Agent{Name: "gemini-cli"},
		wantOK: true,
	},
	{
		name:   "every table command names its agent",
		proc:   event.Proc{Exe: "/usr/local/bin/cursor-agent"},
		want:   event.Agent{Name: "cursor"},
		wantOK: true,
	},
	{
		name:   "an extra command is an agent named after the command",
		extra:  []string{myAgent},
		proc:   event.Proc{Exe: "/usr/local/bin/my-agent"},
		want:   event.Agent{Name: myAgent},
		wantOK: true,
	},
	{
		name:   "an extra command found in an install folder keeps the version",
		extra:  []string{myAgent},
		proc:   event.Proc{Exe: "/opt/my-agent/versions/1.4.0/my-agent"},
		want:   event.Agent{Name: myAgent, Version: "1.4.0"},
		wantOK: true,
	},
	{
		name:   "an unrelated process is no agent",
		proc:   event.Proc{Exe: "/bin/zsh", Args: []string{"zsh", "-c", "true"}},
		wantOK: false,
	},
	{
		name:   "a process with no executable and no arguments is no agent",
		proc:   event.Proc{},
		wantOK: false,
	},
	{
		name:   "an agent name that only appears inside another name is no agent",
		proc:   event.Proc{Exe: "/usr/local/bin/claude-notes"},
		wantOK: false,
	},
}

func (s *AgentIDSuite) TestIdentify() {
	for _, c := range identifyCases {
		s.Run(c.name, func() {
			got, ok := New(c.extra).Identify(&c.proc, c.script)
			s.Equal(c.wantOK, ok)
			s.Equal(c.want, got)
		})
	}
}

func (s *AgentIDSuite) TestVersionOf() {
	cases := []struct {
		name string
		path string
		want string
	}{
		{name: "the binary is named by its version", path: "/Users/dev/.local/share/claude/versions/2.1.337", want: "2.1.337"},
		{name: "the binary is inside the version folder", path: "/opt/agent/versions/10.0.2/bin/agent", want: "10.0.2"},
		{name: "a pre-release version", path: "/opt/agent/versions/3.0.0-beta.1/agent", want: "3.0.0-beta.1"},
		{name: "no versions folder", path: "/usr/local/bin/claude", want: ""},
		{name: "a versions folder with no version after it", path: "/opt/agent/versions/current/agent", want: ""},
		{name: "a version that is not x.y.z", path: "/opt/agent/versions/2.1/agent", want: ""},
		{name: "a version outside a versions folder", path: "/opt/agent/2.1.337/agent", want: ""},
		{name: "versions as the last part", path: "/opt/agent/versions", want: ""},
		{name: "no path", path: "", want: ""},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, versionOf(c.path))
		})
	}
}

func (s *AgentIDSuite) TestEveryRowHasAUniqueNameAndCommands() {
	names, commands := map[string]bool{}, map[string]bool{}
	for _, a := range agents {
		s.False(names[a.name], "duplicate name %s", a.name)
		names[a.name] = true
		s.NotEmpty(a.commands, "%s has no command", a.name)
		for _, c := range a.commands {
			s.False(commands[c], "duplicate command %s", c)
			commands[c] = true
		}
		s.Len(a.signingIDs, len(a.teamIDs), "%s: each signing ID needs a Team ID", a.name)
		if len(a.signingIDs) > 0 {
			s.NotEmpty(a.vendor, "%s is signed, so it has a vendor", a.name)
		}
	}
}
