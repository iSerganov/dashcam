// Package service installs dashcamd as a LaunchDaemon that macOS starts at boot, and removes it.
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/store"
)

// Label is the LaunchDaemon's name in launchd.
const Label = "com.github.iserganov.dashcamd"

// Where the installed files are. Only root can write to programDir: launchd runs dashcamd from it
// as root, so whoever can change a file there can become root.
const (
	programDir = "/Library/Dashcam"
	binDir     = programDir + "/bin"
	daemonPath = binDir + "/dashcamd"
	plistPath  = "/Library/LaunchDaemons/" + Label + ".plist"
	pathsPath  = "/etc/paths.d/dashcam"
	appPath    = "/Applications/Dashcam.app"
	logDir     = "/Library/Logs/Dashcam"
	logPath    = logDir + "/dashcamd.log"
)

// Paths returns the files and folders that Install puts on the Mac and Uninstall removes. The store
// is not one of them.
func Paths() []string {
	return []string{plistPath, pathsPath, appPath, logDir, programDir}
}

const (
	minMacOS = 26

	rootUID  = 0
	wheelGID = 0
	// adminGID is the admin group's ID on every Mac.
	adminGID = 80
)

var (
	// ErrOldMacOS is returned by Install on a macOS older than Dashcam supports.
	ErrOldMacOS = errors.New("dashcam needs a newer macOS")
	// ErrIncomplete is returned by Install when a file to install is missing.
	ErrIncomplete = errors.New("a file to install is missing")
	// ErrBadFlags is returned by Install when dashcamd would not start with the flags given.
	ErrBadFlags = errors.New("dashcamd cannot be installed with these flags")
	// ErrNotStarted is returned by Install when dashcamd does not start or stop as asked.
	ErrNotStarted = errors.New("the dashcamd service")
)

// Timing sets how long Install and Uninstall wait.
type Timing struct {
	// Poll is the wait between two looks at launchd or the health file.
	Poll time.Duration
	// Stop, Start and Settle are the longest waits for dashcamd to stop, to write its health file,
	// and to say whether eslogger may run.
	Stop, Start, Settle time.Duration
	// Rebuild is the longest wait, after Start, for a dashcamd that runs but has no health file yet,
	// as while it rebuilds the index of a large store.
	Rebuild time.Duration
}

// DefaultTiming leaves dashcamd the time to write what it has read, and to rewrite its health file
// twice.
var DefaultTiming = Timing{
	Poll: 500 * time.Millisecond, Stop: 40 * time.Second, Start: 15 * time.Second, Settle: 25 * time.Second, Rebuild: 30 * time.Minute,
}

// Installer installs and removes the service.
type Installer struct {
	// Root is put before every path the Installer changes: "/", or a temp folder in tests.
	Root string
	// Source is the folder that holds dashcam, dashcamd and, if it was built, Dashcam.app.
	Source string
	// Run runs a command and returns what it printed.
	Run func(ctx context.Context, name string, args ...string) (string, error)
	// Chown sets the owner of a file, and of a link rather than of its target.
	Chown func(path string, uid, gid int) error
	Out   io.Writer
	// Interactive says that someone watches, so Install waits for Full Disk Access.
	Interactive bool
	Timing      Timing

	// owner is the user that must own the installed files: root, but for tests, which cannot be root.
	owner uint32
}

// Install installs the files in Source, replacing those of an earlier install, and starts dashcamd
// with flags. Nil flags keep those of the earlier install. When dashcamd does not start, the
// earlier install is put back.
func (i *Installer) Install(ctx context.Context, flags []string) error {
	if err := i.checkMacOS(ctx); err != nil {
		return err
	}
	if flags == nil {
		var err error
		if flags, err = i.installedFlags(); err != nil {
			return err
		}
	}
	if err := checkFlags(flags); err != nil {
		return err
	}
	st, err := i.stage(flags)
	if err != nil {
		return errors.Join(err, i.discard(st))
	}
	if out, err := i.Run(ctx, st.daemon, append([]string{"--check"}, flags...)...); err != nil {
		return errors.Join(fmt.Errorf("%w: %s", ErrBadFlags, strings.TrimSpace(out)), i.discard(st))
	}
	if err := i.replace(ctx, st); err != nil {
		return errors.Join(err, i.discard(st))
	}
	if err := errors.Join(i.discard(st), i.discardLeftovers()); err != nil {
		return err
	}
	i.say("dashcamd is running, and starts with the Mac")
	i.openApp(ctx)
	i.awaitAccess(ctx)
	return nil
}

// Uninstall stops dashcamd and removes everything Install put on the Mac but the store.
func (i *Installer) Uninstall(ctx context.Context) error {
	// Ctrl-C half way would leave dashcamd stopped and its files in place.
	ctx = context.WithoutCancel(ctx)
	if err := i.stop(ctx); err != nil {
		return err
	}
	i.quitApp(ctx)
	for _, p := range Paths() {
		if err := os.RemoveAll(i.at(p)); err != nil {
			return err
		}
	}
	if _, err := i.Run(ctx, "/usr/bin/security", "authorizationdb", "read", control.Right); err == nil {
		if out, err := i.Run(ctx, "/usr/bin/security", "authorizationdb", "remove", control.Right); err != nil {
			return fmt.Errorf("remove the right to approve a pause: %w: %s", err, strings.TrimSpace(out))
		}
	}
	i.say("Dashcam is removed")
	i.say("what it recorded is kept in " + i.dataDir())
	i.say("you can now remove dashcamd from Full Disk Access in System Settings")
	return nil
}

func (i *Installer) checkMacOS(ctx context.Context) error {
	out, err := i.Run(ctx, "/usr/bin/sw_vers", "-productVersion")
	if err != nil {
		return fmt.Errorf("read the macOS version: %w", err)
	}
	version := strings.TrimSpace(out)
	major, _, _ := strings.Cut(version, ".")
	if n, err := strconv.Atoi(major); err != nil || n < minMacOS {
		return fmt.Errorf("%w: this is %s, and it needs %d", ErrOldMacOS, version, minMacOS)
	}
	return nil
}

// checkFlags refuses the flags an installed dashcamd must not have: dashcam and the app look for
// it at the default folder and socket, --eslogger and --nettop name programs that root would run at
// every boot from where another user may replace them, and with the others it exits instead of
// recording.
func checkFlags(flags []string) error {
	for _, f := range flags {
		name, _, _ := strings.Cut(strings.TrimLeft(f, "-"), "=")
		if strings.HasPrefix(f, "-") && slices.Contains([]string{"data-dir", "socket", "eslogger", "nettop", "check", "help", "h"}, name) {
			return fmt.Errorf("%w: --%s is not for an installed dashcamd", ErrBadFlags, name)
		}
	}
	return nil
}

// replace stops the running service, puts the staged files in place and starts dashcamd. On an
// error it puts the earlier files back, and starts the earlier service if it ran. When it cannot put
// them back, it keeps them in the staging folder.
func (i *Installer) replace(ctx context.Context, st *staging) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// From here Ctrl-C ends the wait for the new dashcamd, but must fail neither the stop nor the
	// return to the earlier one.
	kept := context.WithoutCancel(ctx)
	ran := i.loaded(kept)
	err := i.stop(kept)
	if err == nil {
		err = i.prepareFolders()
	}
	if err == nil {
		err = st.swap()
	}
	if err == nil {
		err = i.start(ctx)
	}
	if err == nil {
		return nil
	}
	if stopErr := i.stop(kept); stopErr != nil {
		return errors.Join(err, stopErr, st.keep())
	}
	if undoErr := st.undo(); undoErr != nil {
		return errors.Join(err, undoErr, st.keep())
	}
	if ran {
		return errors.Join(err, i.bootstrap(kept))
	}
	return err
}

// prepareFolders makes the data and log folders, and gives them and what they hold to the admin
// group, whose members may then read them. A file made later takes the group of its folder.
func (i *Installer) prepareFolders() error {
	for _, dir := range []string{i.dataDir(), i.at(logDir)} {
		if err := makeDir(dir, 0o750); err != nil {
			return err
		}
		err := filepath.WalkDir(dir, func(path string, _ os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return i.Chown(path, rootUID, adminGID)
		})
		if err != nil {
			return err
		}
	}
	f, err := os.OpenFile(i.at(logPath), os.O_CREATE|os.O_WRONLY, 0o640) //nolint:gosec // the admin group reads the log
	if err != nil {
		return err
	}
	return errors.Join(f.Chmod(0o640), f.Close(), i.Chown(i.at(logPath), rootUID, adminGID))
}

func (i *Installer) dataDir() string {
	return i.at(store.DefaultDataDir)
}

func (i *Installer) at(path string) string {
	return filepath.Join(i.Root, path)
}

// say prints a line of progress. Failing to print is no reason to stop half way.
func (i *Installer) say(line string) {
	_, _ = fmt.Fprintln(i.Out, line)
}
