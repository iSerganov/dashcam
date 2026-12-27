package service

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/store"
)

const (
	dashcam  = "dashcam"
	dashcamd = "dashcamd"
	appExe   = "Contents/MacOS/Dashcam"

	oldBuild = "old build"
	newBuild = "new build"
	// brokenBuild is a dashcamd that logs brokenLog and ends.
	brokenBuild = "broken build"
	brokenLog   = "cannot open the store"

	agentsFlag    = "--agents=claude"
	noNetworkFlag = "--no-network"
)

var errExit = errors.New("exit status 1")

type ServiceSuite struct {
	suite.Suite

	root, source string
	mac          *fakeMac
	out          *bytes.Buffer
}

func TestServiceSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ServiceSuite))
}

func (s *ServiceSuite) SetupTest()    { s.reset() }
func (s *ServiceSuite) SetupSubTest() { s.reset() }

func (s *ServiceSuite) TestAFirstInstallPutsEveryFileInPlaceAndStartsDashcamd() {
	s.build(newBuild)
	s.Require().NoError(s.installer().Install(s.T().Context(), nil))

	s.True(s.mac.loaded)
	s.Equal(newBuild, s.read(daemonPath))
	s.Equal("/Library/Dashcam/bin\n", s.read(pathsPath))
	for path, mode := range map[string]fs.FileMode{
		programDir: 0o755, binDir: 0o755, daemonPath: 0o755, binDir + "/dashcam": 0o755, plistPath: 0o644, pathsPath: 0o644,
		appPath: 0o755, appPath + "/" + appExe: 0o755, appPath + "/Contents/Info.plist": 0o644,
	} {
		info, err := os.Stat(s.at(path))
		s.Require().NoError(err)
		s.Equal(mode, info.Mode().Perm(), path)
	}
	s.Contains(s.mac.log(), "launchctl asuser 501 /usr/bin/sudo -u #501 /usr/bin/open -n "+s.at(appPath))
	s.Contains(s.out.String(), "Dashcam is recording")
}

func (s *ServiceSuite) TestTheUmaskDoesNotDecideWhoCanUseTheInstall() {
	s.build(newBuild)
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	s.Require().NoError(s.installer().Install(s.T().Context(), nil))
	for path, mode := range map[string]fs.FileMode{
		programDir: 0o755, binDir: 0o755, daemonPath: 0o755, plistPath: 0o644, pathsPath: 0o644,
		appPath: 0o755, appPath + "/Contents": 0o755, appPath + "/" + appExe: 0o755,
		store.DefaultDataDir: 0o750, logDir: 0o750, logPath: 0o640,
	} {
		info, err := os.Stat(s.at(path))
		s.Require().NoError(err)
		s.Equal(mode, info.Mode().Perm(), path)
	}
}

func (s *ServiceSuite) TestWhatRunsAsRootBelongsToRootAndTheStoreToTheAdminGroup() {
	s.build(newBuild)
	s.write(store.DefaultDataDir+"/events/old.ndjson", "{}", 0o640)
	i := s.installer()
	owners := map[string][2]int{}
	i.Chown = func(path string, uid, gid int) error {
		rel, err := filepath.Rel(s.root, path)
		s.Require().NoError(err)
		owners["/"+rel] = [2]int{uid, gid}
		return nil
	}
	s.Require().NoError(i.Install(s.T().Context(), nil))

	admin := [2]int{0, 80}
	for _, path := range []string{store.DefaultDataDir, store.DefaultDataDir + "/events/old.ndjson", logDir, logPath} {
		s.Equal(admin, owners[path], path)
		delete(owners, path)
	}
	delete(owners, store.DefaultDataDir+"/events")
	var staged int
	for path, owner := range owners {
		s.Equal([2]int{0, 0}, owner, path)
		if strings.Contains(path, "staging") {
			staged++
		}
	}
	s.Equal(9, staged, "both programs, the app's folders and files, the plist and the PATH file")
}

func (s *ServiceSuite) TestAnUpgradeReplacesTheFilesAndKeepsTheFlagsUnlessToldOtherwise() {
	cases := []struct {
		name  string
		flags []string
		want  []string
	}{
		{"no flags keep the installed ones", nil, []string{agentsFlag, "--retention-size", "5GiB"}},
		{"new flags replace the installed ones", []string{noNetworkFlag}, []string{noNetworkFlag}},
		{"empty flags clear the installed ones", []string{}, []string{}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.install(agentsFlag, "--retention-size", "5GiB")
			s.build(newBuild)
			s.Require().NoError(s.installer().Install(s.T().Context(), c.flags))
			s.Equal(newBuild, s.read(daemonPath))
			s.Equal(newBuild, s.read(appPath+"/"+appExe))
			flags, err := s.installer().installedFlags()
			s.Require().NoError(err)
			s.Equal(c.want, flags)
			s.True(s.mac.loaded)
			s.noStaging()
		})
	}
}

func (s *ServiceSuite) TestInstallingFromTheInstalledFolderChangesTheFlagsAndRepairsTheModes() {
	s.install()
	s.Require().NoError(os.Chmod(s.at(daemonPath), 0o775)) //nolint:gosec // the mode the install must repair
	s.source = s.at(binDir)
	s.Require().NoError(s.installer().Install(s.T().Context(), []string{agentsFlag}))
	s.Equal(oldBuild, s.read(daemonPath))
	s.Equal(oldBuild, s.read(appPath+"/"+appExe))
	s.Contains(s.read(plistPath), agentsFlag)
	info, err := os.Stat(s.at(daemonPath))
	s.Require().NoError(err)
	s.Equal(fs.FileMode(0o755), info.Mode().Perm())
	s.True(s.mac.loaded)
}

func (s *ServiceSuite) TestABuildWithoutTheAppInstallsTheRest() {
	s.build(newBuild)
	s.Require().NoError(os.RemoveAll(filepath.Join(s.source, "Dashcam.app")))
	s.Require().NoError(s.installer().Install(s.T().Context(), nil))
	s.NoDirExists(s.at(appPath))
	s.True(s.mac.loaded)
	s.Contains(s.out.String(), "no Dashcam.app")
}

func (s *ServiceSuite) TestARefusedInstallChangesNothingAndDoesNotStopTheService() {
	cases := []struct {
		name    string
		flags   []string
		prepare func()
		want    error
	}{
		{"an old macOS", nil, func() { s.mac.macOS = "15.7" }, ErrOldMacOS},
		{"no dashcamd next to dashcam", nil, func() { s.Require().NoError(os.Remove(filepath.Join(s.source, dashcamd))) }, ErrIncomplete},
		{"flags dashcamd refuses", []string{"--bad"}, func() {}, ErrBadFlags},
		{"another data folder", []string{"--data-dir", "/tmp/dc"}, func() {}, ErrBadFlags},
		{"another socket", []string{"-socket=/tmp/s"}, func() {}, ErrBadFlags},
		{"another eslogger", []string{"--eslogger", "/tmp/eslogger"}, func() {}, ErrBadFlags},
		{"another nettop", []string{"--nettop=/tmp/nettop"}, func() {}, ErrBadFlags},
		{"a flag that makes dashcamd exit", []string{"--help"}, func() {}, ErrBadFlags},
		{"a link inside the app", nil, func() {
			s.Require().NoError(os.Symlink("/etc", filepath.Join(s.source, "Dashcam.app", "link")))
		}, nil},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.install()
			s.build(newBuild)
			c.prepare()
			before, calls := s.tree(), s.mac.log()
			err := s.installer().Install(s.T().Context(), c.flags)
			s.Require().Error(err)
			if c.want != nil {
				s.Require().ErrorIs(err, c.want)
			}
			s.Equal(before, s.tree())
			s.True(s.mac.loaded)
			s.NotContains(strings.TrimPrefix(s.mac.log(), calls), "bootout")
		})
	}
}

func (s *ServiceSuite) TestAFailedUpgradePutsTheEarlierInstallBack() {
	cases := []struct {
		name    string
		prepare func(i *Installer)
		want    string
	}{
		{"dashcamd ends at once", func(*Installer) { s.build(brokenBuild) }, brokenLog},
		{"launchd refuses the service", func(*Installer) { s.mac.refuseBootstraps = 1 }, "Input/output error"},
		{"the store cannot be given to the admin group", func(i *Installer) {
			i.Chown = func(path string, _, _ int) error {
				if path == s.at(store.DefaultDataDir) {
					return fs.ErrPermission
				}
				return nil
			}
		}, "permission denied"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.install(agentsFlag)
			before := s.tree()
			s.build(newBuild)
			i := s.installer()
			c.prepare(i)
			s.Require().ErrorContains(i.Install(s.T().Context(), []string{}), c.want)
			s.Equal(before, s.tree())
			s.True(s.mac.loaded, "the earlier service runs again")
		})
	}
}

func (s *ServiceSuite) TestInstallWaitsForADashcamdThatRebuildsItsIndex() {
	s.Run("until it writes its health file", func() {
		s.install()
		s.build(newBuild)
		s.mac.rebuildPolls = 20
		i := s.installer()
		i.Timing.Rebuild = time.Minute
		s.Require().NoError(i.Install(s.T().Context(), nil))
		s.Equal(newBuild, s.read(daemonPath))
		s.Contains(s.out.String(), "still opening its store")
	})
	s.Run("but not for longer than the limit", func() {
		s.install()
		before := s.tree()
		s.build(newBuild)
		s.mac.rebuildPolls = math.MaxInt
		s.Require().ErrorIs(s.installer().Install(s.T().Context(), nil), ErrNotStarted)
		s.Equal(before, s.tree())
	})
}

func (s *ServiceSuite) TestAFailedRollbackKeepsTheEarlierFilesUntilAnInstallWorks() {
	cases := []struct {
		name  string
		block func()
	}{
		{"the new dashcamd does not stop", func() { s.mac.stuck = true }},
		{"an earlier file cannot be put back", func() {
			s.Require().NoError(os.Remove(s.at(pathsPath)))
			s.Require().NoError(os.MkdirAll(s.at(pathsPath+"/in the way"), 0o750))
			s.Require().NoError(os.RemoveAll(filepath.Join(s.staging()[0], "4-dashcam.old")))
		}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.install()
			s.build(brokenBuild)
			s.mac.onBootstrap = c.block
			err := s.installer().Install(s.T().Context(), nil)
			s.Require().Len(s.staging(), 1)
			s.Require().ErrorContains(err, s.staging()[0])

			s.mac.stuck, s.mac.onBootstrap = false, nil
			s.Require().Error(s.installer().Install(s.T().Context(), nil))
			s.Len(s.staging(), 1, "an install that fails too leaves them")

			s.build(newBuild)
			s.Require().NoError(s.installer().Install(s.T().Context(), nil))
			s.noStaging()
		})
	}
}

func (s *ServiceSuite) TestCtrlCWhileDashcamdStartsPutsTheEarlierInstallBack() {
	s.install()
	before := s.tree()
	s.build(brokenBuild)
	ctx, cancel := context.WithCancel(s.T().Context())
	s.mac.onBootstrap = cancel
	s.Require().ErrorIs(s.installer().Install(ctx, nil), context.Canceled)
	s.Equal(before, s.tree())
	s.True(s.mac.loaded)
}

func (s *ServiceSuite) TestAFailedFirstInstallLeavesNoProgramsAndNoService() {
	s.build(brokenBuild)
	s.Require().ErrorIs(s.installer().Install(s.T().Context(), nil), ErrNotStarted)
	for _, path := range []string{programDir, plistPath, pathsPath, appPath} {
		s.NoFileExists(s.at(path))
		s.NoDirExists(s.at(path))
	}
	s.False(s.mac.loaded)
}

func (s *ServiceSuite) TestASwapThatStopsHalfWayIsUndone() {
	s.install()
	s.build(newBuild)
	i := s.installer()
	st, err := i.stage(nil)
	s.Require().NoError(err)
	s.Require().NoError(os.Remove(st.files[len(st.files)-1].fresh))
	before := s.tree()
	s.Require().Error(st.swap())
	s.Equal(newBuild, s.read(daemonPath))
	s.Require().NoError(st.undo())
	s.Equal(before, s.tree())
}

func (s *ServiceSuite) TestWithoutFullDiskAccessInstallSaysHowToGiveIt() {
	s.Run("nobody watches, so it does not wait", func() {
		s.build(newBuild)
		s.mac.state = eslogger.StateNoFullDiskAccess
		s.Require().NoError(s.installer().Install(s.T().Context(), nil))
		s.Contains(s.out.String(), "enter "+daemonPath)
		s.NotContains(s.mac.log(), fullDiskAccess)
	})
	s.Run("someone watches, so it opens System Settings and waits until dashcamd records", func() {
		s.build(newBuild)
		s.mac.state = eslogger.StateNoFullDiskAccess
		s.mac.onSettings = func() { s.mac.report(eslogger.StateRunning) }
		i := s.installer()
		i.Interactive = true
		s.Require().NoError(i.Install(s.T().Context(), nil))
		s.Contains(s.out.String(), "Dashcam is recording")
	})
	s.Run("Ctrl-C ends the wait and leaves the service installed", func() {
		s.build(newBuild)
		s.mac.state = eslogger.StateNoFullDiskAccess
		ctx, cancel := context.WithCancel(s.T().Context())
		s.mac.onSettings = cancel
		i := s.installer()
		i.Interactive = true
		s.Require().NoError(i.Install(ctx, nil))
		s.True(s.mac.loaded)
		s.Contains(s.out.String(), "records nothing until you allow it")
	})
}

func (s *ServiceSuite) TestWithNobodyLoggedInTheAppIsNotOpened() {
	s.build(newBuild)
	s.mac.console = "0"
	s.Require().NoError(s.installer().Install(s.T().Context(), nil))
	s.NotContains(s.mac.log(), "asuser")
	s.Contains(s.out.String(), "open Dashcam.app")
}

func (s *ServiceSuite) TestUninstallLeavesOnlyTheStore() {
	s.install()
	s.write(store.DefaultDataDir+"/events/old.ndjson", "{}", 0o640)
	s.mac.right = true
	s.Require().NoError(s.installer().Uninstall(s.T().Context()))
	s.False(s.mac.loaded)
	s.False(s.mac.right)
	var files []string
	for path := range s.tree() {
		if !strings.HasSuffix(path, "/") {
			files = append(files, path)
		}
	}
	slices.Sort(files)
	s.Equal([]string{store.DefaultDataDir + "/" + health.FileName, store.DefaultDataDir + "/events/old.ndjson"}, files)
	s.Contains(s.out.String(), s.at(store.DefaultDataDir))

	s.Require().NoError(s.installer().Uninstall(s.T().Context()), "a second uninstall finds nothing to do")
}

func (s *ServiceSuite) TestAServiceThatDoesNotStopKeepsItsFiles() {
	s.install()
	s.mac.stuck = true
	before := s.tree()
	s.Require().ErrorIs(s.installer().Uninstall(s.T().Context()), ErrNotStarted)
	s.Equal(before, s.tree())
}

func (s *ServiceSuite) reset() {
	s.root, s.source, s.out = s.T().TempDir(), s.T().TempDir(), &bytes.Buffer{}
	for _, dir := range []string{"/Library/LaunchDaemons", "/Applications", "/etc/paths.d"} {
		s.Require().NoError(os.MkdirAll(s.at(dir), 0o750))
	}
	s.mac = &fakeMac{s: s, macOS: "26.5", console: "501", state: eslogger.StateRunning}
}

func (s *ServiceSuite) installer() *Installer {
	return &Installer{
		Root: s.root, Source: s.source, Run: s.mac.run, Out: s.out,
		Chown:  func(string, int, int) error { return nil },
		Timing: Timing{Poll: time.Millisecond, Stop: 50 * time.Millisecond, Start: 50 * time.Millisecond, Settle: 50 * time.Millisecond, Rebuild: 50 * time.Millisecond},
	}
}

// build fills the source folder with programs that hold content.
func (s *ServiceSuite) build(content string) {
	s.Require().NoError(os.RemoveAll(s.source))
	for name, mode := range map[string]fs.FileMode{
		dashcam: 0o700, dashcamd: 0o700, "Dashcam.app/" + appExe: 0o755, "Dashcam.app/Contents/Info.plist": 0o600,
	} {
		s.writeFile(filepath.Join(s.source, name), content, mode)
	}
}

// install installs the old build, with flags.
func (s *ServiceSuite) install(flags ...string) {
	s.build(oldBuild)
	s.Require().NoError(s.installer().Install(s.T().Context(), append([]string{}, flags...)))
}

func (s *ServiceSuite) at(path string) string { return filepath.Join(s.root, path) }

func (s *ServiceSuite) read(path string) string {
	data, err := os.ReadFile(s.at(path))
	s.Require().NoError(err)
	return string(data)
}

func (s *ServiceSuite) write(path, content string, mode fs.FileMode) {
	s.writeFile(s.at(path), content, mode)
}

func (s *ServiceSuite) writeFile(path, content string, mode fs.FileMode) {
	s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o750))
	s.Require().NoError(os.WriteFile(path, []byte(content), mode))
}

func (s *ServiceSuite) noStaging() { s.Empty(s.staging()) }

func (s *ServiceSuite) staging() []string {
	dirs, err := filepath.Glob(filepath.Join(s.at(programDir), stagingPattern))
	s.Require().NoError(err)
	return dirs
}

// tree returns the content of every file below the root, and an entry ending in / for each folder.
// It leaves out what the health file and the log say, which change at each start.
func (s *ServiceSuite) tree() map[string]string {
	files := map[string]string{}
	s.Require().NoError(filepath.WalkDir(s.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := "/" + strings.TrimPrefix(strings.TrimPrefix(path, s.root), "/")
		if d.IsDir() {
			files[rel+"/"] = ""
			return nil
		}
		files[rel] = ""
		if rel != logPath && d.Name() != health.FileName {
			files[rel] = s.read(rel)
		}
		return nil
	}))
	return files
}

// fakeMac stands in for the programs the Installer runs, and for the dashcamd that launchd starts.
type fakeMac struct {
	s *ServiceSuite

	macOS, console string
	// state is what the started dashcamd reports about eslogger.
	state eslogger.State
	// stuck keeps the service loaded after bootout, and refuseBootstraps fails that many starts.
	stuck            bool
	refuseBootstraps int
	loaded, right    bool
	// ended says that the started dashcamd does not run, and rule is what security prints for the right.
	ended bool
	rule  string
	// rebuildPolls is how often the started new build is seen running before it writes its health file.
	rebuildPolls int
	calls        []string

	onBootstrap, onSettings func()
}

func (m *fakeMac) run(ctx context.Context, name string, args ...string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	call := filepath.Base(name) + " " + strings.Join(args, " ")
	m.calls = append(m.calls, call)
	if strings.Contains(name, dashcamd) {
		if slices.Contains(args, "--bad") {
			return "flag provided but not defined: -bad", errExit
		}
		return "", nil
	}
	switch filepath.Base(name) {
	case "sw_vers":
		return m.macOS + "\n", nil
	case "stat":
		return m.console + "\n", nil
	case "pgrep":
		return m.pgrep()
	case "security":
		return m.security(args)
	case "launchctl":
		return m.launchctl(args)
	}
	return "", nil
}

func (m *fakeMac) pgrep() (string, error) {
	if !m.loaded || m.ended {
		return "", errExit
	}
	if m.rebuildPolls == 0 {
		return "123\n", nil
	}
	if m.rebuildPolls--; m.rebuildPolls == 0 {
		m.report(m.state)
	}
	return "123\n", nil
}

func (m *fakeMac) security(args []string) (string, error) {
	m.s.Equal(control.Right, args[2])
	if !m.right {
		return "", errExit
	}
	if args[1] == "remove" {
		m.right = false
	}
	return m.rule, nil
}

func (m *fakeMac) launchctl(args []string) (string, error) {
	switch args[0] {
	case "print":
		if !m.loaded {
			return "Could not find service", errExit
		}
	case "bootout":
		m.loaded = m.stuck
	case "bootstrap":
		if m.refuseBootstraps > 0 {
			m.refuseBootstraps--
			return "Bootstrap failed: 5: Input/output error", errExit
		}
		m.loaded, m.ended = true, false
		m.startDaemon()
	case "asuser":
		if slices.Contains(args, fullDiskAccess) && m.onSettings != nil {
			m.onSettings()
		}
	}
	return "", nil
}

// startDaemon does what the installed dashcamd would: it writes its health file, or its log when
// it is the broken build.
func (m *fakeMac) startDaemon() {
	if m.onBootstrap != nil {
		defer m.onBootstrap()
	}
	if m.s.read(daemonPath) == brokenBuild {
		m.s.write(logPath, brokenLog, 0o640)
		m.ended = true
		return
	}
	if m.rebuildPolls == 0 {
		m.report(m.state)
	}
}

func (m *fakeMac) report(state eslogger.State) {
	now := time.Now()
	m.s.Require().NoError(health.Write(m.s.at(store.DefaultDataDir), &health.File{
		Started: now, Written: now, Collector: health.Collector{State: string(state)},
	}))
}

func (m *fakeMac) log() string { return strings.Join(m.calls, "\n") }
