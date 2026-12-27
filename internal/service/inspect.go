package service

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"github.com/iSerganov/dashcam/internal/control"
)

// The errors that Inspect finds in an install.
var (
	// ErrFiles says that an installed file is missing, or that others than root can change it.
	ErrFiles = errors.New("the installed files are not as install left them")
	// ErrNotLoaded says that launchd does not know the service.
	ErrNotLoaded = errors.New("launchd does not have the dashcamd service")
	// ErrNotRunning says that launchd knows the service, but no dashcamd runs.
	ErrNotRunning = errors.New("dashcamd keeps ending, and launchd starts it again")
	// ErrRight says that the authorization database does not hold the rule dashcamd relies on.
	ErrRight = errors.New("the rule for approving a pause is missing or changed")
)

// GrantSteps says how to give dashcamd Full Disk Access.
const GrantSteps = `1. Open System Settings, Privacy & Security, Full Disk Access.
2. If dashcamd is in the list, select it and click -: that entry is for an earlier build.
3. Click +, press Cmd-Shift-G, enter ` + daemonPath + ` and click Open.
4. Check that the switch next to dashcamd is on.`

// LogPath is the file launchd sends dashcamd's log to.
const LogPath = logPath

// PlistPath is the LaunchDaemon's plist, which holds dashcamd's flags.
const PlistPath = plistPath

// InstalledDashcam is the dashcam that belongs to the installed dashcamd.
const InstalledDashcam = binDir + "/dashcam"

// approvalRule holds what dashcam_rule in the control package defines, with a boolean as the name
// of its element. That one needs cgo, which the dashcam inside the app is built without.
var approvalRule = map[string]string{
	"class": "user", "group": "admin", "timeout": "10",
	"allow-root": no, "session-owner": no, "authenticate-user": "true", "shared": no,
}

const no = "false"

// Inspection is what Inspect found: for each part, nil or what is wrong with it.
type Inspection struct {
	Files, Service, Right error
}

// Inspect looks at the install, and changes nothing. It needs no root.
func (i *Installer) Inspect(ctx context.Context) Inspection {
	return Inspection{Files: i.inspectFiles(), Service: i.inspectService(ctx), Right: i.inspectRight(ctx)}
}

// inspectFiles checks what launchd runs as root, and the folders that hold it: whoever can change
// one of them can become root.
func (i *Installer) inspectFiles() error {
	var wrong []string
	for _, path := range []string{programDir, binDir, daemonPath, InstalledDashcam, plistPath, pathsPath} {
		if problem := i.fileProblem(path); problem != "" {
			wrong = append(wrong, path+" "+problem)
		}
	}
	if len(wrong) > 0 {
		return fmt.Errorf("%w: %s", ErrFiles, strings.Join(wrong, ", "))
	}
	return nil
}

func (i *Installer) fileProblem(path string) string {
	info, err := os.Lstat(i.at(path))
	if errors.Is(err, fs.ErrNotExist) {
		return "is missing"
	}
	if err != nil {
		return "cannot be read: " + err.Error()
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return "is a link"
	case !ok || st.Uid != i.owner:
		return "does not belong to root"
	case info.Mode().Perm()&0o022 != 0:
		return "can be changed by others than root"
	}
	return ""
}

func (i *Installer) inspectService(ctx context.Context) error {
	if !i.loaded(ctx) {
		return ErrNotLoaded
	}
	if !i.alive(ctx) {
		return ErrNotRunning
	}
	return nil
}

func (i *Installer) inspectRight(ctx context.Context) error {
	out, err := i.Run(ctx, "/usr/bin/security", "authorizationdb", "read", control.Right)
	if err != nil {
		return ErrRight
	}
	rule, err := plistValues(out)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRight, err)
	}
	for key, want := range approvalRule {
		if rule[key] != want {
			return fmt.Errorf("%w: %s is %q, not %q", ErrRight, key, rule[key], want)
		}
	}
	return nil
}

// plistValues returns the values of a plist's outermost dictionary by key: the text of each, or the
// name of its element when it has none, as a boolean.
func plistValues(plist string) (map[string]string, error) {
	var p struct {
		Dict struct {
			Items []struct {
				XMLName xml.Name `xml:""`
				Text    string   `xml:",chardata"`
			} `xml:",any"`
		} `xml:"dict"`
	}
	if err := xml.Unmarshal([]byte(plist), &p); err != nil {
		return nil, err
	}
	items, values := p.Dict.Items, map[string]string{}
	for n := 0; n+1 < len(items); n += 2 {
		value := items[n+1]
		if value.Text == "" {
			value.Text = value.XMLName.Local
		}
		values[items[n].Text] = value.Text
	}
	return values, nil
}
