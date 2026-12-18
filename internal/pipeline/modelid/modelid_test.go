package modelid_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/pipeline/modelid"
)

type ModelIDSuite struct {
	suite.Suite
}

func TestModelIDSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ModelIDSuite))
}

const (
	claudeCode = "claude-code"
	codexCLI   = "codex-cli"
	cursor     = "cursor"
	grokCLI    = "grok-cli"
	gpt        = "gpt-5.2"
	long       = "--model"
	short      = "-m"
	claude     = "claude"
	codex      = "codex"
	agentCmd   = "cursor-agent"
	auto       = "auto"
	unknown    = "mystery-1"
	anthropic  = "anthropic"
	openai     = "openai"
	xai        = "xai"
	opus       = "opus"
	projects   = "/Users/dev/.claude/projects/-Users-dev-src-app/"
	rollouts   = "/Users/dev/.codex/sessions/"
)

func (s *ModelIDSuite) TestSessionFile() {
	tests := []struct {
		name string
		path string
		want modelid.Kind
	}{
		{"a conversation file in a project folder is a claude file", projects + "6f1e2d3c.jsonl", modelid.KindClaude},
		{"a subagent file under a conversation folder is a subagent file",
			projects + "6f1e2d3c/subagents/agent-a1b2.jsonl", modelid.KindClaudeSubagent},
		{"a claude folder under another parent still matches", "/Volumes/work/home/.claude/projects/p/s.jsonl", modelid.KindClaude},
		{"a dated rollout file is a codex file", rollouts + "2026/12/17/rollout-2026-12-17T10-00-00-ab12.jsonl", modelid.KindCodex},
		{"a conversation file one folder too deep is not a session file", projects + "extra/6f1e2d3c.jsonl", modelid.KindNone},
		{"a jsonl straight in the projects folder is not a session file", "/Users/dev/.claude/projects/s.jsonl", modelid.KindNone},
		{"a subagent file without the agent- prefix is not a session file",
			projects + "6f1e2d3c/subagents/other.jsonl", modelid.KindNone},
		{"another folder under a conversation is not a subagent file",
			projects + "6f1e2d3c/tools/agent-a1b2.jsonl", modelid.KindNone},
		{"a file named only .jsonl is not a session file", projects + ".jsonl", modelid.KindNone},
		{"a file that is not jsonl is not a session file", projects + "6f1e2d3c.json", modelid.KindNone},
		{"a jsonl elsewhere in the claude folder is not a session file", "/Users/dev/.claude/history.jsonl", modelid.KindNone},
		{"a relative path is not a session file", ".claude/projects/p/s.jsonl", modelid.KindNone},
		{"a path with dot-dot is not a session file", projects + "../p/s.jsonl", modelid.KindNone},
		{"a rollout with a two-digit year is not a codex file", rollouts + "26/12/17/rollout-x.jsonl", modelid.KindNone},
		{"a rollout without its day folder is not a codex file", rollouts + "2026/12/rollout-x.jsonl", modelid.KindNone},
		{"a dated file without the rollout- prefix is not a codex file", rollouts + "2026/12/17/other.jsonl", modelid.KindNone},
		{"a codex file with a letter in its month is not a codex file", rollouts + "2026/1a/17/rollout-x.jsonl", modelid.KindNone},
	}
	for _, tt := range tests {
		s.Run(tt.name, func() {
			s.Equal(tt.want, modelid.SessionFile(tt.path))
		})
	}
}

func (s *ModelIDSuite) TestFlagModel() {
	tests := []struct {
		name  string
		agent string
		args  []string
		want  string
	}{
		{"a separate model flag gives the model", cursor, []string{agentCmd, long, gpt, "-p"}, gpt},
		{"a model flag with an equals sign gives the model", claudeCode, []string{claude, "--model=opus"}, opus},
		{"codex takes the short flag", codexCLI, []string{codex, short, "gpt-5.1-codex"}, "gpt-5.1-codex"},
		{"grok takes the short flag with an equals sign", grokCLI, []string{"grok", "-m=grok-4.7"}, "grok-4.7"},
		{"the last of repeated flags counts", codexCLI, []string{codex, short, "o3", long, gpt}, gpt},
		{"claude does not take the short flag", claudeCode, []string{claude, short, opus}, ""},
		{"a flag with no value gives nothing", cursor, []string{agentCmd, long}, ""},
		{"a flag right after the model flag is not its value", cursor, []string{agentCmd, long, "--print", "hi"}, ""},
		{"the end of options right after the short flag is not its value", codexCLI, []string{codex, short, "--", "x"}, ""},
		{"a prompt that starts with the model flag reads as one", claudeCode, []string{claude, "-p", "--model=gpt-5"}, "gpt-5"},
		{"a flag after the end of options gives nothing", codexCLI, []string{codex, "--", long, gpt}, ""},
		{"auto is not a model", cursor, []string{agentCmd, long, auto}, ""},
		{"a redacted value is not a model", cursor, []string{agentCmd, long, "<redacted>"}, ""},
		{"the program's own name is not a flag", cursor, []string{long, gpt}, ""},
		{"an agent without model flags gives nothing", "aider", []string{"aider", long, gpt}, ""},
		{"no flag gives nothing", claudeCode, []string{claude, "-p", "hello"}, ""},
	}
	for _, tt := range tests {
		s.Run(tt.name, func() {
			s.Equal(tt.want, modelid.FlagModel(tt.agent, tt.args))
		})
	}
}

func (s *ModelIDSuite) TestProvider() {
	tests := []struct {
		name  string
		model string
		agent string
		want  string
	}{
		{"a claude model is anthropic's", "claude-opus-5-5", "", anthropic},
		{"cursor's name for a claude model is anthropic's", "claude-4.6-sonnet-medium-thinking", cursor, anthropic},
		{"claude code's alias is anthropic's", opus, claudeCode, anthropic},
		{"cursor's short claude name is anthropic's", "sonnet-4", cursor, anthropic},
		{"a gpt model is openai's", gpt, cursor, openai},
		{"a codex model is openai's", "codex-mini", "", openai},
		{"an o-series model is openai's", "o4-mini", "", openai},
		{"a gemini model is google's", "gemini-3-pro", "", "google"},
		{"a grok model is xai's", "grok-4.6", cursor, xai},
		{"cursor's name for a grok model is xai's", "cursor-grok-4.5-high-fast", cursor, xai},
		{"cursor's own model is cursor's", "composer-2.5", cursor, "cursor"},
		{"the name decides in any case", "GPT-5.2", "", openai},
		{"the name wins over the agent", "gpt-5.2", claudeCode, openai},
		{"an unknown name from claude code is anthropic's", unknown, claudeCode, anthropic},
		{"an unknown name from codex is openai's", unknown, codexCLI, openai},
		{"an unknown name from grok is xai's", unknown, grokCLI, xai},
		{"an unknown name from cursor has no provider", unknown, cursor, ""},
		{"a name starting with o and a letter is not openai's", "orca-2", "", ""},
		{"an open-weight gpt model has no provider", "gpt-oss-120b", "", ""},
		{"an open-weight gpt model run by codex has no provider", "gpt-oss:20b", codexCLI, ""},
	}
	for _, tt := range tests {
		s.Run(tt.name, func() {
			s.Equal(tt.want, modelid.Provider(tt.model, tt.agent))
		})
	}
}

func (s *ModelIDSuite) TestHostProvider() {
	tests := []struct {
		name string
		host string
		want string
	}{
		{"anthropic's api", "api.anthropic.com", anthropic},
		{"openai's api", "api.openai.com", openai},
		{"xai's api", "api.x.ai", xai},
		{"google's model api", "generativelanguage.googleapis.com", "google"},
		{"a host in capitals with a trailing dot", "API.OpenAI.com.", openai},
		{"cursor's backend hides the provider", "api2.cursor.sh", ""},
		{"a maker's web site is not its api", "www.anthropic.com", ""},
		{"a subdomain of an api host is not the api", "x.api.openai.com", ""},
		{"no host", "", ""},
	}
	for _, tt := range tests {
		s.Run(tt.name, func() {
			s.Equal(tt.want, modelid.HostProvider(tt.host))
		})
	}
}

func (s *ModelIDSuite) TestValid() {
	tests := []struct {
		name  string
		model string
		want  bool
	}{
		{"a plain model name", "claude-opus-5-5", true},
		{"a name with a dot, colon, slash and at sign", "org/model:v1.2@2026", true},
		{"a name of 100 bytes", strings.Repeat("a", 100), true},
		{"a name of 101 bytes", strings.Repeat("a", 101), false},
		{"an empty name", "", false},
		{"the synthetic placeholder", "<synthetic>", false},
		{"default in any case", "Default", false},
		{auto, auto, false},
		{"a name with a space", "gpt 5", false},
		{"a name with an escape byte", "gpt\x1b[31m", false},
		{"a name with a non-ascii letter", "modèle", false},
		{"a name starting with a digit", "4o", true},
		{"a name starting with a dash", "-print", false},
		{"a name that is only a dot", ".", false},
		{"a name starting with a slash", "/model", false},
	}
	for _, tt := range tests {
		s.Run(tt.name, func() {
			s.Equal(tt.want, modelid.Valid(tt.model))
		})
	}
}
