//go:build integration && darwin

package itest

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/gitobj/gitobjtest"
)

const (
	detailAgent = "itest-detail-agent"
	// edited is main.go at HEAD and after the agent's edit, which changes b and adds d.
	atHead = "a\nb\nc\n"
	edited = "a\nB\nc\nd\n"
	script = "#!/bin/sh\necho built\n"
	// exitThree is the wait status of an exit with code 3.
	exitThree = 3 << 8
)

// TestAWriteAnExitAndARunOfAWrittenScriptCarryTheirDetail runs the roadmap's check of M8: an
// agent edits a file git tracks, writes a script and runs it, and its child uses a second of CPU
// and exits with code 3. The child is real and left unreaped, so dashcamd reads its usage at the
// exit; the files are real, so dashcamd hashes them and counts the lines against HEAD.
func (s *EndToEndSuite) TestAWriteAnExitAndARunOfAWrittenScriptCarryTheirDetail() {
	repo := gitobjtest.TempDir(s.T())
	gitobjtest.Commit(s.T(), repo, "main.go", atHead)
	l := layout{agent: layoutOf(5).agent, child: s.spun()}
	st := &stream{tree: s.detailLines(repo, l)}
	r := s.start(st, []string{detailAgent}, "--no-network")

	s.waitFor(func() bool {
		return s.hashed(r, filepath.Join(repo, "main.go")) && s.hashed(r, filepath.Join(repo, "build.sh"))
	},
		func() string { return "the hashes of both files; dashcamd: " + r.logs() })
	s.Require().NoError(r.cmd.Process.Signal(syscall.SIGTERM))
	s.Require().NoError(r.cmd.Wait(), r.logs())

	events := s.query(r)
	for _, c := range s.detailCases(repo, l) {
		s.Run(c.name, func() {
			i := slices.IndexFunc(events, c.match)
			s.Require().GreaterOrEqual(i, 0, "no such event in %d", len(events))
			c.check(events[i])
		})
	}

	out := s.cli(r, "query", "--since", "400d", "--min-level", "INFO")
	s.Contains(out, "+2 −1")
	s.Contains(out, "exit 3")
	s.Contains(out, "written in session")
	s.cli(r, "verify")
}

// detailCase finds a stored event and checks the detail it carries.
type detailCase struct {
	name  string
	match func(ev event.Event) bool
	check func(ev event.Event)
}

// detailCases are the events detailLines makes in repo for the processes of l, and their detail.
func (s *EndToEndSuite) detailCases(repo string, l layout) []detailCase {
	mainGo := filepath.Join(repo, "main.go")
	return []detailCase{
		{
			name:  "the edit of a tracked file has its sizes, digest and lines against HEAD",
			match: func(ev event.Event) bool { return ev.Kind == event.KindFileWrite && ev.File.Path == mainGo },
			check: func(ev event.Event) {
				s.Require().NotNil(ev.File.SizeBefore)
				s.Equal(int64(len(atHead)), *ev.File.SizeBefore)
				s.Equal(int64(len(edited)), ev.File.Stat.Size)
				s.Len(ev.File.SHA256, 64)
				s.Equal(&event.Diff{Added: 2, Removed: 1, Base: event.DiffHead}, ev.File.Diff)
			},
		},
		{
			name: "the new script git does not track counts every line as added",
			match: func(ev event.Event) bool {
				return ev.Kind == event.KindFileWrite && ev.File.Path == filepath.Join(repo, "build.sh")
			},
			check: func(ev event.Event) {
				s.Equal(&event.Diff{Added: 2, Base: event.DiffUntracked}, ev.File.Diff)
			},
		},
		{
			name:  "the run of the script the session wrote is marked",
			match: func(ev event.Event) bool { return ev.Kind == event.KindProcExec && ev.Proc.PID == l.agent+2 },
			check: func(ev event.Event) { s.True(ev.Proc.WrittenInSession) },
		},
		{
			name:  "the child's exit has its code and the second of CPU it used, read at the exit",
			match: func(ev event.Event) bool { return ev.Kind == event.KindProcExit && ev.Proc.PID == l.child },
			check: func(ev event.Event) {
				s.Require().NotNil(ev.Proc.Exit)
				s.Equal(new(3), ev.Proc.Exit.Code)
				s.GreaterOrEqual(ev.Proc.Exit.CPUMS, int64(1000))
				s.Positive(ev.Proc.Exit.PeakMem)
				s.Zero(ev.Proc.Exit.SampledAt, "a zombie's usage is read at the exit, not sampled")
			},
		},
	}
}

// spun runs the spin helper and returns its PID once it has exited, unreaped, so its usage stays
// readable.
func (s *EndToEndSuite) spun() int {
	bin := filepath.Join(s.T().TempDir(), "spin")
	build := exec.CommandContext(s.T().Context(), "go", "build", "-o", bin, "./testdata/spin") //nolint:gosec // builds this repository
	out, err := build.CombinedOutput()
	s.Require().NoError(err, string(out))
	cmd := exec.CommandContext(context.WithoutCancel(s.T().Context()), bin) //nolint:gosec // the test's own build
	s.Require().NoError(cmd.Start())
	s.T().Cleanup(func() { _ = cmd.Wait() })
	pid := cmd.Process.Pid
	s.waitFor(func() bool {
		stat, err := exec.CommandContext(s.T().Context(), "ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output() //nolint:gosec // ps of the helper's own PID
		return err == nil && strings.HasPrefix(strings.TrimSpace(string(stat)), "Z")
	}, func() string { return "the spin helper to exit" })
	return pid
}

// detailLines is what eslogger reports of the check: the agent starts in repo and forks the
// child, which runs and exits; the agent edits main.go, writes build.sh, and forks a process
// that runs it. The edit and the script are written before the lines are made, so their closes
// carry the files' real stat.
func (s *EndToEndSuite) detailLines(repo string, l layout) [][]byte {
	byType, err := readFixtures(fixtureDir)
	s.Require().NoError(err)
	lines, err := agentStart(byType, detailAgent, l)
	s.Require().NoError(err)
	start, err := parse(lines[0])
	s.Require().NoError(err)
	payload(start, "exec")["cwd"].(map[string]any)["path"] = repo //nolint:forcetypeassert // the fixture decodes, so cwd is an object
	lines[0] = marshal(start)

	mainGo, buildSh := filepath.Join(repo, "main.go"), filepath.Join(repo, "build.sh")
	open := s.fileLine(byType["open"][0], "open", "file", mainGo, l.agent)
	payload(open, "open")["fflag"] = json.Number("3") // FREAD and FWRITE
	s.Require().NoError(os.WriteFile(mainGo, []byte(edited), 0o600))
	s.Require().NoError(os.WriteFile(buildSh, []byte(script), 0o700)) //nolint:gosec // the script is run
	runner := l.agent + 2
	return append(lines,
		s.procLine(byType["exec"][0], "exec", l.child, l.agent, "/usr/bin/true"),
		s.exitLine(byType["exit"][0], l.child, l.agent),
		marshal(open),
		s.closeLine(byType["close"][0], mainGo, l.agent),
		s.closeLine(byType["close"][0], buildSh, l.agent),
		s.forkLine(byType["fork"][0], l.agent, runner),
		s.procLine(byType["exec"][0], "exec", runner, l.agent, buildSh),
	)
}

// procLine is an exec of exe by pid, a child of ppid.
func (s *EndToEndSuite) procLine(base map[string]any, name string, pid, ppid int, exe string) []byte {
	m := clone(base)
	setProcess(m["process"], pid, ppid)
	target := payload(m, name)["target"].(map[string]any) //nolint:forcetypeassert // the fixture decodes, so target is an object
	setProcess(target, pid, ppid)
	target["executable"].(map[string]any)["path"] = exe //nolint:forcetypeassert // as above
	payload(m, name)["args"] = []any{filepath.Base(exe)}
	payload(m, name)["script"] = nil
	return marshal(m)
}

func (s *EndToEndSuite) forkLine(base map[string]any, parent, child int) []byte {
	m := clone(base)
	setProcess(m["process"], parent, 1)
	setProcess(payload(m, "fork")["child"], child, parent)
	return marshal(m)
}

func (s *EndToEndSuite) exitLine(base map[string]any, pid, ppid int) []byte {
	m := clone(base)
	setProcess(m["process"], pid, ppid)
	payload(m, "exit")["stat"] = json.Number(strconv.Itoa(exitThree))
	return marshal(m)
}

// closeLine is the close of path by pid, after it modified the file.
func (s *EndToEndSuite) closeLine(base map[string]any, path string, pid int) []byte {
	return marshal(s.modifiedClose(base, path, pid))
}

// modifiedClose is closeLine before it is marshalled, for a caller that changes more of it.
func (s *EndToEndSuite) modifiedClose(base map[string]any, path string, pid int) map[string]any {
	m := s.fileLine(base, "close", "target", path, pid)
	payload(m, "close")["modified"] = true
	return m
}

// fileLine is base made an event of pid on path, with the file's stat as it is now.
func (s *EndToEndSuite) fileLine(base map[string]any, name, field, path string, pid int) map[string]any {
	m := clone(base)
	setProcess(m["process"], pid, 1)
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil && !os.IsNotExist(err) {
		s.Require().NoError(err)
	}
	f := payload(m, name)[field].(map[string]any) //nolint:forcetypeassert // the fixture decodes, so the file is an object
	f["path"] = path
	stat := f["stat"].(map[string]any) //nolint:forcetypeassert // as above
	stat["st_dev"], stat["st_ino"], stat["st_size"] = st.Dev, st.Ino, st.Size
	stat["st_mode"] = json.Number(strconv.Itoa(syscall.S_IFREG | 0o644))
	stat["st_mtimespec"] = time.Unix(st.Mtimespec.Unix()).UTC().Format(time.RFC3339Nano)
	return m
}

// hashed reports whether r stored the write of path with its digest.
func (s *EndToEndSuite) hashed(r *run, path string) bool {
	out, err := s.tryCLI(r, "query", "--all", "--output", "ndjson", "--since", "400d", "--min-level", "INFO", "--kind", "file.write")
	if err != nil {
		return false
	}
	for line := range strings.Lines(out) {
		var ev event.Event
		if json.Unmarshal([]byte(line), &ev) == nil && ev.File.Path == path && ev.File.SHA256 != "" {
			return true
		}
	}
	return false
}
