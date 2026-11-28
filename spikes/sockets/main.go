//go:build darwin

// Command spike-sockets checks whether polling libproc every 250 ms is enough to see an agent's
// network connections: it walks each agent's process tree, lists the TCP and UDP sockets of
// every process in it, and reports what each poll costs. It is a Phase 0 spike (doc/phase-0.md, G7).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "spike-sockets:", err)
		os.Exit(1)
	}
}

func run() error {
	agents := flag.String("agents", "claude,codex", "comma-separated process names that start an agent tree")
	interval := flag.Duration("interval", 250*time.Millisecond, "time between polls")
	duration := flag.Duration("duration", time.Minute, "how long to poll")
	flag.Parse()

	names := map[string]bool{}
	for name := range strings.SplitSeq(*agents, ",") {
		names[name] = true
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *duration)
	defer cancel()

	t := newTracker()
	var st pollStats
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		began := time.Now()
		processes, err := poll(t, names, began)
		if err != nil {
			return err
		}
		st.add(time.Since(began), processes)
		select {
		case <-ctx.Done():
			st.report(t, *interval)
			return nil
		case <-ticker.C:
		}
	}
}

// poll reads the sockets of every process in the agents' trees once and prints new connections.
func poll(t *tracker, names map[string]bool, now time.Time) (int, error) {
	pids, err := allPIDs()
	if err != nil {
		return 0, err
	}
	var roots []int
	for _, pid := range pids {
		if names[nameOf(pid)] {
			roots = append(roots, pid)
		}
	}
	tree := descendants(roots, parentOf(pids))
	for _, pid := range tree {
		sockets, err := socketsOf(pid)
		if err != nil {
			continue
		}
		for _, s := range sockets {
			if t.observe(now, pid, s) && s.remote.Port() != 0 {
				fmt.Printf("%s new %s %s -> %s %s (pid %d)\n",
					now.Format("15:04:05.000"), s.proto, s.local, s.remote, s.state, pid)
			}
		}
	}
	return len(tree), nil
}

type pollStats struct {
	polls, processes int
	spent, slowest   time.Duration
}

func (st *pollStats) add(took time.Duration, processes int) {
	st.polls++
	st.spent += took
	st.slowest = max(st.slowest, took)
	st.processes = max(st.processes, processes)
}

// report prints only counts and timings, so it can go into the results doc.
func (st *pollStats) report(t *tracker, interval time.Duration) {
	var remote, onePoll int
	for _, f := range t.flows {
		if f.socket.remote.Port() == 0 {
			continue
		}
		remote++
		if f.first.Equal(f.last) {
			onePoll++
		}
	}
	fmt.Printf("\npolls %d every %s; poll took %s on average, %s at most; up to %d processes in agent trees\n",
		st.polls, interval, (st.spent / time.Duration(max(st.polls, 1))).Round(time.Microsecond),
		st.slowest.Round(time.Microsecond), st.processes)
	fmt.Printf("connections with a remote end %d; seen in only one poll %d\n", remote, onePoll)
}
