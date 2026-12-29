package eslogger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/event"
)

type DecodeSuite struct {
	suite.Suite
}

func TestDecodeSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(DecodeSuite))
}

const testProcess = `{"audit_token":{"pid":4100,"pidversion":77,"euid":501},"ppid":4000,` +
	`"executable":{"path":"/Users/dev/.local/bin/claude"},"signing_id":"com.example.claude","team_id":"Q7X2ZK4M9P"}`

// The eslogger event names the file cases use.
const (
	esOpen   = "open"
	esClose  = "close"
	esCreate = "create"
)

// testProc is testProcess as the decoder stores it.
var testProc = event.Proc{
	PID: 4100, PPID: 4000, Exe: "/Users/dev/.local/bin/claude",
	SigningID: "com.example.claude", TeamID: "Q7X2ZK4M9P", UID: 501,
}

// line builds an eslogger message from testProcess and one event, as eslogger prints them.
func line(name, payload string) []byte {
	return fmt.Appendf(nil, `{"time":"2026-11-28T19:52:18.872082834Z","global_seq_num":1219,`+
		`"process":%s,"event":{%q:%s}}`, testProcess, name, payload)
}

func (s *DecodeSuite) TestEnvelopeFillsTheEventAndRecord() {
	rec, stored, err := Decode(line("exit", `{"stat":0}`))
	s.Require().NoError(err)
	s.Require().True(stored)

	s.Equal(collect.Record{
		Event: event.Event{
			RecordType: event.RecordTypeEvent,
			Time:       time.Date(2026, 11, 28, 19, 52, 18, 872082834, time.UTC),
			Source:     Source,
			Kind:       event.KindProcExit,
			Proc:       procExited(0),
			Level:      event.LevelInfo,
		},
		Seq:        1219,
		PIDVersion: 77,
	}, rec)
}

// procExited is testProc with an exit of the given code and no run time.
func procExited(code int) event.Proc {
	p := testProc
	p.Exit = &event.Exit{Code: &code}
	return p
}

func (s *DecodeSuite) TestExitStatusIsACodeOrASignal() {
	withStart := func(payload string) []byte {
		return bytes.Replace(line("exit", payload), []byte(`"ppid":4000,`),
			[]byte(`"ppid":4000,"start_time":"2026-11-28T19:52:14.372082834Z",`), 1)
	}
	code := func(c int) *int { return &c }
	cases := []struct {
		name     string
		line     []byte
		wantExit *event.Exit
	}{
		{name: "exit 0 is code 0", line: line("exit", `{"stat":0}`), wantExit: &event.Exit{Code: code(0)}},
		{name: "exit 3 is code 3", line: line("exit", `{"stat":768}`), wantExit: &event.Exit{Code: code(3)}},
		{name: "exit 255 is code 255", line: line("exit", `{"stat":65280}`), wantExit: &event.Exit{Code: code(255)}},
		{name: "killed by signal 9 has the signal and no code", line: line("exit", `{"stat":9}`), wantExit: &event.Exit{Signal: 9}},
		{name: "killed by signal 6 with a core dump has the signal", line: line("exit", `{"stat":134}`), wantExit: &event.Exit{Signal: 6}},
		{name: "no stat gives no exit", line: line("exit", `{}`)},
		{
			name:     "a known start gives the run time to the millisecond",
			line:     withStart(`{"stat":0}`),
			wantExit: &event.Exit{Code: code(0), RunMS: 4500},
		},
		{
			name:     "a known start and no stat give the run time alone",
			line:     withStart(`{}`),
			wantExit: &event.Exit{RunMS: 4500},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			rec, stored, err := Decode(c.line)
			s.Require().NoError(err)
			s.Require().True(stored)
			s.Equal(event.KindProcExit, rec.Event.Kind)
			s.Equal(c.wantExit, rec.Event.Proc.Exit)
		})
	}
}

func (s *DecodeSuite) TestTheStartTimeIsTheActingProcessesOwn() {
	at := func(micro int) time.Time { return time.Date(2026, 11, 28, 19, 52, 18, micro*1000, time.UTC) }
	withStart := func(value string) []byte {
		return bytes.Replace(line("exit", `{"stat":0}`), []byte(`"ppid":4000,`),
			[]byte(`"ppid":4000,"start_time":`+value+`,`), 1)
	}
	cases := []struct {
		name      string
		line      []byte
		wantPID   int
		wantStart time.Time
		wantPV    int
	}{
		{
			name: "a fork stores the child, with the child's start time",
			line: fixtureLines(s.T(), "fork.ndjson")[0], wantPID: 71715, wantStart: at(881019), wantPV: 4443223,
		},
		{
			name: "the first exec of a process keeps the start time of the fork before it",
			line: fixtureLines(s.T(), "exec.ndjson")[1], wantPID: 71715, wantStart: at(881019), wantPV: 4443224,
		},
		{
			name: "a second exec of the same process has the same start time and a new pidversion",
			line: fixtureLines(s.T(), "exec.ndjson")[2], wantPID: 71715, wantStart: at(881019), wantPV: 4443225,
		},
		{
			name:      "a message with no start time leaves it zero",
			line:      line("exit", `{"stat":0}`),
			wantPID:   4100,
			wantStart: time.Time{},
			wantPV:    77,
		},
		{name: "an empty start time leaves it zero", line: withStart(`""`), wantPID: 4100, wantPV: 77},
		{name: "a null start time leaves it zero", line: withStart(`null`), wantPID: 4100, wantPV: 77},
		{name: "a start time that is not RFC 3339 leaves it zero", line: withStart(`"2026-11-28 19:52:18"`), wantPID: 4100, wantPV: 77},
		{name: "a start time that is not a string leaves it zero", line: withStart(`12345`), wantPID: 4100, wantPV: 77},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			rec, stored, err := Decode(c.line)
			s.Require().NoError(err)
			s.Require().True(stored)
			s.Equal(c.wantPID, rec.Event.Proc.PID)
			s.True(c.wantStart.Equal(rec.Start), "start %v, want %v", rec.Start, c.wantStart)
			s.Equal(c.wantPV, rec.PIDVersion)
		})
	}
}

func (s *DecodeSuite) TestProcessEvents() {
	cases := []struct {
		name           string
		event, payload string
		wantProc       event.Proc
		wantPIDVersion int
		wantScript     string
	}{
		{
			name:  "exec records the new image, its args and cwd, not the process that called exec",
			event: "exec",
			payload: `{"target":{"audit_token":{"pid":4100,"pidversion":78,"euid":501},"ppid":4000,` +
				`"executable":{"path":"/usr/bin/git"},"signing_id":"com.apple.git","team_id":null},` +
				`"args":["git","status"],"cwd":{"path":"/Users/dev/work"},"script":null,"env":["HOME=<redacted>"]}`,
			wantProc: event.Proc{
				PID: 4100, PPID: 4000, Exe: "/usr/bin/git", SigningID: "com.apple.git", UID: 501,
				Args: []string{"git", "status"}, Cwd: "/Users/dev/work",
			},
			wantPIDVersion: 78,
		},
		{
			name:  "exec of a shebang script keeps the script path apart from the interpreter, and redacts its args",
			event: "exec",
			payload: `{"target":{"audit_token":{"pid":4100,"pidversion":78,"euid":501},"ppid":4000,` +
				`"executable":{"path":"/usr/local/bin/node"}},"args":["node","/usr/local/bin/codex","--api-key=k3yv4lue"],` +
				`"cwd":{"path":"/Users/dev/work"},"script":{"path":"/usr/local/bin/codex"}}`,
			wantProc: event.Proc{
				PID: 4100, PPID: 4000, Exe: "/usr/local/bin/node", UID: 501,
				Args: []string{"node", "/usr/local/bin/codex", "--api-key=<redacted>"}, Cwd: "/Users/dev/work",
			},
			wantPIDVersion: 78,
			wantScript:     "/usr/local/bin/codex",
		},
		{
			name:  "fork records the child with the forking process as its parent",
			event: "fork",
			payload: `{"child":{"audit_token":{"pid":4101,"pidversion":79,"euid":501},"ppid":4100,` +
				`"executable":{"path":"/Users/dev/.local/bin/claude"},"team_id":"Q7X2ZK4M9P"}}`,
			wantProc: event.Proc{
				PID: 4101, PPID: 4100, Exe: "/Users/dev/.local/bin/claude", TeamID: "Q7X2ZK4M9P", UID: 501,
			},
			wantPIDVersion: 79,
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			rec, stored, err := Decode(line(c.event, c.payload))
			s.Require().NoError(err)
			s.Require().True(stored)
			s.Equal(c.wantProc, rec.Event.Proc)
			s.Equal(c.wantPIDVersion, rec.PIDVersion)
			s.Equal(c.wantScript, rec.Script)
		})
	}
}

func (s *DecodeSuite) TestOpenAndCloseEvents() {
	s.runFileCases([]fileCase{
		{
			name:       "open for reading only is a read",
			event:      esOpen,
			payload:    `{"fflag":1048577,"file":{"path":"/Users/dev/.aws/credentials"}}`,
			wantStored: true,
			wantKind:   event.KindFileRead,
			wantFile:   &event.File{Path: "/Users/dev/.aws/credentials"},
		},
		{
			name:       "open for writing is an open",
			event:      esOpen,
			payload:    `{"fflag":3,"file":{"path":"/Users/dev/work/main.go"}}`,
			wantStored: true,
			wantKind:   event.KindFileOpen,
			wantFile:   &event.File{Path: "/Users/dev/work/main.go"},
		},
		{
			name:       "close of a modified file is a write",
			event:      esClose,
			payload:    `{"modified":true,"target":{"path":"/Users/dev/work/main.go"}}`,
			wantStored: true,
			wantKind:   event.KindFileWrite,
			wantFile:   &event.File{Path: "/Users/dev/work/main.go"},
		},
		{
			name:    "close of an unmodified file is not stored",
			event:   esClose,
			payload: `{"modified":false,"target":{"path":"/Users/dev/work/main.go"}}`,
		},
	})
}

func (s *DecodeSuite) TestFileEventsKeepTheStatOfWhatTheyLeft() {
	const (
		path = "/Users/dev/work/a.go"
		file = `{"path":"` + path + `","stat":{"st_size":1432,"st_mode":33188,"st_uid":501,"st_gid":20,"st_ino":0}}`
	)
	stat := &event.FileStat{Size: 1432, Mode: 33188, UID: 501, GID: 20}
	cases := []struct {
		name           string
		event, payload string
		wantPath       string
		wantStat       *event.FileStat
	}{
		{"a read keeps the stat of the file it opened", esOpen, `{"fflag":1,"file":` + file + `}`, path, stat},
		{"an open for writing keeps the stat of the file it opened", esOpen, `{"fflag":3,"file":` + file + `}`, path, stat},
		{"a write keeps the stat of the file it wrote", "write", `{"target":` + file + `}`, path, stat},
		{"a close of a modified file keeps the stat it closed with", esClose, `{"modified":true,"target":` + file + `}`, path, stat},
		{
			"a create keeps the stat of the file it made, which eslogger reports as existing", esCreate,
			`{"destination_type":0,"destination":{"existing_file":` + file + `}}`, path, stat,
		},
		{
			"a create given as a new name has no stat, not the folder's", esCreate,
			`{"destination_type":1,"destination":{"new_path":{"dir":` + file + `,"filename":"b.go"}}}`, path + "/b.go", nil,
		},
		{"a delete has no stat, since it is of the file before it went", "unlink", `{"target":` + file + `}`, path, nil},
		{
			"a root-owned empty file keeps its zero size and owner", esOpen,
			`{"fflag":1,"file":{"path":"/private/etc/hosts","stat":{"st_size":0,"st_mode":33188,"st_uid":0,"st_gid":0}}}`,
			"/private/etc/hosts", &event.FileStat{Mode: 33188},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			rec, stored, err := Decode(line(c.event, c.payload))
			s.Require().NoError(err)
			s.Require().True(stored)
			s.Equal(&event.File{Path: c.wantPath, Stat: c.wantStat}, rec.Event.File)
		})
	}
}

func (s *DecodeSuite) TestACloseKeepsTheVersionOfTheFileItClosed() {
	rec, stored, err := Decode(line(esClose, `{"modified":true,"target":{"path":"/Users/dev/work/a.go","stat":`+
		`{"st_size":1432,"st_dev":16777232,"st_ino":4242,"st_mtimespec":"2026-11-27T18:07:41.250000000Z"}}}`))

	s.Require().NoError(err)
	s.Require().True(stored)
	mtime := time.Date(2026, 11, 27, 18, 7, 41, 250_000_000, time.UTC)
	s.Equal(&collect.FileVersion{Size: 1432, Dev: 16777232, Ino: 4242, Mtime: mtime}, rec.Version)
}

func (s *DecodeSuite) TestTruncatingOpensAndClosesAreMarked() {
	cases := []struct {
		name          string
		event, body   string
		wantTruncates bool
		wantFromClose bool
	}{
		{"an open with O_TRUNC truncates", esOpen, `{"fflag":1538,"file":{"path":"/Users/dev/work/a.go"}}`, true, false},
		{"an open for writing without O_TRUNC does not", esOpen, `{"fflag":2,"file":{"path":"/Users/dev/work/a.go"}}`, false, false},
		{"the close of a modified file is marked from close", esClose, `{"modified":true,"target":{"path":"/Users/dev/work/a.go"}}`, false, true},
		{"a write is not from a close", "write", `{"target":{"path":"/Users/dev/work/a.go"}}`, false, false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			rec, stored, err := Decode(line(c.event, c.body))
			s.Require().NoError(err)
			s.Require().True(stored)
			s.Equal(c.wantTruncates, rec.Truncates)
			s.Equal(c.wantFromClose, rec.FromClose)
		})
	}
}

func (s *DecodeSuite) TestOnlyAnOpenOfAFolderIsMarkedAsADirectory() {
	cases := []struct {
		name      string
		payload   string
		directory bool
	}{
		{"a folder's mode is a directory", `{"fflag":1,"file":{"path":"/Users/dev/work","stat":{"st_mode":16877}}}`, true},
		{"a regular file's mode is not", `{"fflag":1,"file":{"path":"/Users/dev/work/a.go","stat":{"st_mode":33188}}}`, false},
		{"a symlink's mode is not", `{"fflag":1,"file":{"path":"/Users/dev/link","stat":{"st_mode":41453}}}`, false},
		{"an open with no stat is not", `{"fflag":1,"file":{"path":"/Users/dev/work"}}`, false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			rec, stored, err := Decode(line(esOpen, c.payload))
			s.Require().NoError(err)
			s.True(stored)
			s.Equal(c.directory, rec.Directory)
		})
	}
}

func (s *DecodeSuite) TestEventsOntoANewName() {
	s.runFileCases([]fileCase{
		{
			name:       "create of a new name joins the folder and the file name",
			event:      esCreate,
			payload:    `{"destination_type":1,"destination":{"new_path":{"dir":{"path":"/Users/dev/work"},"filename":"new.go","mode":420}}}`,
			wantStored: true,
			wantKind:   event.KindFileCreate,
			wantFile:   &event.File{Path: "/Users/dev/work/new.go"},
		},
		{
			name:  "rename onto a new name keeps the old path",
			event: "rename",
			payload: `{"source":{"path":"/Users/dev/work/old.go"},"destination_type":1,` +
				`"destination":{"new_path":{"dir":{"path":"/Users/dev/work"},"filename":"new.go"}}}`,
			wantStored: true,
			wantKind:   event.KindFileRename,
			wantFile:   &event.File{Path: "/Users/dev/work/new.go", OldPath: "/Users/dev/work/old.go"},
		},
	})
}

func (s *DecodeSuite) TestPrivilegeEvents() {
	const security = `{"audit_token":{"pid":4140,"pidversion":85,"euid":501},"ppid":4100,` +
		`"executable":{"path":"/usr/bin/security"},"signing_id":"com.apple.security"}`
	s.runActorCases([]actorCase{
		{
			name: "sudo keeps who became whom, the command and the outcome",
			line: fixtureLines(s.T(), "sudo.ndjson")[0], wantKind: event.KindPrivSudo, wantPID: 71714,
			wantPriv: &event.Priv{FromUID: new(0), ToUID: new(501), ToUser: "dev", Command: "/usr/bin/env", Granted: true},
		},
		{
			name: "sudo refused before it resolved the user leaves the target UID unknown, not root",
			line: line("sudo", `{"success":false,"from_uid":501,"to_uid":null,"to_username":null,`+
				`"command":"/bin/launchctl","reject_info":{"failure_message":"not allowed"}}`),
			wantKind: event.KindPrivSudo, wantPID: 4100,
			wantPriv: &event.Priv{FromUID: new(501), Command: "/bin/launchctl"},
		},
		{
			name: "su records the shell it started",
			line: fixtureLines(s.T(), "su.ndjson")[0], wantKind: event.KindPrivSu, wantPID: 1490,
			wantPriv: &event.Priv{FromUID: new(501), ToUID: new(501), ToUser: "dev", Command: "/bin/zsh", Granted: true},
		},
		{
			name: "setuid goes from the process's effective UID to the UID it set",
			line: line("setuid", `{"uid":0}`), wantKind: event.KindPrivSetuid, wantPID: 4100,
			wantPriv: &event.Priv{FromUID: new(501), ToUID: new(0), Granted: true},
		},
		{
			name: "authorization_judgement is stored against the petitioner, not authd",
			line: fixtureLines(s.T(), "authorization_judgement.ndjson")[0], wantKind: event.KindPrivAuth, wantPID: 1508,
		},
		{
			name:     "authorization_judgement with no petitioner falls back to the instigator",
			line:     line("authorization_judgement", `{"petitioner":null,"instigator":`+security+`}`),
			wantKind: event.KindPrivAuth, wantPID: 4140,
		},
		{
			name: "tcc_modify is stored against the instigator, not tccd",
			line: fixtureLines(s.T(), "tcc_modify.ndjson")[0], wantKind: event.KindPrivTCC, wantPID: 400,
		},
		{
			name:     "tcc_modify with no instigator keeps the reporting process",
			line:     line("tcc_modify", `{"service":"kTCCServiceCamera","instigator":null}`),
			wantKind: event.KindPrivTCC, wantPID: 4100,
		},
	})
}

func (s *DecodeSuite) TestPersistenceAndProcessAccessEvents() {
	s.runActorCases([]actorCase{
		{
			name: "a launch item records the program it runs, against the process that added it",
			line: fixtureLines(s.T(), "btm_launch_item_add.ndjson")[0], wantKind: event.KindOSPersist, wantPID: 87,
			wantFile: &event.File{Path: "/usr/bin/true"},
		},
		{
			name: "a launch item that names no program records its plist",
			line: line("btm_launch_item_add", `{"instigator":null,"executable_path":null,`+
				`"item":{"item_url":"file:///Users/dev/Library/LaunchAgents/com.example.helper.plist"}}`),
			wantKind: event.KindOSPersist, wantPID: 4100,
			wantFile: &event.File{Path: "/Users/dev/Library/LaunchAgents/com.example.helper.plist"},
		},
		{
			name: "get_task records the process whose task port was taken",
			line: fixtureLines(s.T(), "get_task.ndjson")[0], wantKind: event.KindOSTaskAccess, wantPID: 162,
			wantTarget: &event.Proc{PID: 1500, PPID: 1, SigningID: "com.apple.backgroundtaskmanagement.agent", UID: 501,
				Exe: "/System/Library/PrivateFrameworks/BackgroundTaskManagement.framework/Support/BackgroundTaskManagementAgent.app/Contents/MacOS/BackgroundTaskManagementAgent"},
		},
		{
			name: "trace records the process being traced",
			line: fixtureLines(s.T(), "trace.ndjson")[0], wantKind: event.KindOSTaskAccess, wantPID: 1507,
			wantTarget: &event.Proc{PID: 1505, PPID: 1440, Exe: "/bin/sleep", SigningID: "com.apple.sleep", UID: 501},
		},
		{
			name: "remote_thread_create records the process the thread was started in",
			line: fixtureLines(s.T(), "remote_thread_create.ndjson")[0], wantKind: event.KindOSTaskAccess, wantPID: 4152,
			wantTarget: &testProc,
		},
		{
			name: "kextload stores the kind and the loading process only",
			line: fixtureLines(s.T(), "kextload.ndjson")[0], wantKind: event.KindOSKext, wantPID: 117,
		},
		{
			name: "screensharing_attach stores the kind and the screen sharing daemon only",
			line: fixtureLines(s.T(), "screensharing_attach.ndjson")[0], wantKind: event.KindOSScreen, wantPID: 1796,
		},
	})
}

func (s *DecodeSuite) TestTruncatedPathsAreStoredAndFlagged() {
	s.runFileCases([]fileCase{
		{
			name:       "unlink of a truncated path keeps the part eslogger printed",
			event:      "unlink",
			payload:    `{"target":{"path":"/Users/dev/work/a/b","path_truncated":true}}`,
			wantStored: true,
			wantKind:   event.KindFileDelete,
			wantFile:   &event.File{Path: "/Users/dev/work/a/b", PathTruncated: true},
		},
		{
			name:  "create in a truncated folder flags the joined path",
			event: esCreate,
			payload: `{"destination_type":1,"destination":{"new_path":` +
				`{"dir":{"path":"/Users/dev/work/a","path_truncated":true},"filename":"new.go"}}}`,
			wantStored: true,
			wantKind:   event.KindFileCreate,
			wantFile:   &event.File{Path: "/Users/dev/work/a/new.go", PathTruncated: true},
		},
		{
			name:  "rename from a truncated source flags the event",
			event: "rename",
			payload: `{"source":{"path":"/Users/dev/work/a","path_truncated":true},"destination_type":0,` +
				`"destination":{"existing_file":{"path":"/Users/dev/work/b","path_truncated":false}}}`,
			wantStored: true,
			wantKind:   event.KindFileRename,
			wantFile:   &event.File{Path: "/Users/dev/work/b", OldPath: "/Users/dev/work/a", PathTruncated: true},
		},
	})
}

func (s *DecodeSuite) TestLinesWithoutOneKnownEventAreErrors() {
	var syntaxErr *json.SyntaxError
	s.runErrorCases([]errorCase{
		{name: "a truncated line", line: line("exit", `{"stat":0}`)[:40], wantAs: &syntaxErr},
		{name: "a line that is not JSON", line: []byte("eslogger: not permitted"), wantAs: &syntaxErr},
		{
			name:    "a message with no event",
			line:    fmt.Appendf(nil, `{"time":"2026-11-28T19:52:18Z","process":%s,"event":{}}`, testProcess),
			wantErr: ErrNotOneEvent,
		},
		{
			name: "a message with two events",
			line: fmt.Appendf(nil, `{"time":"2026-11-28T19:52:18Z","process":%s,"event":{"exit":{},"fork":{}}}`,
				testProcess),
			wantErr: ErrNotOneEvent,
		},
		{name: "an event with no decoder", line: line("mount", `{}`), wantErr: ErrUnknownEvent},
		{name: "an event that is not an object", line: []byte(`{"time":"2026-11-28T19:52:18Z","event":"exit"}`), wantErr: ErrNotOneEvent},
	})
}

func (s *DecodeSuite) TestFieldsThatDoNotFitAreFieldErrors() {
	var typeErr *json.UnmarshalTypeError
	var fieldErr *FieldError
	s.runErrorCases([]errorCase{
		{name: "a payload field of the wrong type", line: line(esOpen, `{"fflag":"r","file":{"path":"/x"}}`), wantAs: &typeErr},
		{name: "a process field of the wrong type", line: []byte(`{"time":"2026-11-28T19:52:18Z","process":{"audit_token":{"pid":"4100"}},"event":{"exit":{}}}`), wantAs: &fieldErr},
		{name: "a time that does not parse", line: fmt.Appendf(nil, `{"time":"yesterday","process":%s,"event":{"exit":{}}}`, testProcess), wantAs: &fieldErr},
		{name: "a file event with no path", line: line("unlink", `{"target":{}}`), wantAs: &fieldErr},
		{name: "a create with no destination", line: line(esCreate, `{"destination":{}}`), wantAs: &fieldErr},
		{name: "an exec with no target", line: line("exec", `{"args":["git"]}`), wantAs: &fieldErr},
		{name: "a setuid with no uid", line: line("setuid", `{}`), wantAs: &fieldErr},
		{name: "a task access with no target", line: line("get_task", `{"type":1}`), wantAs: &fieldErr},
		{
			name:   "a launch item with neither a program nor a plist",
			line:   line("btm_launch_item_add", `{"executable_path":null,"item":{"item_url":"https://example.com/x"}}`),
			wantAs: &fieldErr,
		},
		{
			name:   "a message with no process",
			line:   []byte(`{"time":"2026-11-28T19:52:18Z","event":{"exit":{"stat":0}}}`),
			wantAs: &fieldErr,
		},
		{
			name:   "a message with no time",
			line:   fmt.Appendf(nil, `{"process":%s,"event":{"exit":{"stat":0}}}`, testProcess),
			wantAs: &fieldErr,
		},
	})
}

func (s *DecodeSuite) TestErrorsLeaveOutTheLinesPathsAndArgs() {
	_, _, err := Decode(line("exec", `{"target":{"audit_token":{"pid":"4100"}},"args":["mysql","-psecret"],`+
		`"cwd":{"path":"/Users/dev/secret-project"}}`))
	s.Require().Error(err)
	s.NotContains(err.Error(), "secret")
	s.Contains(err.Error(), "exec")
}

type errorCase struct {
	name    string
	line    []byte
	wantErr error
	wantAs  any
}

func (s *DecodeSuite) runErrorCases(cases []errorCase) {
	for _, c := range cases {
		s.Run(c.name, func() {
			_, stored, err := Decode(c.line)
			s.Require().Error(err)
			s.False(stored)
			if c.wantErr != nil {
				s.Require().ErrorIs(err, c.wantErr)
			}
			if c.wantAs != nil {
				s.Require().ErrorAs(err, c.wantAs)
			}
		})
	}
}

type fileCase struct {
	name           string
	event, payload string
	wantStored     bool
	wantKind       event.Kind
	wantFile       *event.File
}

func (s *DecodeSuite) runFileCases(cases []fileCase) {
	for _, c := range cases {
		s.Run(c.name, func() {
			rec, stored, err := Decode(line(c.event, c.payload))
			s.Require().NoError(err)
			s.Require().Equal(c.wantStored, stored)
			if c.wantStored {
				s.Equal(c.wantKind, rec.Event.Kind)
				s.Equal(c.wantFile, rec.Event.File)
			}
		})
	}
}

// actorCase checks who an event is stored against and the detail it carries.
type actorCase struct {
	name       string
	line       []byte
	wantKind   event.Kind
	wantPID    int
	wantPriv   *event.Priv
	wantTarget *event.Proc
	wantFile   *event.File
}

func (s *DecodeSuite) runActorCases(cases []actorCase) {
	for _, c := range cases {
		s.Run(c.name, func() {
			rec, stored, err := Decode(c.line)
			s.Require().NoError(err)
			s.Require().True(stored)
			s.Equal(c.wantKind, rec.Event.Kind)
			s.Equal(c.wantPID, rec.Event.Proc.PID)
			s.Equal(c.wantPriv, rec.Event.Priv)
			s.Equal(c.wantTarget, rec.Event.Target)
			s.Equal(c.wantFile, rec.Event.File)
		})
	}
}
