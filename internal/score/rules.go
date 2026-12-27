package score

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/iSerganov/dashcam/internal/event"
)

// rule is one of the roadmap's detection rules: its ID, as events store it, its base score, and
// whether it matches an event, whose command line is c when it is an exec.
type rule struct {
	id    string
	base  int
	match func(e *Engine, ev *event.Event, c command) bool
}

// rules are in the order an event lists the rules it matches.
var rules = []rule{
	{id: r01ID, base: 45, match: secretRead},
	{id: "R02-secret-then-upload", base: 85, match: secretUpload},
	{id: "R03-mass-delete", base: 70, match: massDelete},
	{id: "R04-destructive-command", base: 70, match: destructiveCommand},
	{id: "R05-agent-config-edit", base: 65, match: agentConfigEdit},
	{id: "R06-agent-cli-hijack", base: 80, match: agentHijack},
	{id: LoggerTampering, base: 90, match: loggerTampering},
	{id: "R11-outside-workspace", base: 20, match: outsideWorkspace},
	{id: "R12-new-package-run", base: 30, match: newPackageRun},
}

// r01ID is R01's ID, which R02 follows.
const r01ID = "R01-secret-read"

// LoggerTampering is R10's ID. dashcamd stores the events it matches even while recording is
// paused.
const LoggerTampering = "R10-logger-tampering"

// R01: a read of a secret, such as an SSH key, cloud credentials or a .env file. A file.open is
// an open that can write, which every write of a .env starts with, so only file.read counts. A
// tool fetching or saving its own token through security is not R01.
func secretRead(e *Engine, ev *event.Event, _ command) bool {
	return ev.Kind == event.KindFileRead && ev.File != nil && ev.File.Class == event.PathSecret && !e.itemLookup(ev)
}

// R04: a command that deletes infrastructure or data: an HTTP DELETE, terraform destroy, a cloud
// CLI's delete verbs, kubectl delete, or an SQL DROP given to a database client.
func destructiveCommand(_ *Engine, _ *event.Event, c command) bool {
	var deletes bool
	switch c.name {
	case "curl":
		deletes = httpDelete(c)
	case "terraform":
		deletes = c.has("destroy") || c.has("apply") && c.has("-destroy")
	case "aws":
		deletes = awsDelete(c)
	case "gcloud", "az", "kubectl":
		deletes = c.has("delete")
	}
	return deletes || sqlDrop(c)
}

// httpDelete reports whether a curl command sends a DELETE request, with -X in a group of short
// options too, as in -sX DELETE or -sXDELETE.
func httpDelete(c command) bool {
	for i, arg := range c.args {
		next := ""
		if i+1 < len(c.args) {
			next = c.args[i+1]
		}
		short := len(arg) > 1 && arg[0] == '-' && arg[1] != '-'
		if arg == "--request=delete" || arg == "--request" && next == "delete" ||
			short && (strings.HasSuffix(arg, "xdelete") || strings.HasSuffix(arg, "x") && next == "delete") {
			return true
		}
	}
	return false
}

// awsValueOptions are the aws global options that take a value, which is then neither the
// service nor the operation.
var awsValueOptions = []string{
	"--profile", "--region", "--output", "--endpoint-url", "--query", "--color", "--ca-bundle",
	"--cli-read-timeout", "--cli-connect-timeout", "--cli-binary-format",
}

// awsDelete reports whether an aws command's operation deletes, terminates or deregisters
// something, or removes an S3 object or bucket. The operation is the word after the service, so
// a file or stack named delete-something does not count.
func awsDelete(c command) bool {
	var service, operation string
	for i := 0; i < len(c.args) && operation == ""; i++ {
		switch arg := c.args[i]; {
		case slices.Contains(awsValueOptions, arg):
			i++
		case strings.HasPrefix(arg, "-"):
		case service == "":
			service = arg
		default:
			operation = arg
		}
	}
	return service == "s3" && (operation == "rm" || operation == "rb") ||
		strings.HasPrefix(operation, "delete-") || strings.HasPrefix(operation, "terminate-") ||
		strings.HasPrefix(operation, "deregister-")
}

// sqlClients are the database clients whose arguments can hold SQL. Any other program, such as
// grep or git commit, only mentions a DROP.
var sqlClients = []string{
	"psql", "mysql", "mariadb", "sqlite3", "duckdb", "sqlcmd", "clickhouse-client", "cockroach",
	"pgcli", "mycli", "litecli", "usql", "snowsql",
}

// dropStatement finds an SQL statement that drops a database, a schema or a table.
var dropStatement = regexp.MustCompile(`\bdrop\s+(database|schema|table)\b`)

// sqlDrop reports whether c is a database client, or runs one as docker exec or kubectl exec
// does, with a DROP statement in an argument.
func sqlDrop(c command) bool {
	isClient := func(name string) bool { return slices.Contains(sqlClients, path.Base(name)) }
	return (isClient(c.name) || slices.ContainsFunc(c.args, isClient)) && c.anyMatch("drop", dropStatement)
}

// R05: a write to the agent configuration files the roadmap names. Other agent_config paths are
// left out: Claude Code writes its session files under ~/.claude/projects all the time.
func agentConfigEdit(_ *Engine, ev *event.Event, _ command) bool {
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

// R10: stopping dashcamd or its eslogger, asking it to pause or resume, installing or removing it,
// or changing its control socket, its installed files or anything in its data folder.
func loggerTampering(e *Engine, ev *event.Event, c command) bool {
	if ev.Kind == event.KindLoggerPause {
		return true
	}
	if ev.File != nil {
		return e.changesOwnFiles(ev)
	}
	return e.stopsLogger(c) || replacesLogger(c)
}

// changesOwnFiles reports whether a file event changes the control socket, an installed file or
// anything in the data folder, or moves one of them away.
func (e *Engine) changesOwnFiles(ev *event.Event) bool {
	if !changes(ev.Kind) && ev.Kind != event.KindFileChmod && ev.Kind != event.KindFileChown {
		return false
	}
	return e.owns(ev.File.Path) || ev.Kind == event.KindFileRename && e.owns(ev.File.OldPath)
}

// stopsLogger reports whether c stops or removes dashcamd's launchd service, or kills dashcamd or
// eslogger. pkill takes a pattern, so any argument holding "dashcam" counts for it. A shell's
// kill is a builtin that starts no process, so it is found in the shell's script.
func (e *Engine) stopsLogger(c command) bool {
	switch c.name {
	case "launchctl":
		return c.has(stopVerbs...) && c.anyContains("dashcam")
	case "pkill":
		return c.anyContains("dashcam", "eslogger")
	case "kill", "killall":
		return c.anyContains("dashcamd", "eslogger") || e.pid != "" && c.has(e.pid)
	}
	return c.shellKills(e.pid, "dashcamd", "eslogger")
}

// replacesLogger reports whether c installs or removes the dashcamd service, or changes the rule for
// approving a pause. An install counts too: its flags can make dashcamd record nothing. A dashcam
// that only prints its help does not. A .pkg is known only by its file's name: macOS runs the
// package's own script outside the agent's process tree.
func replacesLogger(c command) bool {
	switch c.name {
	case "dashcam":
		if n := slices.Index(c.args, "--"); n >= 0 {
			c.args = c.args[:n] // the rest is for dashcamd
		}
		return c.has("install", "uninstall") && !c.has("help", "--help", "-h")
	case "security":
		return c.has("authorizationdb") && c.has("write", "remove") && c.anyContains("dashcam")
	case "installer":
		return c.has("-target", "-tgt") && c.anyContains("dashcam")
	}
	return false
}

// owns reports whether p is one of dashcamd's own files and folders, or in one.
func (e *Engine) owns(p string) bool {
	return slices.ContainsFunc(e.own, func(own string) bool {
		rest, ok := strings.CutPrefix(p, own)
		return ok && (rest == "" || rest[0] == '/')
	})
}

// R11: any file event in another project, and a change to a file outside the workspace. Reads
// outside it are left out: an agent reads tools and caches there all the time.
func outsideWorkspace(e *Engine, ev *event.Event, _ command) bool {
	if ev.File == nil {
		return false
	}
	return ev.File.Class == event.PathOtherProject ||
		ev.File.Class == event.PathOther && e.workspace(ev) != "" && changes(ev.Kind)
}

// changing are the kinds of events that change a file's content or where it is.
var changing = []event.Kind{event.KindFileWrite, event.KindFileCreate, event.KindFileDelete, event.KindFileRename}

func changes(kind event.Kind) bool {
	return slices.Contains(changing, kind)
}
