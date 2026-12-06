// Command spike-eslogger measures what recording with eslogger costs: events per second per
// event type, the share coming from agent process trees, events eslogger dropped, and the CPU
// used by eslogger and by decoding its output. It is a Phase 0 spike (doc/phase-0.md, G5). Since
// M6 it also reports how many events each trimming step leaves, using dashcamd's own pipeline.
package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "spike-eslogger:", err)
		os.Exit(1)
	}
}

func run() error {
	duration := flag.Duration("duration", 10*time.Minute, "how long to record")
	agents := flag.String("agents", "claude,codex", "comma-separated agent executable names")
	only := flag.String("events", "", "comma-separated eslogger events to subscribe to instead of the roadmap's full set")
	fixtureDir := flag.String("fixtures", "", "write sanitized fixtures from the trigger script to this folder instead of measuring")
	perType := flag.Int("per-type", 3, "with -fixtures: how many events to keep per event type, and per destination type for create and rename")
	vm := flag.Bool("vm", false, "with -fixtures: record the events no trigger can cause, from any process, for -duration; runs only in a virtual machine")
	flag.Parse()
	if os.Geteuid() != 0 {
		return errors.New("eslogger needs root: run make spike.eslogger, which asks for your password")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	list, err := exec.CommandContext(ctx, "eslogger", "--list-events").Output()
	if err != nil {
		return fmt.Errorf("list eslogger events: %w", err)
	}
	wanted := wantedEvents
	if *only != "" {
		wanted = strings.Split(*only, ",")
	}
	if *vm {
		if *fixtureDir == "" {
			return errors.New("-vm needs -fixtures")
		}
		hv, err := exec.CommandContext(ctx, "sysctl", "-n", "kern.hv_vmm_present").Output()
		if err := errors.Join(err, inVM(string(hv))); err != nil {
			return err
		}
		wanted = vmEvents
	}
	events, missing := subscribable(wanted, string(list))
	if *fixtureDir != "" {
		return recordFixtures(ctx, *fixtureDir, *perType, events, list, vmDuration(*vm, *duration))
	}
	return measure(ctx, *duration, strings.Split(*agents, ","), events, missing)
}

func measure(ctx context.Context, duration time.Duration, agents, events, missing []string) error {
	t := newTree(agents)
	ps, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,comm=").Output()
	if err != nil {
		return fmt.Errorf("list running processes: %w", err)
	}
	t.seed(bytes.NewReader(ps))

	s := newStats(t)
	tr := newTrim(agents)
	tr.seed(bytes.NewReader(ps))
	began := time.Now()
	consume := func(line []byte) {
		s.add(line)
		tr.add(line)
	}
	if err := record(ctx, events, consume, func() { waitFor(ctx, duration) }); err != nil {
		return err
	}
	elapsed := time.Since(began)
	report(os.Stdout, s, elapsed, missing)
	tr.finish()
	_, _ = fmt.Fprintln(os.Stdout)
	tr.report(os.Stdout, elapsed)
	return nil
}

// record runs eslogger, passes every line it prints to consume, and stops it when wait returns.
func record(ctx context.Context, events []string, consume func([]byte), wait func()) error {
	cmd := exec.CommandContext(context.WithoutCancel(ctx), "eslogger", events...) //nolint:gosec // event names come from eslogger --list-events
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("pipe eslogger output: %w", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start eslogger: %w", err)
	}

	done := make(chan error, 1)
	go func() { done <- readLines(stdout, consume) }()

	wait()
	_ = cmd.Process.Signal(os.Interrupt)
	readErr := <-done
	if err := cmd.Wait(); err != nil && !isInterrupt(err) {
		return fmt.Errorf("eslogger: %w", err)
	}
	return readErr
}

// waitFor returns when d has passed or the user interrupts.
func waitFor(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func readLines(r io.Reader, consume func([]byte)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for scanner.Scan() {
		consume(scanner.Bytes())
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read eslogger output: %w", err)
	}
	return nil
}

func isInterrupt(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGINT
}

func report(w io.Writer, s *stats, elapsed time.Duration, missing []string) {
	secs := elapsed.Seconds()
	names := make([]string, 0, len(s.byType))
	for name := range s.byType {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return s.byType[names[i]].total > s.byType[names[j]].total })

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	_, _ = fmt.Fprintln(tw, "EVENT\tCOUNT\tPER SEC\tFROM AGENTS\tAGENT %\t")
	for _, name := range names {
		c := s.byType[name]
		_, _ = fmt.Fprintf(tw, "%s\t%d\t%.1f\t%d\t%.1f\t\n", name, c.total, float64(c.total)/secs, c.agent, percent(c.agent, c.total))
	}
	_, _ = fmt.Fprintf(tw, "TOTAL\t%d\t%.1f\t%d\t%.1f\t\n", s.total, float64(s.total)/secs, s.agent, percent(s.agent, s.total))
	_ = tw.Flush()

	child, self := cpuSeconds(syscall.RUSAGE_CHILDREN), cpuSeconds(syscall.RUSAGE_SELF)
	_, _ = fmt.Fprintf(w, "\nrecorded %s; dropped %d; undecodable lines %d\n", elapsed.Round(time.Second), s.dropped, s.decodeErrors)
	_, _ = fmt.Fprintf(w, "CPU, %% of one core: eslogger %.2f%%, decoding %.2f%%, together %.2f%% (%.2f%% of all %d cores)\n",
		100*child/secs, 100*self/secs, 100*(child+self)/secs, 100*(child+self)/secs/float64(runtime.NumCPU()), runtime.NumCPU())
	if len(missing) > 0 {
		_, _ = fmt.Fprintf(w, "not offered by this eslogger: %s\n", strings.Join(missing, ", "))
	}
}

func percent(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return 100 * float64(part) / float64(whole)
}

func cpuSeconds(who int) float64 {
	var ru syscall.Rusage
	if syscall.Getrusage(who, &ru) != nil {
		return 0
	}
	return time.Duration(syscall.TimevalToNsec(ru.Utime) + syscall.TimevalToNsec(ru.Stime)).Seconds()
}
