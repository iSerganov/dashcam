//go:build darwin

package nettop

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"sync"
	"syscall"

	"github.com/creack/pty"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/collect/darwin/supervise"
)

// DefaultPath is where macOS installs nettop.
const DefaultPath = "/usr/bin/nettop"

const (
	maxLine = 1 << 20
	// ptyCols keeps a terminal from wrapping a long row.
	ptyCols = 4096
)

// Config sets up a Supervisor.
type Config struct {
	// Path is the nettop to run; empty means DefaultPath. Tests point it at a fake.
	Path   string
	Logger *slog.Logger
}

// Supervisor runs nettop on a pseudo-terminal and starts it again when it exits. nettop writes
// nothing until it exits when its output is a pipe, so it gets a terminal.
type Supervisor struct {
	path string
	loop supervise.Loop

	mu       sync.Mutex
	restarts int
	running  bool
}

// New returns a Supervisor that waits 1 s before the first restart, doubling up to 30 s, and
// starts over at 1 s once nettop has run for 60 s.
func New(cfg Config) *Supervisor {
	return &Supervisor{
		path: cmp.Or(cfg.Path, DefaultPath),
		loop: supervise.Loop{Name: "nettop", Logger: cfg.Logger, Backoff: supervise.DefaultBackoff},
	}
}

// Running reports whether nettop is up at this moment.
func (s *Supervisor) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// Restarts returns how many times nettop has had to be started again.
func (s *Supervisor) Restarts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restarts
}

// Run sends the flows of every sample to out until ctx ends. A sample is sent when the header of
// the next one arrives, so about a second late, and the last sample before nettop exits is lost.
// A slow reader of out slows nettop down. Run returns once nettop has stopped.
func (s *Supervisor) Run(ctx context.Context, out chan<- []collect.Flow) {
	s.loop.Run(ctx, func(ctx context.Context) error { return s.runOnce(ctx, out) }, func() {
		s.mu.Lock()
		s.restarts++
		s.mu.Unlock()
	})
}

func (s *Supervisor) runOnce(ctx context.Context, out chan<- []collect.Flow) error {
	// One run for every process, a sample a second, until stopped, with exact numeric output.
	cmd := exec.CommandContext(ctx, s.path, "-L", "0", "-s", "1", "-n", "-x", "-m", "tcp") //nolint:gosec // the path is dashcamd's own setting
	// pty starts nettop in its own session, so it leads its own process group.
	supervise.StopGroup(cmd)
	master, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 50, Cols: ptyCols})
	if err != nil {
		return err
	}
	s.setRunning(true)
	defer s.setRunning(false)
	readErr := s.read(ctx, bufio.NewScanner(master), out)
	// Closing the terminal ends a nettop that ignored the signal.
	_ = master.Close()
	return supervise.Wait(ctx, cmd, readErr)
}

func (s *Supervisor) read(ctx context.Context, sc *bufio.Scanner, out chan<- []collect.Flow) error {
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	var p Parser
	for sc.Scan() {
		flows := p.Line(sc.Text())
		if len(flows) == 0 {
			continue
		}
		select {
		case out <- flows:
		case <-ctx.Done():
			return nil
		}
	}
	// The terminal reports EIO, not EOF, once nettop has exited.
	if err := sc.Err(); err != nil && !errors.Is(err, syscall.EIO) {
		return err
	}
	return nil
}

func (s *Supervisor) setRunning(v bool) {
	s.mu.Lock()
	s.running = v
	s.mu.Unlock()
}
