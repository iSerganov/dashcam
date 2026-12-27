//go:build linux && ebpf

// Command spike-ebpf checks that eBPF can do on Linux what eslogger does on a Mac: which kernel
// functions a probe can attach to, whether the events are right, and what they cost while an agent
// works. It is the Phase 2 spike L1. It needs root, and prints no path, argument or address.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const usage = `usage: spike-ebpf COMMAND

  hooks                                    attach every planned hook, trigger it, and say which work
  check                                    make known events happen and check what the probes report
  measure [-duration 10m] -pid PID         count events and CPU while a process and its children work, at most until it ends
  measure [-duration 10m] -all             the same for every process
  measure -- COMMAND [ARGUMENT...]         the same for a command, until it ends
  overhead [-rounds 5] -- COMMAND [ARGUMENT...]   time a command with and without the probes`

var errUsage = errors.New(usage)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "spike-ebpf:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := printMachine(); err != nil {
		return err
	}
	switch args[0] {
	case "hooks":
		return runHooks(ctx, os.Stdout)
	case "check":
		return runCheck(ctx, os.Stdout)
	case "measure":
		return measure(ctx, args[1:])
	case "overhead":
		return overhead(ctx, args[1:])
	}
	return errUsage
}

func measure(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("measure", flag.ContinueOnError)
	pid := flags.Int("pid", 0, "measure this process and its children")
	all := flags.Bool("all", false, "measure every process")
	duration := flags.Duration("duration", 10*time.Minute, "how long to measure")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *pid == 0 && !*all && flags.NArg() == 0 {
		return errUsage
	}
	if flags.NArg() == 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}
	return runMeasure(ctx, os.Stdout, target{pid: *pid, all: *all, command: flags.Args()})
}

func overhead(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("overhead", flag.ContinueOnError)
	rounds := flags.Int("rounds", 5, "how often to time the command each way")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() == 0 || *rounds < 1 {
		return errUsage
	}
	return runOverhead(ctx, os.Stdout, *rounds, flags.Args())
}

// printMachine says which kernel the report is about, and whether it is locked down.
func printMachine() error {
	var name unix.Utsname
	if err := unix.Uname(&name); err != nil {
		return fmt.Errorf("read the kernel's version: %w", err)
	}
	mode, err := lockdown()
	if err != nil {
		return err
	}
	fmt.Printf("kernel %s, %s, %d cores, lockdown: %s\n\n", unix.ByteSliceToString(name.Release[:]), runtime.GOARCH, runtime.NumCPU(), mode)
	return nil
}

// lockdown reads the kernel's lockdown mode. It mounts the folder that holds it for a moment,
// since a container does not have it.
func lockdown() (_ string, err error) {
	dir, err := os.MkdirTemp("", "spike-ebpf-")
	if err != nil {
		return "", fmt.Errorf("make a folder for securityfs: %w", err)
	}
	defer func() { err = errors.Join(err, os.Remove(dir)) }()
	if err := unix.Mount("securityfs", dir, "securityfs", 0, ""); err != nil {
		return "", fmt.Errorf("mount securityfs, which needs root: %w", err)
	}
	defer func() { err = errors.Join(err, unix.Unmount(dir, 0)) }()
	raw, err := fs.ReadFile(os.DirFS(dir), "lockdown")
	if errors.Is(err, fs.ErrNotExist) {
		return "not built in", nil
	}
	return strings.TrimSpace(string(raw)), err
}
