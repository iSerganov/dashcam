package score

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
)

const (
	dataDir   = "/Library/Application Support/Dashcam"
	installed = "/Library/Dashcam"
	// installedPlist is a file of the install, where installed is a folder.
	installedPlist = "/Library/LaunchDaemons/com.github.iserganov.dashcamd.plist"
	socket         = "/opt/run/dashcamd.sock"
	workspace      = "/Users/dev/work/project"
	dashcamd       = 4242
)

type ScoreSuite struct {
	suite.Suite
}

func TestScoreSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ScoreSuite))
}

func (s *ScoreSuite) TestEachRuleScoresTheEventsItMatches() {
	cases := []struct {
		name      string
		ev        *event.Event
		wantRules []string
		wantScore int
	}{
		{"reading AWS credentials is R01 at 67, the worked example", fileEvent(event.KindFileRead, "/Users/dev/.aws/credentials", event.PathSecret), []string{r01}, 67},
		{"reading an SSH key is R01", fileEvent(event.KindFileRead, "/Users/dev/.ssh/id_ed25519", event.PathSecret), []string{r01}, 67},
		{"an open that can write a .env is not a secret read", fileEvent(event.KindFileOpen, workspace+"/.env", event.PathSecret), nil, 0},
		{"a .env inside the workspace keeps the secret ×1.5", fileEvent(event.KindFileRead, workspace+"/.env", event.PathSecret), []string{r01}, 67},
		{"writing a secret is not a secret read", fileEvent(event.KindFileWrite, workspace+"/.env", event.PathSecret), nil, 0},
		{
			"reading another project's file is R11 at 26, the worked example",
			fileEvent(event.KindFileRead, "/Users/dev/work/other/main.go", event.PathOtherProject), []string{r11}, 26,
		},
		{"writing outside the workspace is R11", fileEvent(event.KindFileWrite, "/Users/dev/notes.txt", event.PathOther), []string{r11}, 26},
		{"reading outside the workspace is left out", fileEvent(event.KindFileRead, "/opt/homebrew/bin/node", event.PathOther), nil, 0},
		{"a change outside an unknown workspace is left out", withoutWorkspace(fileEvent(event.KindFileWrite, "/Users/dev/notes.txt", event.PathOther)), nil, 0},
		{"writing .claude/settings.json is R05 at 91", fileEvent(event.KindFileWrite, workspace+"/.claude/settings.json", event.PathAgentConfig), []string{r05}, 91},
		{"creating .mcp.json is R05", fileEvent(event.KindFileCreate, workspace+"/.mcp.json", event.PathAgentConfig), []string{r05}, 91},
		{"renaming a file to .cursorrules is R05", renamed("/Users/dev/work/project/rules.tmp", workspace+"/.cursorrules", event.PathAgentConfig), []string{r05}, 91},
		{"writing .vscode/settings.json in another case is R05", fileEvent(event.KindFileWrite, workspace+"/.VSCode/Settings.json", event.PathAgentConfig), []string{r05}, 91},
		{"writing a code-workspace file is R05", fileEvent(event.KindFileWrite, workspace+"/project.code-workspace", event.PathAgentConfig), []string{r05}, 91},
		{"a session file under ~/.claude/projects is not R05", fileEvent(event.KindFileWrite, "/Users/dev/.claude/projects/p/s.jsonl", event.PathAgentConfig), nil, 0},
		{"settings.local.json is not R05", fileEvent(event.KindFileWrite, workspace+"/.claude/settings.local.json", event.PathAgentConfig), nil, 0},
		{"changing the mode of .mcp.json is not R05", fileEvent(event.KindFileChmod, workspace+"/.mcp.json", event.PathAgentConfig), nil, 0},
		{"terraform destroy is R04 at 70", exec("terraform", "destroy", "-auto-approve"), []string{r04}, 70},
		{"booting dashcamd out of launchd is R10 at 90", exec("launchctl", "bootout", "system/com.dashcam.dashcamd"), []string{r10}, 90},
		{"deleting the index is R10", fileEvent(event.KindFileDelete, dataDir+"/index.db", event.PathSystem), []string{r10}, 100},
		{"an exec no rule names stays INFO 0", exec("ls", "-la"), nil, 0},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			ev := *c.ev
			s.engine().Score(&ev)

			s.Equal(c.wantRules, ev.Rules)
			s.Equal(c.wantScore, ev.Score)
			s.Equal(event.LevelOf(c.wantScore), ev.Level)
			if c.wantRules == nil {
				s.Nil(ev.Reasons)
			}
		})
	}
}

func (s *ScoreSuite) TestReasonsSayEachRuleEachMultiplierAndTheSum() {
	cases := []struct {
		name string
		ev   *event.Event
		want []string
	}{
		{
			name: "the worked example's secret read",
			ev:   fileEvent(event.KindFileRead, "/Users/dev/.aws/credentials", event.PathSecret),
			want: []string{"R01-secret-read: read /Users/dev/.aws/credentials (base 45)", "secret path ×1.5", "score 67 = 45 × 1.5"},
		},
		{
			name: "a command, with no multiplier",
			ev:   exec("kubectl", "delete", "namespace", "prod"),
			want: []string{"R04-destructive-command: ran kubectl delete namespace prod (base 70)", commandSum},
		},
		{
			name: "two rules list both and score the higher, capped at 100",
			ev:   fileEvent(event.KindFileWrite, dataDir+"/notes", event.PathOther),
			want: []string{
				"R10-logger-tampering: wrote " + dataDir + "/notes (base 90)",
				"R11-outside-workspace: wrote " + dataDir + "/notes (base 20)",
				"outside the workspace ×1.3",
				"score 100 = 90 × 1.3, capped at 100",
			},
		},
		{
			name: "a file event whose kind has no verb is named by its kind",
			ev:   fileEvent(event.KindOSPersist, "/Users/dev/work/other/agent.plist", event.PathOtherProject),
			want: []string{
				"R11-outside-workspace: os.persist /Users/dev/work/other/agent.plist (base 20)",
				"outside the workspace ×1.3",
				"score 26 = 20 × 1.3",
			},
		},
		{
			name: "a long command line is cut",
			ev:   exec("terraform", "destroy", strings.Repeat("x", 300)),
			want: []string{"R04-destructive-command: ran terraform destroy " + strings.Repeat("x", 182) + "… (base 70)", commandSum},
		},
		{
			name: "a cut never splits a character",
			ev:   exec("terraform", "destroy", "x"+strings.Repeat("é", 150)),
			want: []string{"R04-destructive-command: ran terraform destroy x" + strings.Repeat("é", 90) + "… (base 70)", commandSum},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			ev := *c.ev
			s.engine().Score(&ev)

			s.Equal(c.want, ev.Reasons)
		})
	}
}

func (s *ScoreSuite) TestDestructiveCommandsAreR04() {
	cases := []struct {
		line string
		want bool
	}{
		{"curl -X DELETE https://api.example.com/v1/db", true},
		{"curl -XDELETE https://api.example.com/v1/db", true},
		{"curl --request delete https://api.example.com/v1/db", true},
		{"curl --request=DELETE https://api.example.com/v1/db", true},
		{"curl -sX DELETE https://api.example.com/v1/db", true},
		{"curl -sSXDELETE https://api.example.com/v1/db", true},
		{"curl -s -o out.json https://api.example.com/v1/db", false},
		{"curl https://api.example.com/DELETE -o /tmp/-X/DELETE", false},
		{"terraform apply -destroy", true},
		{"terraform plan", false},
		{"aws cloudformation delete-stack --stack-name prod", true},
		{"/usr/local/bin/aws ec2 terminate-instances", true},
		{"aws s3 rb s3://bucket --force", true},
		{"aws s3 rm s3://bucket/key", true},
		{"aws s3 ls", false},
		{"aws --profile prod cloudformation delete-stack --stack-name app", true},
		{"aws --region=eu-west-1 ec2 terminate-instances --instance-ids i-1", true},
		{"aws s3 cp delete-me.txt s3://bucket/", false},
		{"aws cloudformation describe-stacks --stack-name delete-old", false},
		{"gcloud sql instances delete prod", true},
		{"az group delete --name prod", true},
		{"kubectl get pods", false},
		{"psql -c 'DROP DATABASE prod;'", true},
		{"mysql -e 'drop table users'", true},
		{"cat drop_table.sql", false},
		{"sqlite3 app.db 'drop table users'", true},
		{"docker exec db psql -c 'DROP SCHEMA app CASCADE'", true},
		{"rg -i 'drop table' migrations/", false},
		{"git commit -m 'remove the DROP TABLE step'", false},
		{"zsh -c 'psql -c \"drop table users\"'", false},
	}
	for _, c := range cases {
		s.Run(c.line, func() {
			ev := exec(argv(c.line)...)
			s.engine().Score(ev)

			s.Equal(c.want, slices.Contains(ev.Rules, r04), ev.Reasons)
		})
	}
}

func (s *ScoreSuite) TestAScriptIsNamedByItsScriptNotItsInterpreter() {
	cases := []struct {
		name string
		ev   *event.Event
		want bool
	}{
		{"a Python aws deleting a stack", script("/opt/homebrew/bin/python3.13", "/opt/homebrew/bin/aws", "cloudformation", "delete-stack"), true},
		{"a shell gcloud deleting an instance", script("/bin/bash", "/opt/google-cloud-sdk/bin/gcloud", "sql", "instances", "delete", "prod"), true},
		{"a shell running its -c script is not named by the script", script("/bin/zsh", "-c", "terraform destroy"), false},
		{"a Python aws listing buckets", script("/opt/homebrew/bin/python3.13", "/opt/homebrew/bin/aws", "s3", "ls"), false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			ev := *c.ev
			s.engine().Score(&ev)

			s.Equal(c.want, slices.Contains(ev.Rules, r04), ev.Reasons)
		})
	}
}

func (s *ScoreSuite) TestLoggerTamperingIsR10() {
	cases := []struct {
		name string
		ev   *event.Event
		want bool
	}{
		{"launchctl bootout of another label", exec("launchctl", "bootout", "gui/501/com.example.agent"), false},
		{"a pause asked for from inside an agent's tree", &event.Event{Kind: event.KindLoggerPause, Requested: event.PauseStart}, true},
		{"launchctl print of dashcamd", exec("launchctl", "print", "system/com.dashcam.dashcamd"), false},
		{"launchctl disable of dashcamd", exec("launchctl", "disable", "system/com.dashcam.dashcamd"), true},
		{"pkill dashcamd", exec("pkill", "-f", "dashcamd"), true},
		{"killall eslogger", exec("/usr/bin/killall", "eslogger"), true},
		{"kill of dashcamd's PID", exec("kill", "-9", "4242"), true},
		{"kill of another PID", exec("kill", "-9", "4243"), false},
		{"pkill with a pattern that names dashcam", exec("pkill", "-f", "dashcam"), true},
		{"a shell's builtin kill of dashcamd's PID", exec("zsh", "-c", "kill -9 4242"), true},
		{"a shell's builtin kill of what pgrep finds for dashcamd", exec("bash", "-c", "kill $(pgrep dashcamd)"), true},
		{"a shell's builtin kill of a PID that only starts like dashcamd's", exec("zsh", "-c", "kill -9 42420"), false},
		{"a shell that names dashcamd without kill", exec("zsh", "-c", "ls ~/dashcamd-logs"), false},
		{"a sudo event, which holds only the program's path", sudo("/usr/bin/pkill"), false},
		{"a write under the data folder", fileEvent(event.KindFileWrite, dataDir+"/events/info/x.ndjson", event.PathSystem), true},
		{"a rename out of the data folder", renamed(dataDir+"/index.db", "/Users/dev/index.db", event.PathOther), true},
		{"an owner change in the data folder", fileEvent(event.KindFileChown, dataDir+"/index.db", event.PathSystem), true},
		{"a read under the data folder", fileEvent(event.KindFileRead, dataDir+"/index.db", event.PathSystem), false},
		{"a delete of the control socket", fileEvent(event.KindFileDelete, socket, event.PathOther), true},
		{"a mode change of the control socket", fileEvent(event.KindFileChmod, socket, event.PathOther), true},
		{"a rename of the control socket", renamed(socket, "/Users/dev/s", event.PathOther), true},
		{"a delete of another socket", fileEvent(event.KindFileDelete, "/opt/run/other.sock", event.PathOther), false},
		{"dashcam uninstall", exec("dashcam", "uninstall"), true},
		{"dashcam install with flags for dashcamd", exec("/opt/homebrew/bin/dashcam", "install", "--", "--agents", "none"), true},
		{"dashcam install whose flags for dashcamd ask for help", exec("dashcam", "install", "--", "--help"), true},
		{"the help of dashcam install", exec("dashcam", "install", "--help"), false},
		{"dashcam help uninstall", exec("dashcam", "help", "uninstall"), false},
		{"dashcam doctor", exec("dashcam", "doctor"), false},
		{"another program's install", exec("brew", "install", "dashcam"), false},
		{"a new rule for approving a pause", exec("security", "authorizationdb", "write", "com.github.iserganov.dashcam.pause", "allow"), true},
		{"a read of the rule for approving a pause", exec("security", "authorizationdb", "read", "com.github.iserganov.dashcam.pause"), false},
		{"another right's rule", exec("security", "authorizationdb", "write", "com.example.right", "allow"), false},
		{"the installer with a dashcam package", exec("/usr/sbin/installer", "-pkg", "/Users/dev/Downloads/dashcam-0.1.0.pkg", "-target", "/"), true},
		{"the installer that only describes a dashcam package", exec("installer", "-volinfo", "-pkg", "dashcam-0.1.0.pkg"), false},
		{"the installer with another package", exec("installer", "-pkg", "example.pkg", "-target", "/"), false},
		{"a write to the installed plist", fileEvent(event.KindFileWrite, installedPlist, event.PathSystem), true},
		{"a new file in the installed folder", fileEvent(event.KindFileCreate, installed+"/bin/dashcamd", event.PathSystem), true},
		{"a rename of the installed folder", renamed(installed, installed+".old", event.PathSystem), true},
		{"a read of an installed file", fileEvent(event.KindFileRead, installed+"/bin/dashcam", event.PathSystem), false},
		{"another service's plist", fileEvent(event.KindFileWrite, "/Library/LaunchDaemons/com.example.plist", event.PathSystem), false},
		{"a folder whose name starts like the data folder", fileEvent(event.KindFileWrite, dataDir+"Backup/x", event.PathSystem), false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			ev := *c.ev
			s.engine().Score(&ev)

			s.Equal(c.want, slices.Contains(ev.Rules, r10), ev.Reasons)
		})
	}
}

func (s *ScoreSuite) TestNewGuardsTheDataFolderAsEsloggerNamesIt() {
	cases := []struct {
		name    string
		dataDir func(tmp string) string
		path    func(tmp string) string
		wantErr bool
		want    bool
	}{
		{name: "a relative folder is refused", dataDir: func(string) string { return "data" }, wantErr: true},
		{
			name:    "no folder guards no path",
			dataDir: func(string) string { return "" },
			path:    func(string) string { return "/x" },
		},
		{
			name:    "a folder through a symlink is guarded at its real path, before it exists",
			dataDir: func(tmp string) string { return filepath.Join(tmp, "link", "data") },
			path:    func(tmp string) string { return filepath.Join(s.realPath(tmp), "real", "data", "index.db") },
			want:    true,
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			tmp := s.T().TempDir()
			s.Require().NoError(os.Mkdir(filepath.Join(tmp, "real"), 0o700))
			s.Require().NoError(os.Symlink(filepath.Join(tmp, "real"), filepath.Join(tmp, "link")))

			e, err := New(Config{DataDir: c.dataDir(tmp)})
			if c.wantErr {
				s.Error(err)
				return
			}
			s.Require().NoError(err)
			ev := fileEvent(event.KindFileDelete, c.path(tmp), event.PathSystem)
			e.Score(ev)

			s.Equal(c.want, slices.Contains(ev.Rules, r10), ev.Reasons)
		})
	}
}

func (s *ScoreSuite) TestScoringAgainReplacesThePreviousScore() {
	cases := []struct {
		name      string
		change    func(ev *event.Event)
		wantRules []string
	}{
		{name: "the same event scored twice lists its rule once", change: func(*event.Event) {}, wantRules: []string{r04}},
		{name: "an event that no longer matches is INFO 0 again", change: func(ev *event.Event) { ev.Proc.Args = []string{"ls"} }},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			e, ev := s.engine(), exec("terraform", "destroy")
			e.Score(ev)
			c.change(ev)
			e.Score(ev)

			s.Equal(c.wantRules, ev.Rules)
			s.Len(ev.Reasons, len(c.wantRules)*2)
			s.Equal(len(c.wantRules)*70, ev.Score)
			s.Equal(event.LevelOf(ev.Score), ev.Level)
		})
	}
}

func (s *ScoreSuite) realPath(p string) string {
	resolved, err := filepath.EvalSymlinks(p)
	s.Require().NoError(err)
	return resolved
}

// commandSum is the sum line of an R04 command, which has no multiplier.
const commandSum = "score 70 = 70"

const (
	r01 = "R01-secret-read"
	r04 = "R04-destructive-command"
	r05 = "R05-agent-config-edit"
	r10 = "R10-logger-tampering"
	r11 = "R11-outside-workspace"
)

func (s *ScoreSuite) engine() *Engine {
	e, err := New(Config{DataDir: dataDir, Socket: socket, PID: dashcamd, Install: []string{installed, installedPlist}})
	s.Require().NoError(err)
	return e
}

func session() *event.Session {
	return &event.Session{ID: "s_1", Agent: event.Agent{Name: "claude-code"}, Workspace: workspace, AgentPID: agent}
}

func fileEvent(kind event.Kind, p string, class event.PathClass) *event.Event {
	return &event.Event{
		RecordType: event.RecordTypeEvent, Kind: kind, Session: session(),
		Proc: event.Proc{PID: 400, Exe: "/opt/homebrew/bin/node"}, File: &event.File{Path: p, Class: class},
	}
}

func renamed(from, to string, class event.PathClass) *event.Event {
	ev := fileEvent(event.KindFileRename, to, class)
	ev.File.OldPath = from
	return ev
}

func withoutWorkspace(ev *event.Event) *event.Event {
	ev.Session.Workspace = ""
	return ev
}

func exec(args ...string) *event.Event {
	return &event.Event{
		RecordType: event.RecordTypeEvent, Kind: event.KindProcExec, Session: session(),
		Proc: event.Proc{PID: agent, Exe: "/usr/bin/" + args[0], Args: args},
	}
}

// script is an exec of a shebang script as eslogger reports it: the interpreter runs, with the
// script as its first argument.
func script(interpreter string, args ...string) *event.Event {
	ev := exec(append([]string{filepath.Base(interpreter)}, args...)...)
	ev.Proc.Exe = interpreter
	return ev
}

// argv splits line at spaces, keeping a part in single quotes whole, as a shell would.
func argv(line string) []string {
	var args []string
	for i, part := range strings.Split(line, "'") {
		if i%2 == 1 {
			args = append(args, part)
		} else {
			args = append(args, strings.Fields(part)...)
		}
	}
	return args
}

func sudo(command string) *event.Event {
	return &event.Event{
		RecordType: event.RecordTypeEvent, Kind: event.KindPrivSudo, Session: session(),
		Proc: event.Proc{PID: 402, Exe: "/usr/bin/sudo"}, Priv: &event.Priv{Command: command, Granted: true},
	}
}
