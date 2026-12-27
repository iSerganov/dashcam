package service

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/health"
)

const (
	launchctl = "/bin/launchctl"
	service   = "system/" + Label

	fullDiskAccess = "x-apple.systempreferences:com.apple.preference.security?Privacy_AllFiles"

	// logTail is the most of dashcamd's log that a failed start shows.
	logTail = 2000
)

func (i *Installer) loaded(ctx context.Context) bool {
	_, err := i.Run(ctx, launchctl, "print", service)
	return err == nil
}

// stop removes the service from launchd, if it is there, and waits until dashcamd has ended.
func (i *Installer) stop(ctx context.Context) error {
	if !i.loaded(ctx) {
		return nil
	}
	// bootout can fail with "in progress" while dashcamd still writes what it has read, so what
	// counts is that the service goes away.
	out, _ := i.Run(ctx, launchctl, "bootout", service)
	if i.wait(ctx, i.Timing.Stop, func() bool { return !i.loaded(ctx) }) {
		return nil
	}
	return fmt.Errorf("%w did not stop: %s", ErrNotStarted, strings.TrimSpace(out))
}

func (i *Installer) bootstrap(ctx context.Context) error {
	for _, args := range [][]string{{"enable", service}, {"bootstrap", "system", i.at(plistPath)}} {
		if out, err := i.Run(ctx, launchctl, args...); err != nil {
			return fmt.Errorf("%w did not start: launchctl %s: %w: %s", ErrNotStarted, args[0], err, strings.TrimSpace(out))
		}
	}
	return nil
}

// alive reports whether a dashcamd that launchd started runs. It is not between two starts of one
// that keeps ending.
func (i *Installer) alive(ctx context.Context) bool {
	_, err := i.Run(ctx, "/usr/bin/pgrep", "-P", "1", "-f", "^"+daemonPath+"( |$)")
	return err == nil
}

// start starts the service, and waits until the new dashcamd writes its health file.
func (i *Installer) start(ctx context.Context) error {
	var logged int64
	if info, err := os.Stat(i.at(logPath)); err == nil {
		logged = info.Size()
	}
	launched := time.Now()
	if err := i.bootstrap(ctx); err != nil {
		return err
	}
	started := func() bool {
		f, err := health.Read(i.dataDir())
		return err == nil && f.Started.After(launched) && f.Stopped.IsZero()
	}
	if i.wait(ctx, i.Timing.Start, started) || i.awaitRebuild(ctx, started) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("%w started but does not record; its log says:\n%s", ErrNotStarted, i.logSince(logged))
}

// awaitRebuild waits for started for as long as dashcamd runs, and reports whether it started.
// dashcamd writes its health file only once the store is open, and an upgrade can first have to
// rebuild the index, which takes minutes for a large store.
func (i *Installer) awaitRebuild(ctx context.Context, started func() bool) bool {
	if !i.alive(ctx) {
		return started()
	}
	i.say("dashcamd is still opening its store, which can take minutes after an upgrade. Ctrl-C goes back to the earlier install.")
	i.wait(ctx, i.Timing.Rebuild, func() bool { return started() || !i.alive(ctx) })
	return started()
}

// logSince returns the end of what dashcamd logged after the first offset bytes.
func (i *Installer) logSince(offset int64) string {
	f, err := os.Open(i.at(logPath))
	if err != nil {
		return err.Error()
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err.Error()
	}
	if info.Size() < offset {
		offset = 0 // dashcamd cut its log
	}
	offset = max(offset, info.Size()-logTail)
	text, err := io.ReadAll(io.NewSectionReader(f, offset, logTail))
	if err != nil {
		return err.Error()
	}
	if len(text) == 0 {
		return "nothing"
	}
	return strings.TrimSpace(string(text))
}

// awaitAccess reports whether dashcamd records. When macOS refuses eslogger, it says how to give
// dashcamd Full Disk Access, and waits for that when someone watches. macOS checks the access of the
// program that starts eslogger, and knows dashcamd, which no developer signs, by the hash of its build.
func (i *Installer) awaitAccess(ctx context.Context) {
	state := func() string {
		f, err := health.Read(i.dataDir())
		if err != nil {
			return err.Error()
		}
		return f.Collector.State
	}
	recording := func() bool { return state() == string(eslogger.StateRunning) }
	refused := func() bool { return state() == string(eslogger.StateNoFullDiskAccess) }
	i.wait(ctx, i.Timing.Settle, func() bool { return recording() || refused() })
	switch {
	case recording():
		i.say("Dashcam is recording")
		return
	case !refused():
		i.say("Dashcam is not recording yet: eslogger is " + state() + "; run dashcam status in a minute")
		return
	}
	i.say(`
macOS does not let Dashcam record yet. Only you can allow it:
  1. Open System Settings, Privacy & Security, Full Disk Access.
  2. If dashcamd is in the list, select it and click -: that entry is for an earlier build.
  3. Click +, press Cmd-Shift-G, enter ` + daemonPath + ` and click Open.
  4. Check that the switch next to dashcamd is on.`)
	if !i.Interactive {
		return
	}
	i.asUser(ctx, "/usr/bin/open", fullDiskAccess)
	i.say("\nWaiting for it, up to half a minute after you allow it. Ctrl-C stops waiting.")
	for !i.wait(ctx, time.Hour, recording) {
		if ctx.Err() != nil {
			i.say("Dashcam is installed, but records nothing until you allow it")
			return
		}
	}
	i.say("Dashcam is recording")
}

// openApp starts the menu bar app, in place of an older one that may run.
func (i *Installer) openApp(ctx context.Context) {
	if _, err := os.Stat(i.at(appPath)); err != nil {
		return
	}
	i.quitApp(ctx)
	if !i.asUser(ctx, "/usr/bin/open", "-n", i.at(appPath)) {
		i.say("open Dashcam.app from Applications to see it in the menu bar")
	}
}

func (i *Installer) quitApp(ctx context.Context) {
	// pkill fails when the app does not run, which is as good.
	_, _ = i.Run(ctx, "/usr/bin/pkill", "-f", "^"+strings.ReplaceAll(appPath, ".", "[.]")+"/Contents/MacOS/Dashcam")
}

// asUser runs a command as the user at the Mac's screen, and reports whether it worked. Root has no
// screen to open a window on.
func (i *Installer) asUser(ctx context.Context, command ...string) bool {
	out, err := i.Run(ctx, "/usr/bin/stat", "-f", "%u", "/dev/console")
	uid := strings.TrimSpace(out)
	if err != nil || uid == "" || uid == "0" {
		return false
	}
	_, err = i.Run(ctx, launchctl, append([]string{"asuser", uid, "/usr/bin/sudo", "-u", "#" + uid}, command...)...)
	return err == nil
}

// wait looks at done until it holds, and reports whether it did within limit.
func (i *Installer) wait(ctx context.Context, limit time.Duration, done func() bool) bool {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	tick := time.NewTicker(i.Timing.Poll)
	defer tick.Stop()
	for !done() {
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
	return true
}
