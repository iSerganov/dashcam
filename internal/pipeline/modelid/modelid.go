// Package modelid names the model and provider behind an agent from what dashcamd already sees:
// the paths of the agent's session files, its command line and the API hosts it connects to. It
// reads nothing itself.
package modelid

import (
	"path"
	"strings"
)

// Kind is the layout of an agent's session file.
type Kind int

// The session-file layouts modelid recognizes. KindNone is any other path.
const (
	KindNone Kind = iota
	KindClaude
	KindClaudeSubagent
	KindCodex
)

const (
	anthropic = "anthropic"
	openai    = "openai"
	google    = "google"
	xai       = "xai"
	cursor    = "cursor"

	maxName = 100

	openWeight = "gpt-oss"

	longFlag  = "--model"
	shortFlag = "-m"
)

// agentProviders gives the provider of an agent that only talks to its maker's models.
var agentProviders = map[string]string{
	"claude-code": anthropic,
	"codex-cli":   openai,
	"grok-cli":    xai,
}

// modelFlags lists the flags each agent takes its model from, as given on its command line.
var modelFlags = map[string][]string{
	"claude-code": {longFlag},
	"codex-cli":   {longFlag, shortFlag},
	"cursor":      {longFlag},
	"grok-cli":    {longFlag, shortFlag},
}

// apiHosts are the model APIs whose host names the provider.
var apiHosts = map[string]string{
	"api.anthropic.com":                 anthropic,
	"api.openai.com":                    openai,
	"api.x.ai":                          xai,
	"generativelanguage.googleapis.com": google,
}

// prefixes map the start of a model name to its provider, first match wins. Cursor names some
// models without the maker's prefix, and puts its own in front of Grok's.
var prefixes = []struct{ prefix, provider string }{
	{"cursor-grok-", xai},
	{"claude-", anthropic},
	{"sonnet", anthropic},
	{"opus", anthropic},
	{"haiku", anthropic},
	{"gpt-", openai},
	{"codex-", openai},
	{"gemini-", google},
	{"grok-", xai},
	{"composer-", cursor},
}

// SessionFile tells which agent's session-file layout path has. A Claude Code file is
// .../.claude/projects/<project>/<session>.jsonl, and a subagent's is
// .../.claude/projects/<project>/<session>/subagents/agent-<id>.jsonl. A Codex CLI file is
// .../.codex/sessions/<yyyy>/<mm>/<dd>/rollout-<id>.jsonl.
func SessionFile(p string) Kind {
	if !strings.HasSuffix(p, ".jsonl") || !path.IsAbs(p) || path.Clean(p) != p {
		return KindNone
	}
	if rest, ok := after(p, "/.claude/projects/"); ok {
		return claudeKind(strings.Split(rest, "/"))
	}
	if rest, ok := after(p, "/.codex/sessions/"); ok {
		return codexKind(strings.Split(rest, "/"))
	}
	return KindNone
}

// FlagModel returns the model agent was asked to use on its command line, args with the program
// first, or "" when it names none. When the flag repeats, the last one counts, as in the agents'
// own parsers. Arguments after "--" are not the agent's flags. A flag's value is not told apart
// from a flag, so a prompt that starts with "--model=" reads as one.
func FlagModel(agent string, args []string) string {
	flags := modelFlags[agent]
	if len(flags) == 0 || len(args) < 2 {
		return ""
	}
	var model string
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		for _, f := range flags {
			switch {
			case arg == f && i+1 < len(args):
				i++
				model = args[i]
			case strings.HasPrefix(arg, f+"="):
				model = arg[len(f)+1:]
			}
		}
	}
	if !Valid(model) {
		return ""
	}
	return model
}

// Provider returns the provider of the model name, which agent was using. The name decides when
// it can; otherwise an agent that only talks to its maker's models gives the provider. It returns
// "" when neither tells, and for open-weight models, which run anywhere, Codex's --oss mode
// running them on the Mac itself.
func Provider(name, agent string) string {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, openWeight) {
		return ""
	}
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p.prefix) {
			return p.provider
		}
	}
	if len(lower) > 1 && lower[0] == 'o' && isDigit(lower[1]) {
		return openai
	}
	return agentProviders[agent]
}

// HostProvider returns the provider whose model API host is, or "" for any other host.
func HostProvider(host string) string {
	return apiHosts[strings.TrimSuffix(strings.ToLower(host), ".")]
}

// Valid reports whether name can be a model's name. Names end up in the index and on a terminal,
// so only letters, digits and . _ : / @ - are allowed, up to 100 bytes, and the first must be a
// letter or a digit, which also keeps a flag that follows --model from reading as its value.
// Placeholders that stand for no particular model, such as "default", are not names.
func Valid(name string) bool {
	if name == "" || len(name) > maxName || !alnum(name[0]) {
		return false
	}
	switch strings.ToLower(name) {
	case "auto", "default":
		return false
	}
	for i := range len(name) {
		if !nameByte(name[i]) {
			return false
		}
	}
	return true
}

// claudeKind tells the layout of the path parts below .claude/projects.
func claudeKind(parts []string) Kind {
	switch {
	case len(parts) == 2 && parts[1] != ".jsonl":
		return KindClaude
	case len(parts) == 4 && parts[2] == "subagents" && strings.HasPrefix(parts[3], "agent-"):
		return KindClaudeSubagent
	}
	return KindNone
}

// codexKind tells the layout of the path parts below .codex/sessions.
func codexKind(parts []string) Kind {
	if len(parts) == 4 && digits(parts[0], 4) && digits(parts[1], 2) && digits(parts[2], 2) &&
		strings.HasPrefix(parts[3], "rollout-") {
		return KindCodex
	}
	return KindNone
}

// after returns what follows the first marker in p, when anything does.
func after(p, marker string) (string, bool) {
	i := strings.Index(p, marker)
	if i < 0 || i+len(marker) == len(p) {
		return "", false
	}
	return p[i+len(marker):], true
}

func digits(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := range len(s) {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func alnum(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || isDigit(b) }

func nameByte(b byte) bool { return alnum(b) || strings.IndexByte("._:/@-", b) >= 0 }
