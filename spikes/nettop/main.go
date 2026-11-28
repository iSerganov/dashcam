//go:build darwin

// Command spike-nettop checks whether nettop's per-flow byte counts can be trusted, above all
// for flows shorter than nettop's one-second sample interval. It sends known amounts of data
// over local TCP connections of different lengths while nettop watches, then compares what
// nettop reported with what was sent. It is a Phase 0 spike (doc/phase-0.md, G8).
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"text/tabwriter"
	"time"
)

const (
	flowBytes = 256 << 10
	chunks    = 8
	// gap between flows keeps each one in samples of its own.
	gap = 1500 * time.Millisecond
)

var durations = []time.Duration{100 * time.Millisecond, 500 * time.Millisecond, time.Second, 5 * time.Second}

type sent struct {
	duration time.Duration
	port     uint16
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "spike-nettop:", err)
		os.Exit(1)
	}
}

func run() error {
	repeat := flag.Int("repeat", 3, "how many flows of each length to send")
	flag.Parse()
	ctx := context.Background()

	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer func() { _ = listener.Close() }()
	go drain(listener)

	var plan []time.Duration
	total := 2 * time.Second
	for range *repeat {
		for _, d := range durations {
			plan = append(plan, d)
			total += d + gap
		}
	}
	// nettop only flushes its output when it exits, so it is given a fixed number of samples
	// that outlasts every flow.
	var out bytes.Buffer
	nettop := nettopCommand(ctx, int(total.Seconds())+3)
	nettop.Stdout = &out
	if err := nettop.Start(); err != nil {
		return fmt.Errorf("start nettop: %w", err)
	}
	time.Sleep(time.Second)

	var flows []sent
	for _, d := range plan {
		port, err := transfer(ctx, listener.Addr().String(), d)
		if err != nil {
			return err
		}
		flows = append(flows, sent{duration: d, port: port})
		time.Sleep(gap)
	}
	if err := nettop.Wait(); err != nil {
		return fmt.Errorf("nettop: %w", err)
	}
	report(os.Stdout, flows, bytesByPort(&out))
	return nil
}

// nettopCommand watches this process's loopback TCP flows for the given number of one-second
// samples, printing exact byte counts as CSV.
func nettopCommand(ctx context.Context, samples int) *exec.Cmd {
	return exec.CommandContext(ctx, "nettop", "-L", strconv.Itoa(samples), "-s", "1", //nolint:gosec // the arguments are numbers this program computed
		"-n", "-x", "-m", "tcp", "-t", "loopback", "-p", strconv.Itoa(os.Getpid()))
}

// transfer sends flowBytes to addr in equal chunks spread over d, closes the connection, and
// returns the connection's local port.
func transfer(ctx context.Context, addr string, d time.Duration) (uint16, error) {
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", addr)
	if err != nil {
		return 0, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close() }()
	chunk := make([]byte, flowBytes/chunks)
	for range chunks {
		if _, err := conn.Write(chunk); err != nil {
			return 0, fmt.Errorf("send: %w", err)
		}
		time.Sleep(d / chunks)
	}
	local, err := netip.ParseAddrPort(conn.LocalAddr().String())
	if err != nil {
		return 0, fmt.Errorf("read local address: %w", err)
	}
	return local.Port(), nil
}

func drain(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = conn.Close() }()
			_, _ = io.Copy(io.Discard, conn)
		}()
	}
}

func report(w io.Writer, flows []sent, seen map[uint16]int64) {
	type row struct {
		flows, seen, exact int
		captured           float64
	}
	rows := map[time.Duration]*row{}
	for _, f := range flows {
		r := rows[f.duration]
		if r == nil {
			r = &row{}
			rows[f.duration] = r
		}
		r.flows++
		if got, ok := seen[f.port]; ok {
			r.seen++
			r.captured += float64(got) / flowBytes
			if got == flowBytes {
				r.exact++
			}
		}
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	_, _ = fmt.Fprintf(tw, "FLOW LENGTH\tFLOWS\tSEEN BY NETTOP\tBYTES EXACT\tBYTES CAPTURED\t\n")
	for _, d := range durations {
		if r := rows[d]; r != nil {
			// captured averages over every flow, so a flow nettop never saw counts as 0%.
			_, _ = fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%.0f%%\t\n", d, r.flows, r.seen, r.exact, 100*r.captured/float64(r.flows))
		}
	}
	_ = tw.Flush()
	_, _ = fmt.Fprintf(w, "\neach flow sent %d bytes in %d chunks; nettop sampled every 1 s\n", flowBytes, chunks)
}
