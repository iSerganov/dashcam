//go:build darwin

package eslogger

import (
	"bytes"
	"cmp"
	"context"
	"log/slog"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"syscall"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/collect/darwin/supervise"
)

// DefaultPath is where macOS installs eslogger.
const DefaultPath = "/usr/bin/eslogger"

// Config sets up a Supervisor.
type Config struct {
	// Path is the eslogger to run; empty means DefaultPath. Tests point it at a fake.
	Path   string
	Logger *slog.Logger
}

// Supervisor runs eslogger, decodes its output and starts it again when it exits.
type Supervisor struct {
	*reader

	path   string
	logger *slog.Logger
	loop   supervise.Loop
}

// New returns a Supervisor that waits 1 s before the first restart, doubling up to 30 s, and
// starts over at 1 s once eslogger has run for 60 s.
func New(cfg Config) *Supervisor {
	return &Supervisor{
		path:   cmp.Or(cfg.Path, DefaultPath),
		logger: cfg.Logger,
		loop:   supervise.Loop{Name: "eslogger", Logger: cfg.Logger, Backoff: supervise.DefaultBackoff},
		reader: &reader{maxLine: 4 << 20, stats: collect.Stats{State: collect.StateStarting}},
	}
}

// Run sends every stored event to out until ctx ends. A slow reader of out slows eslogger down
// instead of losing events in Go. Run returns once eslogger has stopped.
func (s *Supervisor) Run(ctx context.Context, out chan<- collect.Record) {
	s.loop.Run(ctx, func(ctx context.Context) error { return s.runOnce(ctx, out) }, func() {
		s.update(func(st *collect.Stats) {
			st.Restarts++
			if st.State != collect.StateNoFullDiskAccess {
				st.State = collect.StateRestarting
			}
		})
	})
}

func (s *Supervisor) runOnce(ctx context.Context, out chan<- collect.Record) error {
	events, err := s.subscribe(ctx)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, s.path, events...) //nolint:gosec // the path is dashcamd's own setting, the events come from --list-events
	// Its own session and process group: eslogger reports nothing from its own group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	supervise.StopGroup(cmd)
	cmd.Stderr = stderrWatch{s}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	s.update(func(st *collect.Stats) {
		// A refused eslogger exits at once; it stays refused until it prints a line.
		if st.State != collect.StateNoFullDiskAccess {
			st.State = collect.StateRunning
		}
	})
	return supervise.Wait(ctx, cmd, s.read(ctx, stdout, out))
}

// subscribe asks eslogger which events it offers, all of its output, and returns the wanted ones.
func (s *Supervisor) subscribe(ctx context.Context) ([]string, error) {
	list, err := exec.CommandContext(ctx, s.path, "--list-events").Output() //nolint:gosec // see runOnce
	if err != nil {
		return nil, err
	}
	offered := strings.Fields(string(list))
	var subscribed, missing []string
	for _, name := range slices.Sorted(maps.Keys(decoders)) {
		if slices.Contains(offered, name) {
			subscribed = append(subscribed, name)
		} else {
			missing = append(missing, name)
		}
	}
	s.mu.Lock()
	first := s.stats.Subscribed == nil
	s.stats.Subscribed, s.stats.Missing = subscribed, missing
	s.mu.Unlock()
	if first && len(missing) > 0 {
		s.logger.WarnContext(ctx, "eslogger does not offer some events", "missing", missing)
	}
	return subscribed, nil
}

// stderrWatch reads eslogger's error output. It logs only each line's length, since a line can
// name paths, and it sets StateNoFullDiskAccess when eslogger is refused.
type stderrWatch struct{ s *Supervisor }

func (w stderrWatch) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("Full Disk Access")) || bytes.Contains(p, []byte("not permitted")) {
		w.s.update(func(st *collect.Stats) { st.State = collect.StateNoFullDiskAccess })
	}
	w.s.logger.Warn("eslogger wrote to stderr", "bytes", len(p))
	return len(p), nil
}
