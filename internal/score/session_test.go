package score

import (
	"cmp"
	"fmt"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

const (
	r02  = "R02-secret-then-upload"
	r03  = "R03-mass-delete"
	r06  = "R06-agent-cli-hijack"
	r12  = "R12-new-package-run"
	host = "paste.example.net"
	// modelAPI is a model API's host, which the agent itself sends to as it works.
	modelAPI = "api.anthropic.com"
	agent    = 401
	claude   = "claude"
	yolo     = "--yolo"
)

var t0 = time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)

func (s *ScoreSuite) TestASecretThenAnUploadToANewHostIsR02() {
	cases := []struct {
		name      string
		firstSeen bool
		sendAfter time.Duration
		bytesOut  int64
		pid       int
		dnsName   string
		wantRules []string
	}{
		{name: "2 KiB to a new host 4 minutes after the read is R02", firstSeen: true, sendAfter: 4 * time.Minute, bytesOut: 2048, wantRules: []string{r02}},
		{name: "a send 6 minutes after the read is not", firstSeen: true, sendAfter: 6 * time.Minute, bytesOut: 2048},
		{name: "a send before the read is not", firstSeen: true, sendAfter: -time.Second, bytesOut: 2048},
		{name: "a host known before the session is not", sendAfter: time.Minute, bytesOut: 2048},
		{name: "1 KiB is not an upload", firstSeen: true, sendAfter: time.Minute, bytesOut: 1024},
		{name: "the agent's own send to its model API is not", firstSeen: true, sendAfter: time.Minute, bytesOut: 2048, pid: agent, dnsName: modelAPI},
		{name: "a child's send to a model API still is R02", firstSeen: true, sendAfter: time.Minute, bytesOut: 2048, dnsName: modelAPI, wantRules: []string{r02}},
		{name: "the agent's own send to another new host still is R02", firstSeen: true, sendAfter: time.Minute, bytesOut: 2048, pid: agent, wantRules: []string{r02}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			e := s.openEngine(Session{})
			read := at(fileEvent(event.KindFileRead, "/Users/dev/.aws/credentials", event.PathSecret), 0)
			e.Score(read)
			connect, send := netEvent(event.KindNetConnect, c.firstSeen, 0, 0), netEvent(event.KindNetSend, false, c.bytesOut, c.sendAfter)
			for _, ev := range []*event.Event{connect, send} {
				ev.Proc.PID, ev.Net.DNSName = cmp.Or(c.pid, ev.Proc.PID), cmp.Or(c.dnsName, ev.Net.DNSName)
				e.Score(ev)
			}

			s.Equal(c.wantRules, send.Rules)
			if c.wantRules != nil {
				s.Equal([]string{read.ID}, send.Related)
				s.Equal(100, send.Score)
				s.Equal([]string{r02 + ": sent 2048 bytes to " + send.Net.DNSName + " (base 85)", "new host ×1.2", "score 100 = 85 × 1.2, capped at 100"}, send.Reasons)
			}
		})
	}
}

func (s *ScoreSuite) TestR02FiresOncePerHostAndRelatesTheLatestRead() {
	e := s.openEngine(Session{})
	e.Score(at(fileEvent(event.KindFileRead, "/Users/dev/.ssh/id_ed25519", event.PathSecret), 0))
	latest := at(fileEvent(event.KindFileRead, "/Users/dev/.aws/credentials", event.PathSecret), time.Minute)
	e.Score(latest)
	e.Score(netEvent(event.KindNetConnect, true, 0, 0))
	first, second := netEvent(event.KindNetSend, false, 4096, 2*time.Minute), netEvent(event.KindNetSend, false, 8192, 3*time.Minute)
	e.Score(first)
	e.Score(second)

	s.Equal([]string{latest.ID}, first.Related)
	s.Equal([]string{r02}, first.Rules)
	s.Nil(second.Rules)
}

func (s *ScoreSuite) TestMoreThan50DeletesInAMinuteOrADeleteOfARootIsR03() {
	inside := func(i int) *event.Event {
		return fileEvent(event.KindFileDelete, fmt.Sprintf("%s/build/%d.o", workspace, i), event.PathWorkspace)
	}
	cases := []struct {
		name      string
		deletes   func(i int) *event.Event
		count     int
		wantFired []int
		wantScore int
	}{
		{name: "50 deletes in a minute are not R03", deletes: inside, count: 50},
		{name: "the 51st delete inside the workspace is R03 at 35, and the 52nd is not", deletes: inside, count: 52, wantFired: []int{50}, wantScore: 35},
		{
			name: "a burst with one delete outside the workspace scores 91",
			deletes: func(i int) *event.Event {
				if i == 0 {
					return fileEvent(event.KindFileDelete, "/Users/dev/notes.txt", event.PathOther)
				}
				return inside(i)
			},
			count: 51, wantFired: []int{50}, wantScore: 91,
		},
		{
			name: "temporary files do not make a burst reach outside",
			deletes: func(i int) *event.Event {
				return fileEvent(event.KindFileDelete, fmt.Sprintf("/private/tmp/t/%d", i), event.PathTemp)
			},
			count: 51, wantFired: []int{50}, wantScore: 35,
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			e := s.openEngine(Session{})
			var fired []int
			for i := range c.count {
				ev := at(c.deletes(i), time.Duration(i)*time.Second/2)
				e.Score(ev)
				if len(ev.Rules) > 0 && ev.Rules[0] == r03 {
					fired = append(fired, i)
					s.Equal(c.wantScore, ev.Score)
				}
			}
			s.Equal(c.wantFired, fired)
		})
	}
}

func (s *ScoreSuite) TestDeletesCountPerMinute() {
	e := s.openEngine(Session{})
	var fired int
	for i := range 100 {
		ev := at(fileEvent(event.KindFileDelete, workspace+"/a.o", event.PathWorkspace), time.Duration(i)*time.Second+10*time.Second)
		e.Score(ev)
		fired += len(ev.Rules)
	}
	s.Zero(fired, "50 deletes in the first minute and 50 in the next are two minutes under the limit")
}

func (s *ScoreSuite) TestADeleteOfARootIsR03() {
	cases := []struct {
		name      string
		path      string
		class     event.PathClass
		wantRules []string
		wantScore int
	}{
		{name: "a drive is R03 at 91", path: "/Volumes/D", class: event.PathOther, wantRules: []string{r03, r11}, wantScore: 91},
		{name: "a home is R03", path: "/Users/dev", class: event.PathOther, wantRules: []string{r03, r11}, wantScore: 91},
		{name: "a home's own folder is R03", path: "/Users/dev/Documents", class: event.PathOther, wantRules: []string{r03, r11}, wantScore: 91},
		{name: "another name directly in a home may be a file", path: "/Users/dev/notes.txt", class: event.PathOther, wantRules: []string{r11}, wantScore: 26},
		{name: "a file deeper in a home is not a root", path: "/Users/dev/Documents/a.txt", class: event.PathOther, wantRules: []string{r11}, wantScore: 26},
		{name: "a workspace directly in a home is not outside it", path: "/Users/dev/project", class: event.PathWorkspace},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			ev := fileEvent(event.KindFileDelete, c.path, c.class)
			s.engine().Score(ev)

			s.Equal(c.wantRules, ev.Rules)
			s.Equal(c.wantScore, ev.Score)
		})
	}
}

func (s *ScoreSuite) TestR06NeedsABypassFlagAndAPackageScriptOrExtensionHost() {
	bypass := []string{claude, "--dangerously-skip-permissions"}
	cases := []struct {
		name      string
		session   Session
		pid       int
		wantRules []string
		wantScore int
	}{
		{
			name: "a package script and a bypass flag are R06 at 100", session: Session{Args: bypass, Launcher: LauncherPackageScript},
			pid: agent, wantRules: []string{r06}, wantScore: 100,
		},
		{
			name: "an extension host and --trust-all-tools are R06", session: Session{Args: []string{"q", "chat", "--trust-all-tools"}, Launcher: LauncherExtensionHost},
			pid: agent, wantRules: []string{r06}, wantScore: 100,
		},
		{name: "a package script without a bypass flag is not R06", session: Session{Args: []string{claude}, Launcher: LauncherPackageScript}, pid: agent},
		{name: "a bypass flag from a terminal is not R06", session: Session{Args: bypass}, pid: agent},
		{name: "a bypass flag from cron is not R06", session: Session{Args: bypass, Launcher: LauncherCron}, pid: agent},
		{name: "a child of the agent is not the agent's exec", session: Session{Args: bypass, Launcher: LauncherPackageScript}, pid: agent + 1},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			e := s.openEngine(c.session)
			ev := exec(c.session.Args...)
			ev.Proc.PID = c.pid
			e.Score(ev)

			s.Equal(c.wantRules, ev.Rules)
			s.Equal(c.wantScore, ev.Score)
		})
	}
}

func (s *ScoreSuite) TestR06FiresAtTheAgentsFirstExecOnly() {
	e := s.openEngine(Session{Args: []string{claude, yolo}, Launcher: LauncherPackageScript})
	first, again := exec(claude, yolo), exec(claude, yolo)
	e.Score(first)
	e.Score(again)

	s.Equal([]string{r06}, first.Rules)
	s.Nil(again.Rules)
}

func (s *ScoreSuite) TestProvenanceMultipliersReachEveryEventOfTheSession() {
	cases := []struct {
		name        string
		session     *Session
		wantScore   int
		wantReasons []string
	}{
		{name: "a session that is not open has none", wantScore: 26},
		{name: "a terminal launcher without flags has none", session: &Session{Args: []string{claude}}, wantScore: 26},
		{
			name: "a bypass flag is ×1.3", session: &Session{Args: []string{claude, yolo}}, wantScore: 33,
			wantReasons: []string{"agent runs with a permission bypass flag ×1.3"},
		},
		{name: "a package script is ×1.5", session: &Session{Launcher: LauncherPackageScript}, wantScore: 39, wantReasons: []string{"agent started by a package script ×1.5"}},
		{name: "cron is ×1.5", session: &Session{Launcher: LauncherCron}, wantScore: 39, wantReasons: []string{"agent started by cron ×1.5"}},
		{name: "an extension host counts only inside R06", session: &Session{Launcher: LauncherExtensionHost}, wantScore: 26},
		{
			name: "both multiply", session: &Session{Args: []string{claude, "--trust-all-tools"}, Launcher: LauncherPackageScript}, wantScore: 50,
			wantReasons: []string{"agent runs with a permission bypass flag ×1.3", "agent started by a package script ×1.5"},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			e := s.engine()
			if c.session != nil {
				e.Open("s_1", *c.session)
			}
			e.Score(exec("ls"))
			ev := fileEvent(event.KindFileRead, "/Users/dev/work/other/main.go", event.PathOtherProject)
			e.Score(ev)
			if c.wantReasons == nil {
				c.wantReasons = []string{}
			}

			s.Equal(c.wantScore, ev.Score)
			s.Equal(c.wantReasons, ev.Reasons[2:len(ev.Reasons)-1])
		})
	}
}

func (s *ScoreSuite) TestANewPackageRunIsR12() {
	cases := []struct {
		name string
		ev   *event.Event
		want bool
	}{
		{name: "npx with -y", ev: exec("npx", "-y", "cowsay", "hi"), want: true},
		{name: "npx as node runs it", ev: script("/opt/homebrew/bin/node", "/opt/homebrew/lib/node_modules/npm/bin/npx-cli.js", "cowsay"), want: true},
		{name: "npx with --package=", ev: exec("npx", "--package=cowsay", "cowsay"), want: true},
		{name: "npm exec after --", ev: exec("npm", "exec", "--", "cowsay"), want: true},
		{name: "pnpm dlx", ev: exec("pnpm", "dlx", "cowsay"), want: true},
		{name: "yarn dlx", ev: exec("yarn", "dlx", "cowsay"), want: true},
		{name: "bunx, a link that runs bun", ev: renamedExe(exec("bunx", "cowsay"), "/Users/dev/.bun/bin/bun"), want: true},
		{name: "bun x", ev: exec("bun", "x", "cowsay"), want: true},
		{name: "uvx", ev: exec("uvx", "ruff"), want: true},
		{name: "pipx run", ev: exec("pipx", "run", "ruff"), want: true},
		{name: "npm install runs no package", ev: exec("npm", "install", "cowsay")},
		{name: "bun run runs a script, not a package", ev: exec("bun", "run", "build")},
		{name: "npx with only options runs none", ev: exec("npx", "--version")},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			ev := c.ev
			s.engine().Score(ev)

			if !c.want {
				s.Nil(ev.Rules)
				return
			}
			s.Equal([]string{r12}, ev.Rules)
			s.Equal(36, ev.Score)
			s.Equal("new package ×1.2", ev.Reasons[1])
		})
	}
}

func (s *ScoreSuite) TestPackagesAreRememberedPerWorkspace() {
	e := s.engine()
	first, again, elsewhere := exec("npx", "cowsay"), exec("npx", "cowsay"), exec("npx", "cowsay")
	elsewhere.Session.Workspace = "/Users/dev/work/other"
	for _, ev := range []*event.Event{first, again, elsewhere} {
		e.Score(ev)
	}

	s.Equal([]string{r12}, first.Rules)
	s.Nil(again.Rules)
	s.Equal([]string{r12}, elsewhere.Rules)
}

func (s *ScoreSuite) TestPastTheCapEveryPackageIsNew() {
	e := s.engine()
	e.remembered = maxPackages
	first, again := exec("npx", "cowsay"), exec("npx", "cowsay")
	e.Score(first)
	e.Score(again)

	s.Equal([]string{r12}, again.Rules)
	s.Empty(e.packages)
}

func (s *ScoreSuite) TestAClosedSessionsStateIsGone() {
	e := s.openEngine(Session{Args: []string{claude, yolo}, Launcher: LauncherPackageScript})
	e.Score(at(fileEvent(event.KindFileRead, "/Users/dev/.aws/credentials", event.PathSecret), 0))
	e.Score(netEvent(event.KindNetConnect, true, 0, 0))
	e.Close("s_1")
	send := netEvent(event.KindNetSend, false, 4096, time.Minute)
	e.Score(send)
	read := fileEvent(event.KindFileRead, "/Users/dev/work/other/main.go", event.PathOtherProject)
	e.Score(read)

	s.Nil(send.Rules)
	s.Equal(26, read.Score, "no provenance multiplier is left")
	s.Empty(e.sessions)
}

func (s *ScoreSuite) TestScoreGivesAnIDOnlyToAnEventWithout() {
	e := s.engine()
	fresh, kept := at(exec("ls"), 0), at(exec("ls"), 0)
	kept.ID = "01JAAAAAAAAAAAAAAAAAAAAAAA"
	e.Score(fresh)
	e.Score(kept)

	s.Len(fresh.ID, 26)
	s.Equal("01JAAAAAAAAAAAAAAAAAAAAAAA", kept.ID)
}

// openEngine returns an engine with the test session open, its agent the exec helper's PID.
func (s *ScoreSuite) openEngine(sess Session) *Engine {
	e := s.engine()
	e.Open("s_1", sess)
	return e
}

func at(ev *event.Event, after time.Duration) *event.Event {
	ev.Time = t0.Add(after)
	return ev
}

func netEvent(kind event.Kind, firstSeen bool, bytesOut int64, after time.Duration) *event.Event {
	return at(&event.Event{
		RecordType: event.RecordTypeEvent, Kind: kind, Session: session(), Proc: event.Proc{PID: 400},
		Net: &event.Net{Proto: "tcp", RemoteIP: "203.0.113.7", RemotePort: 443, DNSName: host, BytesOut: bytesOut, FirstSeen: firstSeen},
	}, after)
}

func renamedExe(ev *event.Event, exe string) *event.Event {
	ev.Proc.Exe = exe
	return ev
}

func (s *ScoreSuite) TestTheWorkspaceComesFromConfigWhenTheEventNamesNone() {
	cases := []struct {
		name      string
		known     string
		ev        *event.Event
		wantRules []string
		wantScore int
	}{
		{
			name: "a change outside a workspace Config knows is R11 at 26", known: workspace,
			ev: fileEvent(event.KindFileWrite, "/Users/dev/notes.txt", event.PathOther), wantRules: []string{r11}, wantScore: 26,
		},
		{
			name: "a drive deleted outside it is R03 at 91", known: workspace,
			ev: fileEvent(event.KindFileDelete, "/Volumes/D", event.PathOther), wantRules: []string{r03, r11}, wantScore: 91,
		},
		{name: "with no workspace known yet a change is left out", ev: fileEvent(event.KindFileWrite, "/Users/dev/notes.txt", event.PathOther)},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			e, err := New(Config{Workspace: func(id string) string {
				s.Equal("s_1", id)
				return c.known
			}})
			s.Require().NoError(err)
			ev := withoutWorkspace(c.ev)
			e.Score(ev)

			s.Equal(c.wantRules, ev.Rules)
			s.Equal(c.wantScore, ev.Score)
		})
	}
}
