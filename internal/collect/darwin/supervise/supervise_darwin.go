//go:build darwin

// Package supervise runs a collector's command again each time it exits, and stops the command's
// whole process group when the collector stops.
package supervise

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"syscall"
	"time"
)

// stopGrace is how long a command has to exit after SIGTERM before it is killed.
const stopGrace = 5 * time.Second

// Backoff sets the waits between starts.
type Backoff struct {
	Min, Max, ResetAfter time.Duration
}

// DefaultBackoff waits 1 s before the first restart, doubling up to 30 s, and starts over at 1 s
// once the command has run for 60 s.
var DefaultBackoff = Backoff{Min: time.Second, Max: 30 * time.Second, ResetAfter: time.Minute}

// Next returns the wait before the next start, from the last wait and how long the command ran.
func (b Backoff) Next(last, ran time.Duration) time.Duration {
	if last == 0 || ran >= b.ResetAfter {
		return b.Min
	}
	return min(2*last, b.Max)
}

// Loop runs a command again each time it exits.
type Loop struct {
	// Name starts the warning logged when the command stops.
	Name    string
	Logger  *slog.Logger
	Backoff Backoff
}

// Run calls runOnce until ctx ends. Each time runOnce returns while ctx is live, Run logs its
// error, calls restarted, and waits as Backoff says before calling it again.
func (l Loop) Run(ctx context.Context, runOnce func(context.Context) error, restarted func()) {
	var delay time.Duration
	for {
		started := time.Now()
		if err := runOnce(ctx); err != nil && ctx.Err() == nil {
			l.Logger.WarnContext(ctx, l.Name+" stopped", "err", err)
		}
		if ctx.Err() != nil {
			return
		}
		delay = l.Backoff.Next(delay, time.Since(started))
		restarted()
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// StopGroup makes cmd, which must lead its own process group, send SIGTERM to that group when its
// context ends, and kill the leader if it has not exited 5 s later.
func StopGroup(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = stopGrace
}

// Wait waits for cmd once its output has been read, and returns readErr joined with cmd's exit
// error. A failed read while ctx is live leaves nothing to end cmd, so Wait kills cmd's group
// first. Once ctx has ended, Wait kills what is left of the group, since WaitDelay kills only the
// leader.
func Wait(ctx context.Context, cmd *exec.Cmd, readErr error) error {
	if readErr != nil && ctx.Err() == nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return errors.Join(readErr, waitErr)
}
