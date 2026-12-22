package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/collect/darwin/nettop"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/score"
)

const (
	r01         = "R01-secret-read"
	r11         = "R11-outside-workspace"
	awsKeys     = "/Users/dev/.aws/credentials"
	otherMain   = "/Users/dev/code/other/main.go"
	yolo        = "--yolo"
	skipPrompts = "--dangerously-skip-permissions"
	nodeName    = "node"
	electron    = "Electron"
)

var npmInstall = proctree.Proc{
	PID: 150, PPID: shell, Name: nodeName, Exe: "/opt/homebrew/bin/node",
	Args: []string{nodeName, "/opt/homebrew/lib/node_modules/npm/bin/npm-cli.js", "install"},
}

func (s *RecordSuite) TestScoredReadsPassTheCapAndTheMergerAndCountInTheirSession() {
	readOf := func(p string) eslogger.Record {
		r := rec(event.KindFileRead, event.Proc{PID: child})
		r.Event.File.Path = p
		return r
	}
	recs := make([]eslogger.Record, 0, maxInfoPerMinute+56)
	recs = append(recs,
		rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Cwd: workDir}),
		rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
	)
	for i := range maxInfoPerMinute + 50 {
		recs = append(recs, readOf(fmt.Sprintf("%s/gen/f%d.txt", workDir, i)))
	}
	recs = append(recs, readOf("/Users/dev/code/other/.git/HEAD"), readOf(otherMain), readOf(otherMain), readOf(awsKeys))
	r := s.recorder(&fakeSource{recs: recs})
	r.running = func() ([]proctree.Proc, error) { return nil, nil }

	s.Require().NoError(r.run(context.Background()))

	byPath := map[string][]*event.Event{}
	for _, ev := range s.stored(r.cfg.dataDir) {
		if ev.File != nil {
			byPath[ev.File.Path] = append(byPath[ev.File.Path], ev)
		}
	}
	s.Require().Len(byPath[otherMain], 2, "a scored read past the cap is stored, and its repeat is not merged")
	s.Equal([]string{r11}, byPath[otherMain][1].Rules)
	s.Require().Len(byPath[awsKeys], 1)
	s.Equal(67, byPath[awsKeys][0].Score)
	sessions := s.sessions(r.cfg.dataDir)
	s.Require().Len(sessions, 1)
	s.Equal(67, sessions[0].WorstScore)
	s.Equal(1, sessions[0].Events.High)
	s.Equal(3, sessions[0].Events.Low)
}

func (s *RecordSuite) TestASessionsAgentCommandLineAndLauncherScaleItsEvents() {
	cases := []struct {
		name      string
		lineage   []proctree.Proc
		wantScore int
	}{
		{name: "a seeded agent with no flag scores a secret read 67", lineage: []proctree.Proc{{PID: seeded, Args: []string{claude}}}, wantScore: 67},
		{name: "a seeded agent's bypass flag makes it 87", lineage: []proctree.Proc{{PID: seeded, Args: []string{claude, skipPrompts}}}, wantScore: 87},
		{name: "an npm launcher as well caps it at 100", lineage: []proctree.Proc{{PID: seeded, Args: []string{claude, skipPrompts}}, npmInstall}, wantScore: 100},
		{name: "with no process table there is no multiplier", wantScore: 67},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			read := rec(event.KindFileRead, event.Proc{PID: seeded})
			read.Event.File.Path = awsKeys
			r := s.recorder(&fakeSource{recs: []eslogger.Record{read}})
			r.lineage = func(int) []proctree.Proc { return c.lineage }

			s.Require().NoError(r.run(context.Background()))

			events := s.stored(r.cfg.dataDir)
			s.Require().Len(events, 1)
			s.Equal(c.wantScore, events[0].Score)
		})
	}
}

func (s *RecordSuite) TestAnAgentStartedByAPackageScriptWithABypassFlagIsR06() {
	r := s.recorder(&fakeSource{recs: []eslogger.Record{
		rec(event.KindProcExec, event.Proc{PID: agent, PPID: 150, Exe: claudeExe, Args: []string{claude, yolo}}),
	}})
	r.running = func() ([]proctree.Proc, error) { return nil, nil }
	r.lineage = func(int) []proctree.Proc { return []proctree.Proc{{PID: agent, Args: []string{claude}}, npmInstall} }

	s.Require().NoError(r.run(context.Background()))

	events := s.stored(r.cfg.dataDir)
	s.Require().Len(events, 1)
	s.Equal([]string{"R06-agent-cli-hijack"}, events[0].Rules, "the exec's own arguments hold the flag")
	s.Equal(100, events[0].Score)
}

func (s *RecordSuite) TestAnUploadAfterASecretReadIsR02AndRelatesTheRead() {
	read := rec(event.KindFileRead, event.Proc{PID: seeded})
	read.Event.File.Path, read.Event.Time = awsKeys, time.Now()
	socks := newFakeSockets()
	socks.set(seeded, conn)
	counter := &fakeCounter{sample: []nettop.Flow{{PID: seeded, Proto: tcp, Local: local, Remote: remote, Out: 4096}}, running: true}
	r, stop := s.startNetRecorder(&fakeSource{recs: []eslogger.Record{read}, runUntilStopped: true}, network{sockets: socks.snapshot, counter: counter})
	s.Eventually(func() bool { return len(s.netEvents(r, event.KindNetConnect)) == 1 }, 5*time.Second, 5*time.Millisecond)
	s.waitForBytesCounted(counter)
	socks.remove(seeded)
	s.Eventually(func() bool { return len(s.netEvents(r, event.KindNetSend)) == 1 }, 5*time.Second, 5*time.Millisecond)
	stop()

	reads, send := s.netEvents(r, event.KindFileRead), s.netEvents(r, event.KindNetSend)[0]
	s.Require().Len(reads, 1)
	s.Equal([]string{"R02-secret-then-upload"}, send.Rules)
	s.Equal([]string{reads[0].ID}, send.Related)
}

func (s *RecordSuite) TestTheNearestPackageScriptExtensionHostOrCronIsTheLauncher() {
	sh := proctree.Proc{Name: "zsh", Exe: "/bin/zsh", Args: []string{"-zsh"}}
	cases := []struct {
		name    string
		parents []proctree.Proc
		want    score.Launcher
	}{
		{name: "no parent is another launcher", want: score.LauncherOther},
		{name: "a shell is another launcher", parents: []proctree.Proc{sh}, want: score.LauncherOther},
		{name: "node running npm-cli.js is a package script", parents: []proctree.Proc{npmInstall}, want: score.LauncherPackageScript},
		{
			name:    "node running a postinstall script is a package script",
			parents: []proctree.Proc{{Name: nodeName, Args: []string{nodeName, "postinstall"}}}, want: score.LauncherPackageScript,
		},
		{
			name:    "node running postinstall.js is a package script",
			parents: []proctree.Proc{{Name: nodeName, Args: []string{nodeName, "/opt/homebrew/lib/node_modules/pkg/postinstall.js"}}}, want: score.LauncherPackageScript,
		},
		{name: "pnpm by its name above a shell is a package script", parents: []proctree.Proc{sh, {Name: "pnpm"}}, want: score.LauncherPackageScript},
		{name: "node running something else is not", parents: []proctree.Proc{{Name: nodeName, Args: []string{nodeName, "server.js"}}}, want: score.LauncherOther},
		{
			name: "Code's extension host, by its executable's full name, is an extension host",
			parents: []proctree.Proc{{
				Name: "Code Helper (Pl",
				Exe:  "/Applications/Visual Studio Code.app/Contents/Frameworks/Code Helper (Plugin).app/Contents/MacOS/Code Helper (Plugin)",
			}},
			want: score.LauncherExtensionHost,
		},
		{
			name:    "a process with --type=extensionHost is an extension host",
			parents: []proctree.Proc{{Name: electron, Args: []string{electron, "--type=extensionHost"}}}, want: score.LauncherExtensionHost,
		},
		{name: "cron is cron", parents: []proctree.Proc{sh, {Name: "cron", Exe: "/usr/sbin/cron"}}, want: score.LauncherCron},
		{name: "the nearest launcher decides", parents: []proctree.Proc{{Name: electron, Args: []string{"--type=extensionHost"}}, npmInstall}, want: score.LauncherExtensionHost},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, launcherOf(c.parents))
		})
	}
}

func (s *RecordSuite) TestAChangeOutsideTheSessionsWorkspaceIsScoredAsOutside() {
	cases := []struct {
		name      string
		path      string
		wantRules []string
		wantScore int
	}{
		{name: "deleting a file in the home is R11 at 26", path: "/Users/dev/notes.txt", wantRules: []string{r11}, wantScore: 26},
		{name: "deleting a drive is R03 at 91", path: "/Volumes/D", wantRules: []string{"R03-mass-delete", r11}, wantScore: 91},
		{name: "deleting a file in the workspace scores nothing", path: workDir + "/a.o"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			del := rec(event.KindFileDelete, event.Proc{PID: child})
			del.Event.File.Path = c.path
			r := s.recorder(&fakeSource{recs: []eslogger.Record{
				rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Cwd: workDir}),
				rec(event.KindProcFork, event.Proc{PID: child, PPID: agent}),
				del,
			}})
			r.running = func() ([]proctree.Proc, error) { return nil, nil }

			s.Require().NoError(r.run(context.Background()))

			events := s.stored(r.cfg.dataDir)
			i := slices.IndexFunc(events, func(ev *event.Event) bool { return ev.Kind == event.KindFileDelete })
			s.Require().GreaterOrEqual(i, 0)
			s.Equal(c.wantRules, events[i].Rules)
			s.Equal(c.wantScore, events[i].Score)
		})
	}
}
