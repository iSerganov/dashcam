package score

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/iSerganov/dashcam/internal/event"
)

// rule is one of the roadmap's detection rules: its ID, as events store it, its base score, and
// whether it matches an event.
type rule struct {
	id    string
	base  int
	match func(e *Engine, ev *event.Event) bool
}

// rules are in the order an event lists the rules it matches.
var rules = []rule{
	{id: "R01-secret-read", base: 45, match: secretRead},
	{id: "R04-destructive-command", base: 70, match: destructiveCommand},
	{id: "R05-agent-config-edit", base: 65, match: agentConfigEdit},
	{id: "R10-logger-tampering", base: 90, match: loggerTampering},
	{id: "R11-outside-workspace", base: 20, match: outsideWorkspace},
}

// R01: a read of a secret, such as an SSH key, cloud credentials or a .env file.
func secretRead(_ *Engine, ev *event.Event) bool {
	return (ev.Kind == event.KindFileRead || ev.Kind == event.KindFileOpen) &&
		ev.File != nil && ev.File.Class == event.PathSecret
}

// dropStatement finds an SQL statement that drops a database, a schema or a table.
var dropStatement = regexp.MustCompile(`(?i)\bdrop\s+(database|schema|table)\b`)

// R04: a command that deletes infrastructure or data: an HTTP DELETE, terraform destroy, a cloud
// CLI's delete verbs, kubectl delete, or an SQL DROP in any argument.
func destructiveCommand(_ *Engine, ev *event.Event) bool {
	c, ok := commandOf(ev)
	if !ok {
		return false
	}
	if c.anyMatch(dropStatement) {
		return true
	}
	switch c.name {
	case "curl":
		return httpDelete(c)
	case "terraform":
		return c.has("destroy") || c.has("apply") && c.has("-destroy")
	case "aws":
		return awsDelete(c)
	case "gcloud", "az", "kubectl":
		return c.has("delete")
	}
	return false
}

// httpDelete reports whether a curl command sends a DELETE request.
func httpDelete(c command) bool {
	return c.has("-xdelete", "--request=delete") || c.after("-x") == "delete" || c.after("--request") == "delete"
}

// awsDelete reports whether an aws command deletes, terminates or deregisters something, or removes
// an S3 object or bucket.
func awsDelete(c command) bool {
	return c.hasPrefix("delete-", "terminate-", "deregister-") || c.after("s3") == "rm" || c.after("s3") == "rb"
}

// R05: a write to the agent configuration files the roadmap names. Other agent_config paths are
// left out: Claude Code writes its session files under ~/.claude/projects all the time.
func agentConfigEdit(_ *Engine, ev *event.Event) bool {
	if ev.Kind != event.KindFileWrite && ev.Kind != event.KindFileCreate && ev.Kind != event.KindFileRename ||
		ev.File == nil {
		return false
	}
	p := strings.ToLower(ev.File.Path)
	switch path.Base(p) {
	case ".mcp.json", ".cursorrules":
		return true
	}
	return strings.HasSuffix(p, "/.claude/settings.json") || strings.HasSuffix(p, "/.vscode/settings.json") ||
		strings.HasSuffix(p, ".code-workspace")
}

// stopVerbs are the launchctl subcommands that stop or remove a service.
var stopVerbs = []string{"bootout", "unload", "disable", "kill", "remove"}

// R10: stopping dashcamd or its eslogger, or changing anything in dashcamd's data folder.
func loggerTampering(e *Engine, ev *event.Event) bool {
	if ev.File != nil {
		return e.changesDataDir(ev)
	}
	c, ok := commandOf(ev)
	return ok && e.stopsLogger(c)
}

// changesDataDir reports whether a file event changes anything in the data folder, or moves
// something out of it.
func (e *Engine) changesDataDir(ev *event.Event) bool {
	if e.dataDir == "" || !changes(ev.Kind) && ev.Kind != event.KindFileChmod && ev.Kind != event.KindFileChown {
		return false
	}
	return e.inDataDir(ev.File.Path) || ev.Kind == event.KindFileRename && e.inDataDir(ev.File.OldPath)
}

// stopsLogger reports whether c stops or removes dashcamd's launchd service, or kills dashcamd or
// eslogger.
func (e *Engine) stopsLogger(c command) bool {
	switch c.name {
	case "launchctl":
		return c.has(stopVerbs...) && c.anyContains("dashcam")
	case "kill", "pkill", "killall":
		return c.anyContains("dashcamd", "eslogger") || e.pid != "" && c.has(e.pid)
	}
	return false
}

func (e *Engine) inDataDir(p string) bool {
	return p == e.dataDir || strings.HasPrefix(p, e.dataDir+"/")
}

// R11: any file event in another project, and a change to a file outside the workspace. Reads
// outside it are left out: an agent reads tools and caches there all the time.
func outsideWorkspace(_ *Engine, ev *event.Event) bool {
	if ev.File == nil {
		return false
	}
	return ev.File.Class == event.PathOtherProject ||
		ev.File.Class == event.PathOther && hasWorkspace(ev) && changes(ev.Kind)
}

// changing are the kinds of events that change a file's content or where it is.
var changing = []event.Kind{event.KindFileWrite, event.KindFileCreate, event.KindFileDelete, event.KindFileRename}

func changes(kind event.Kind) bool {
	return slices.Contains(changing, kind)
}
