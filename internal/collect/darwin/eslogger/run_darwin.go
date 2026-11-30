//go:build darwin

package eslogger

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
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

	minDelay, maxDelay, resetAfter, stopGrace time.Duration
}

// New returns a Supervisor that waits 1 s before the first restart, doubling up to 30 s, and
// starts over at 1 s once eslogger has run for 60 s.
func New(cfg Config) *Supervisor {
	return &Supervisor{
		path:       cmp.Or(cfg.Path, DefaultPath),
		logger:     cfg.Logger,
		minDelay:   time.Second,
		maxDelay:   30 * time.Second,
		resetAfter: time.Minute,
		stopGrace:  5 * time.Second,
		reader:     &reader{maxLine: 4 << 20, stats: Stats{State: StateStarting}},
	}
}

// Run sends every stored event to out until ctx ends. A slow reader of out slows eslogger down
// instead of losing events in Go. Run returns once eslogger has stopped.
func (s *Supervisor) Run(ctx context.Context, out chan<- Record) {
	var delay time.Duration
	for {
		started := time.Now()
		if err := s.runOnce(ctx, out); err != nil && ctx.Err() == nil {
			s.logger.WarnContext(ctx, "eslogger stopped", "err", err)
		}
		if ctx.Err() != nil {
			return
		}
		delay = s.backoff(delay, time.Since(started))
		s.update(func(st *Stats) {
			st.Restarts++
			if st.State != StateNoFullDiskAccess {
				st.State = StateRestarting
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// backoff returns the wait before the next start, from the last wait and how long eslogger ran.
func (s *Supervisor) backoff(last, ran time.Duration) time.Duration {
	if last == 0 || ran >= s.resetAfter {
		return s.minDelay
	}
	return min(2*last, s.maxDelay)
}

func (s *Supervisor) runOnce(ctx context.Context, out chan<- Record) error {
	events, err := s.subscribe(ctx)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, s.path, events...) //nolint:gosec // the path is dashcamd's own setting, the events come from --list-events
	// Its own session and process group: eslogger reports nothing from its own group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = s.stopGrace
	cmd.Stderr = stderrWatch{s}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	s.update(func(st *Stats) {
		// A refused eslogger exits at once; it stays refused until it prints a line.
		if st.State != StateNoFullDiskAccess {
			st.State = StateRunning
		}
	})
	readErr := s.read(ctx, stdout, out)
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		// WaitDelay kills only the group leader; kill what else ignored SIGTERM.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return errors.Join(readErr, waitErr)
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
		w.s.update(func(st *Stats) { st.State = StateNoFullDiskAccess })
	}
	w.s.logger.Warn("eslogger wrote to stderr", "bytes", len(p))
	return len(p), nil
}
