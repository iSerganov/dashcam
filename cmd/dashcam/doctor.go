package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/service"
	"github.com/iSerganov/dashcam/internal/termcolor"
)

// errUnhealthy makes doctor exit with status 1; what is wrong is in its report.
var errUnhealthy = errors.New("dashcam does not work as it should")

const (
	reinstall = "run: sudo dashcam install"
	// installBuild is for when the installed dashcam is missing or old, so it cannot be the source.
	installBuild = "in the folder of the Dashcam build to install, run: sudo ./bin/dashcam install"
	matchBuilds  = "if dashcamd is the older one, " + installBuild +
		"\nif it is the newer one, use the dashcam installed with it: " + service.InstalledDashcam
	stillOpening = "dashcamd may still be opening its store, which can take minutes: run dashcam doctor again later\n" + seeLog
	seeLog       = "dashcamd's log may say why: " + service.LogPath
	asAdmin      = "run doctor as an administrator, or with sudo"
	askAgain     = "run dashcam doctor again in a minute"
	freeSocket   = "stop that dashcamd, then run: sudo dashcam install"
	keepMore     = "to keep more, run: sudo dashcam install -- --retention-size SIZE" +
		"\nadd the other flags dashcamd has now, since these replace them all: they are in " + service.PlistPath
	// quietFor is how long eslogger may read nothing: a Mac in use causes events all the time.
	quietFor = 5 * time.Minute
)

// verdict says how a check went. A warning leaves dashcamd recording.
type verdict string

const (
	verdictOK   verdict = "ok"
	verdictWarn verdict = "warn"
	verdictFail verdict = "fail"
)

// fixesByHand replaces the fixes that are about the installed service, for a dashcamd started by hand.
var fixesByHand = map[string]string{
	reinstall:          "start dashcamd on this folder again",
	installBuild:       "start a dashcamd of this dashcam's build on this folder",
	matchBuilds:        "use a dashcam and a dashcamd of the same build",
	seeLog:             "dashcamd's log may say why",
	freeSocket:         "give the socket of this folder's dashcamd with --socket",
	keepMore:           "to keep more, start dashcamd with a larger --retention-size",
	service.GrantSteps: "in System Settings, Privacy & Security, Full Disk Access, allow the app that starts dashcamd, such as Terminal",
}

var verdictColor = map[verdict]string{
	verdictOK: termcolor.Green, verdictWarn: termcolor.Orange, verdictFail: termcolor.Red,
}

// check is one line of doctor's report.
type check struct {
	Name    string  `json:"name"`
	Verdict verdict `json:"verdict"`
	Detail  string  `json:"detail"`
	// Fix says what to do about it, in one or more lines.
	Fix string `json:"fix,omitempty"`
}

type doctorView struct {
	Healthy bool    `json:"healthy"`
	Checks  []check `json:"checks"`
}

func newDoctorCmd(a *app) *cobra.Command {
	format := outputTable
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check the installed service, Full Disk Access and what dashcamd reports, and say how to fix what is wrong",
		Long: `Checks the installed service, Full Disk Access, the control socket, the store and what dashcamd
reports, and says how to fix what is wrong. It changes nothing, and exits with status 1 when a check
fails.

With --data-dir it leaves out the checks of the installed service, which uses the default folder.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.doctor(cmd.Context(), format)
		},
	}
	cmd.Flags().Var(&format, "output", "table, json or ndjson")
	return cmd
}

func (a *app) doctor(ctx context.Context, format output) error {
	v := doctorView{Healthy: true, Checks: a.checks(ctx)}
	for _, c := range v.Checks {
		v.Healthy = v.Healthy && c.Verdict != verdictFail
	}
	var err error
	if format == outputTable {
		err = writeChecks(a.stdout, v.Checks, a.color)
	} else {
		err = writeObject(a.stdout, format, v)
	}
	if err == nil && !v.Healthy {
		return errUnhealthy
	}
	return err
}

func (a *app) checks(ctx context.Context) []check {
	var checks []check
	fixes, notReporting := fixesByHand, reinstall
	if a.dataDir == a.serviceDir {
		found := a.inspect(ctx)
		checks, fixes = installChecks(found), nil
		if found.Files != nil {
			fixes = map[string]string{reinstall: installBuild}
		}
		if found.Service == nil {
			notReporting = stillOpening
		}
	}
	reporting, f := a.checkReporting(notReporting)
	checks = append(checks, reporting)
	if f != nil {
		notReporting = reinstall
		checks = append(checks, a.checkVersion(f))
		checks = append(checks, a.checkEvents(f)...)
		checks = append(checks, checkNetwork(f.Network))
	}
	checks = append(checks, a.checkSocket(ctx, notReporting), a.checkStore(ctx))
	for i, c := range checks {
		if fix, ok := fixes[c.Fix]; ok {
			checks[i].Fix = fix
		}
	}
	return checks
}

func installChecks(found service.Inspection) []check {
	checks := []check{
		checkOf("Installed files", found.Files, verdictFail, "only root can change them", installBuild),
		checkOf("Service", found.Service, verdictFail, "launchd runs dashcamd", reinstall),
		checkOf("Pause approval", found.Right, verdictWarn, "macOS asks an administrator", reinstall),
	}
	if errors.Is(found.Service, service.ErrNotRunning) {
		checks[1].Fix = seeLog
	}
	return checks
}

// checkOf is a check that went well unless err is set.
func checkOf(name string, err error, bad verdict, detail, fix string) check {
	if err != nil {
		return check{Name: name, Verdict: bad, Detail: err.Error(), Fix: fix}
	}
	return check{Name: name, Verdict: verdictOK, Detail: detail}
}

// checkReporting checks that dashcamd runs and is not paused. It returns the health file only when
// it is fresh: an old one says nothing about now. fix says what to do when there is none.
func (a *app) checkReporting(fix string) (check, *health.File) {
	v := a.recording()
	c := check{Name: "dashcamd", Verdict: verdictOK, Detail: "it reports every few seconds"}
	switch v.State {
	case health.StateRecording, health.StateDegraded:
		// The other checks say what is degraded.
	case health.StateStopped:
		c.Verdict, c.Detail, c.Fix = verdictFail, v.Reason, fix
		if _, err := os.Stat(filepath.Join(a.dataDir, health.FileName)); errors.Is(err, fs.ErrPermission) {
			c.Fix = asAdmin
		}
		return c, nil
	case health.StatePaused:
		c.Verdict, c.Detail, c.Fix = verdictWarn, "recording is paused "+v.Reason, "run: sudo dashcam resume"
	}
	return c, v.Dashcamd
}

func (a *app) checkVersion(f *health.File) check {
	c := check{Name: "Version", Verdict: verdictOK, Detail: f.Version}
	if f.Version != a.version {
		running := f.Version
		c.Verdict, c.Fix = verdictWarn, matchBuilds
		if running == "" {
			running, c.Fix = "an older version", installBuild
		}
		c.Detail = fmt.Sprintf("dashcamd is %s, and this dashcam is %s", running, a.version)
	}
	return c
}

// checkEvents checks Full Disk Access and what eslogger reads. Without the first there is nothing to
// say about the second, and until eslogger runs nobody knows about the first.
func (a *app) checkEvents(f *health.File) []check {
	c := f.Collector
	switch c.State {
	case string(eslogger.StateNoFullDiskAccess):
		return []check{{
			Name: "Full Disk Access", Verdict: verdictFail, Fix: service.GrantSteps,
			Detail: "macOS does not let dashcamd read events, so nothing is recorded",
		}}
	case string(eslogger.StateRunning):
		return []check{{Name: "Full Disk Access", Verdict: verdictOK, Detail: "dashcamd has it"}, a.checkReading(f)}
	}
	return []check{{
		Name: labelEvents, Verdict: verdictFail, Detail: "eslogger is " + c.State,
		Fix: askAgain,
	}}
}

// checkReading checks that events come in, and that none are lost.
func (a *app) checkReading(f *health.File) check {
	c := f.Collector
	last := c.LastLine
	if last.IsZero() {
		last = f.Started
	}
	if f.Written.Sub(last) > quietFor {
		return check{
			Name: labelEvents, Verdict: verdictFail, Fix: reinstall,
			Detail: "eslogger has sent nothing since " + last.In(a.loc).Format(fullTime),
		}
	}
	var lost []string
	if !c.LastDropped.IsZero() && a.now().Sub(c.LastDropped) < health.DroppedFor {
		lost = append(lost, "macOS dropped events, the latest at "+c.LastDropped.In(a.loc).Format(fullTime))
	}
	if c.DecodeErrors > 0 {
		lost = append(lost, thousands64(c.DecodeErrors)+" events could not be read")
	}
	if len(c.Missing) > 0 {
		lost = append(lost, "this macOS does not report "+strings.Join(c.Missing, ", "))
	}
	if len(lost) > 0 {
		return check{Name: labelEvents, Verdict: verdictWarn, Detail: strings.Join(lost, "; ")}
	}
	return check{Name: labelEvents, Verdict: verdictOK, Detail: "eslogger sends them, and none were lost lately"}
}

func checkNetwork(n *health.Network) check {
	switch {
	case n == nil || n.State == health.NetworkOff:
		return check{Name: labelNetwork, Verdict: verdictOK, Detail: "off"}
	case n.State == health.NetworkDegraded:
		return check{Name: labelNetwork, Verdict: verdictWarn, Detail: strings.Join(n.Problems, "; ")}
	}
	return check{Name: labelNetwork, Verdict: verdictOK, Detail: "connections are recorded"}
}

// checkSocket checks that the dashcamd of this store answers. fix says what to do when none does.
func (a *app) checkSocket(ctx context.Context, fix string) check {
	reply, err := a.ask(ctx, control.Request{Op: control.OpStatus})
	verdict := verdictFail
	switch {
	case reply.Status != nil && !a.recordsHere(reply.Status.DataDir):
		err, fix = fmt.Errorf("the dashcamd that answers records into %s", reply.Status.DataDir), freeSocket
	case errors.Is(err, errRefused):
		// The socket works: dashcamd is busy, or could not read its store.
		verdict, fix = verdictWarn, askAgain
	case errors.Is(err, errNeedsSudo):
		fix = asAdmin
	}
	return checkOf("Control socket", err, verdict, "dashcamd answers", fix)
}

// recordsHere reports whether dir, from a status reply, is the folder doctor checks. The first
// dashcamd with a control socket did not name its folder.
func (a *app) recordsHere(dir string) bool {
	if dir == "" {
		return true
	}
	if own, err := filepath.Abs(a.dataDir); err == nil && own == dir {
		return true
	}
	own, ownErr := os.Stat(a.dataDir)
	other, otherErr := os.Stat(dir)
	return ownErr == nil && otherErr == nil && os.SameFile(own, other)
}

func (a *app) checkStore(ctx context.Context) check {
	notices, err := a.readStore(ctx)
	switch {
	case errors.Is(err, fs.ErrPermission):
		return checkOf("Store", err, verdictFail, "", asAdmin)
	case err != nil:
		return checkOf("Store", err, verdictFail, "", seeLog)
	case len(notices) > 0:
		return check{
			Name: "Store", Verdict: verdictWarn, Detail: strings.Join(notices, "; "),
			Fix: keepMore,
		}
	}
	return check{Name: "Store", Verdict: verdictOK, Detail: "it can be read; dashcam verify checks that nobody changed it"}
}

// readStore reads the store as every command does, and returns its size-cap notices.
func (a *app) readStore(ctx context.Context) (notices []string, err error) {
	r, err := a.openReader(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	_, cuts, err := r.Retention(ctx)
	return a.sizeCapNotices(cuts), err
}

// writeChecks writes a line for each check, with what to do under those that went wrong.
func writeChecks(w io.Writer, checks []check, color bool) error {
	const verdictWidth, nameWidth = 6, 18
	var b strings.Builder
	for _, c := range checks {
		b.WriteString(termcolor.Paint(string(c.Verdict), verdictColor[c.Verdict], color))
		b.WriteString(strings.Repeat(" ", verdictWidth-len(c.Verdict)))
		fmt.Fprintf(&b, "%-*s%s\n", nameWidth, c.Name, c.Detail)
		if c.Fix == "" {
			continue
		}
		for line := range strings.Lines(c.Fix + "\n") {
			b.WriteString(strings.Repeat(" ", verdictWidth+nameWidth) + line)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}
