package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	triggerScript = "spikes/eslogger/trigger.sh"
	triggerTmp    = "/private/tmp/dashcam-fixtures"
	esloggerPath  = "/usr/bin/eslogger"
)

// fixtures keeps the first few events of each shape that come from processes the spike started,
// sanitized. Nothing else the machine does is kept.
type fixtures struct {
	tree    *tree
	self    int
	perType int
	clean   *sanitizer
	byType  map[string][][]byte
	byShape map[string]int
	err     error
	// Counters that explain an empty capture: whether eslogger printed anything, whether it
	// decoded, whether the spike's own events were seen, and how many came from the trigger.
	lines, undecodable, fromSelf, fromTrigger int
	// started is closed when eslogger prints its first line, which means it is subscribed.
	started chan struct{}
}

func newFixtures(self, perType int, clean *sanitizer) *fixtures {
	t := newTree(nil)
	t.members[self] = true
	return &fixtures{tree: t, self: self, perType: perType, clean: clean, byType: map[string][][]byte{},
		byShape: map[string]int{}, started: make(chan struct{})}
}

func (f *fixtures) add(line []byte) {
	if f.lines == 0 {
		close(f.started)
	}
	f.lines++
	m, eventType, ok := decode(line)
	if !ok {
		f.undecodable++
		return
	}
	if !f.follow(eventType, &m) {
		return
	}
	f.fromTrigger++
	key := shape(eventType, &m)
	if f.err != nil || f.byShape[key] >= f.perType {
		return
	}
	out, err := f.clean.line(line)
	if err != nil {
		f.err = err
		return
	}
	f.byShape[key]++
	f.byType[eventType] = append(f.byType[eventType], out)
}

// shape names the variant of an event that fixtures must cover apart: create and rename land on
// an existing file or on a new name, which eslogger prints with different fields. The trigger's
// own create and rename come after the replays', so a limit per type alone never reached them.
func shape(eventType string, m *message) string {
	if eventType != "create" && eventType != "rename" {
		return eventType
	}
	var p struct {
		DestinationType int `json:"destination_type"`
	}
	if err := json.Unmarshal(m.Event[eventType], &p); err != nil {
		return eventType
	}
	return fmt.Sprintf("%s/%d", eventType, p.DestinationType)
}

// follow updates the trigger's process tree with one event and reports whether the event came
// from the trigger. The spike's own events and eslogger's never count.
func (f *fixtures) follow(eventType string, m *message) bool {
	// eslogger reports nothing from its own process group, which includes the spike, so the
	// spike's fork of the trigger is never seen. The trigger is found by its parent PID instead.
	if m.Process.PPID == f.self && m.Process.Executable.Path != esloggerPath {
		f.tree.members[m.Process.AuditToken.PID] = true
	}
	inTree := f.tree.attribute(eventType, m)
	if m.Process.AuditToken.PID == f.self {
		f.fromSelf++
		return false
	}
	return inTree && m.Process.Executable.Path != esloggerPath
}

// write saves one <event>.ndjson file per captured type and the eslogger event list, owned by
// the user who ran sudo so the files stay editable.
func (f *fixtures) write(dir string, listEvents []byte, uid, gid int) error {
	if err := mkdirOwned(dir, uid, gid); err != nil {
		return err
	}
	files := map[string][]byte{"list-events.txt": listEvents}
	for eventType, lines := range f.byType {
		files[eventType+".ndjson"] = append(bytes.Join(lines, []byte("\n")), '\n')
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			return fmt.Errorf("write fixture: %w", err)
		}
		if err := errors.Join(os.Chmod(path, 0o644), os.Chown(path, uid, gid)); err != nil { //nolint:gosec // fixtures are committed, so they are world-readable on purpose
			return fmt.Errorf("hand fixture to its owner: %w", err)
		}
	}
	return nil
}

// mkdirOwned creates dir and any missing parent folders, all owned by uid and gid, so a run as
// root leaves no root-owned folders in the repository.
func mkdirOwned(dir string, uid, gid int) error {
	var missing []string
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(d); err == nil || d == filepath.Dir(d) {
			break
		}
		missing = append(missing, d)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create fixture folder: %w", err)
	}
	for _, d := range missing {
		if err := os.Chown(d, uid, gid); err != nil {
			return fmt.Errorf("hand fixture folder to its owner: %w", err)
		}
	}
	return nil
}

type invoker struct {
	name     string
	uid, gid int
}

// sudoInvoker returns the user who ran sudo, from the variables sudo sets.
func sudoInvoker() (invoker, error) {
	name := os.Getenv("SUDO_USER")
	uid, errUID := strconv.Atoi(os.Getenv("SUDO_UID"))
	gid, errGID := strconv.Atoi(os.Getenv("SUDO_GID"))
	if name == "" || errUID != nil || errGID != nil {
		return invoker{}, errors.New("fixture mode must run through sudo: make fixtures.eslogger")
	}
	return invoker{name: name, uid: uid, gid: gid}, nil
}

// machineSanitizer removes this machine's user, hostname and repository path from fixtures.
func machineSanitizer(owner invoker) (*sanitizer, error) {
	host, _ := os.Hostname()
	short, _, _ := strings.Cut(host, ".")
	workdir, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("find the repository folder: %w", err)
	}
	return newSanitizer(owner.name, []string{host, short}, workdir, owner.uid, owner.gid), nil
}

func recordFixtures(ctx context.Context, dir string, perType int, events []string, listEvents []byte) error {
	owner, err := sudoInvoker()
	if err != nil {
		return err
	}
	if _, err := os.Stat(triggerScript); err != nil {
		return fmt.Errorf("run from the repository root: %w", err)
	}
	clean, err := machineSanitizer(owner)
	if err != nil {
		return err
	}
	f := newFixtures(os.Getpid(), perType, clean)

	var triggerErr error
	err = record(ctx, events, f.add, func() { triggerErr = f.runTrigger(ctx, newTrigger(ctx, owner)) })
	if err = errors.Join(err, triggerErr, f.err); err != nil {
		return err
	}
	if err := f.write(dir, listEvents, owner.uid, owner.gid); err != nil {
		return err
	}
	f.printSummary(events)
	return nil
}

// newTrigger runs the trigger script as the invoking user, never as root, with a temp folder of
// its own, in a new session and process group: eslogger reports nothing from its own process
// group, which the trigger would otherwise share with the spike (seen on macOS 26.5).
func newTrigger(ctx context.Context, owner invoker) *exec.Cmd {
	args := []string{"-u", owner.name, "env", "TMPDIR=" + triggerTmp, "/bin/bash", triggerScript}
	trigger := exec.CommandContext(ctx, "sudo", args...) //nolint:gosec // the user name comes from SUDO_USER, set by sudo itself
	trigger.Stderr = os.Stderr
	trigger.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return trigger
}

// runTrigger waits until eslogger prints its first line, runs the trigger, then waits for
// eslogger to catch up, and prints when each step happened.
func (f *fixtures) runTrigger(ctx context.Context, trigger *exec.Cmd) error {
	began := time.Now()
	select {
	case <-f.started:
	case <-ctx.Done():
		return nil
	case <-time.After(30 * time.Second):
		return errors.New("eslogger printed nothing for 30 s; the trigger did not run")
	}
	firstLine := time.Since(began)
	waitFor(ctx, time.Second)
	triggerStart := time.Since(began)
	err := trigger.Run()
	triggerEnd := time.Since(began)
	waitFor(ctx, 3*time.Second)
	fmt.Printf("eslogger first line at %.1fs, trigger ran %.1fs to %.1fs, stopped at %.1fs\n",
		firstLine.Seconds(), triggerStart.Seconds(), triggerEnd.Seconds(), time.Since(began).Seconds())
	return err
}

func (f *fixtures) printSummary(events []string) {
	fmt.Printf("eslogger lines %d, undecodable %d, from the spike %d, from the trigger %d\n\n",
		f.lines, f.undecodable, f.fromSelf, f.fromTrigger)
	for _, name := range events {
		if n := len(f.byType[name]); n > 0 {
			fmt.Printf("%-24s %d\n", name, n)
		} else {
			fmt.Printf("%-24s none: not triggered\n", name)
		}
	}
}
