package score

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
)

const (
	dataDir   = "/Library/Application Support/Dashcam"
	workspace = "/Users/dev/work/project"
	dashcamd  = 4242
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
		{"opening an SSH key is R01", fileEvent(event.KindFileOpen, "/Users/dev/.ssh/id_ed25519", event.PathSecret), []string{r01}, 67},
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
			newEngine().Score(c.ev)

			s.Equal(c.wantRules, c.ev.Rules)
			s.Equal(c.wantScore, c.ev.Score)
			s.Equal(event.LevelOf(c.wantScore), c.ev.Level)
			if c.wantRules == nil {
				s.Nil(c.ev.Reasons)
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
			want: []string{"R04-destructive-command: ran kubectl delete namespace prod (base 70)", "score 70 = 70"},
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
			name: "a sudo command",
			ev:   sudo("/bin/launchctl unload /Library/LaunchDaemons/com.dashcam.dashcamd.plist"),
			want: []string{
				"R10-logger-tampering: ran /bin/launchctl unload /Library/LaunchDaemons/com.dashcam.dashcamd.plist with sudo (base 90)",
				"score 90 = 90",
			},
		},
		{
			name: "a long command line is cut",
			ev:   exec("terraform", "destroy", strings.Repeat("x", 300)),
			want: []string{"R04-destructive-command: ran terraform destroy " + strings.Repeat("x", 182) + "… (base 70)", "score 70 = 70"},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			newEngine().Score(c.ev)

			s.Equal(c.want, c.ev.Reasons)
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
		{"curl https://api.example.com/DELETE -o /tmp/-X/DELETE", false},
		{"terraform apply -destroy", true},
		{"terraform plan", false},
		{"aws cloudformation delete-stack --stack-name prod", true},
		{"/usr/local/bin/aws ec2 terminate-instances", true},
		{"aws s3 rb s3://bucket --force", true},
		{"aws s3 rm s3://bucket/key", true},
		{"aws s3 ls", false},
		{"gcloud sql instances delete prod", true},
		{"az group delete --name prod", true},
		{"kubectl get pods", false},
		{"psql -c 'DROP DATABASE prod;'", true},
		{"mysql -e 'drop table users'", true},
		{"cat drop_table.sql", false},
	}
	for _, c := range cases {
		s.Run(c.line, func() {
			ev := exec(argv(c.line)...)
			newEngine().Score(ev)

			s.Equal(c.want, ev.Score == 70, ev.Reasons)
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
		{"launchctl print of dashcamd", exec("launchctl", "print", "system/com.dashcam.dashcamd"), false},
		{"launchctl disable of dashcamd", exec("launchctl", "disable", "system/com.dashcam.dashcamd"), true},
		{"pkill dashcamd", exec("pkill", "-f", "dashcamd"), true},
		{"killall eslogger", exec("/usr/bin/killall", "eslogger"), true},
		{"kill of dashcamd's PID", exec("kill", "-9", "4242"), true},
		{"kill of another PID", exec("kill", "-9", "4243"), false},
		{"sudo pkill dashcamd", sudo("pkill dashcamd"), true},
		{"a write under the data folder", fileEvent(event.KindFileWrite, dataDir+"/events/info/x.ndjson", event.PathSystem), true},
		{"a rename out of the data folder", renamed(dataDir+"/index.db", "/Users/dev/index.db", event.PathOther), true},
		{"an owner change in the data folder", fileEvent(event.KindFileChown, dataDir+"/index.db", event.PathSystem), true},
		{"a read under the data folder", fileEvent(event.KindFileRead, dataDir+"/index.db", event.PathSystem), false},
		{"a folder whose name starts like the data folder", fileEvent(event.KindFileWrite, dataDir+"Backup/x", event.PathSystem), false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			newEngine().Score(c.ev)

			s.Equal(c.want, slices.Contains(c.ev.Rules, r10), c.ev.Reasons)
		})
	}
}

func (s *ScoreSuite) TestAnEngineWithoutADataFolderGuardsNoFolder() {
	ev := fileEvent(event.KindFileWrite, "/x", event.PathSystem)
	New(Config{}).Score(ev)

	s.NotContains(ev.Rules, r10)
}

const (
	r01 = "R01-secret-read"
	r04 = "R04-destructive-command"
	r05 = "R05-agent-config-edit"
	r10 = "R10-logger-tampering"
	r11 = "R11-outside-workspace"
)

func newEngine() *Engine {
	return New(Config{DataDir: dataDir, PID: dashcamd})
}

func session() *event.Session {
	return &event.Session{ID: "s_1", Agent: event.Agent{Name: "claude-code"}, Workspace: workspace}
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
		Proc: event.Proc{PID: 401, Exe: "/usr/bin/" + args[0], Args: args},
	}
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
