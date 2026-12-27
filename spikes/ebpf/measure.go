//go:build linux && ebpf

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/ringbuf"
	"golang.org/x/sys/unix"
)

// machineCores is the machine that the 3% limit is a share of.
const machineCores = 4

// target is whose events to measure: a running process's tree, a command's, or everyone's.
type target struct {
	pid     int
	all     bool
	command []string
}

// attached is one measured program: a probe that reports events, or a stub on a planned hook.
type attached struct {
	name    string
	program *ebpf.Program
	before  ebpf.ProgramStats
}

// cost is what one program used while it was measured.
type cost struct {
	name    string
	runs    uint64
	missed  uint64
	runtime time.Duration
}

// tally counts events without keeping them.
type tally struct {
	events map[kind]uint64
	bytes  uint64
}

// rig is everything that a measurement attaches.
type rig struct {
	loader   *loader
	recorder *probe
	probes   []*probe
	programs []attached
	missing  int
}

func (r *rig) close() error {
	errs := make([]error, 0, len(r.probes)+1)
	for _, p := range r.probes {
		errs = append(errs, p.close())
	}
	return errors.Join(append(errs, r.loader.close())...)
}

// newRig attaches the recording probes, and the stub to every other hook that the product will
// use, so the cost covers all of them.
func newRig(w watch) (*rig, error) {
	l, err := newLoader(w)
	if err != nil {
		return nil, err
	}
	r := &rig{loader: l}
	if r.recorder, err = l.load(recorders...); err != nil {
		return nil, errors.Join(err, r.close())
	}
	r.probes = append(r.probes, r.recorder)
	for _, name := range recorders {
		r.programs = append(r.programs, attached{name: name, program: r.recorder.Programs[name]})
	}
	done := map[string]bool{
		"sched_process_exec": true, "sched_process_fork": true, "sched_process_exit": true,
		"security_file_open": true, "tcp_connect": true, "udp_sendmsg": true, "udpv6_sendmsg": true,
	}
	for _, a := range activities() {
		r.attachBest(a.hooks, done)
	}
	return r, nil
}

// attachBest puts the stub on the first of the hooks that this kernel has.
func (r *rig) attachBest(hooks []hook, done map[string]bool) {
	for _, h := range hooks {
		if done[h.fn] {
			return
		}
		p, err := r.loader.loadHook(h)
		if err != nil {
			continue
		}
		done[h.fn] = true
		r.probes = append(r.probes, p)
		for _, program := range p.Programs {
			r.programs = append(r.programs, attached{name: h.fn, program: program})
		}
		return
	}
	r.missing++
}

// runMeasure counts the events and the processor time of all probes until the time is up or what it
// measures ends.
func runMeasure(ctx context.Context, out io.Writer, t target) (err error) {
	r, err := newRig(watch{all: t.all})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.close()) }()
	reader, err := ringbuf.NewReader(r.recorder.Maps[probesMapEvents])
	if err != nil {
		return fmt.Errorf("read the events: %w", err)
	}
	counted := make(chan tally)
	go func() { counted <- countEvents(reader) }()

	stats, err := ebpf.EnableStats(unix.BPF_STATS_RUN_TIME)
	if err != nil {
		return errors.Join(fmt.Errorf("turn on the kernel's BPF statistics: %w", err), reader.Close())
	}
	defer func() { err = errors.Join(err, stats.Close()) }()
	for i := range r.programs {
		if err := r.programs[i].read(&r.programs[i].before); err != nil {
			return errors.Join(err, reader.Close())
		}
	}
	cpu, err := ownCPU()
	if err != nil {
		return errors.Join(err, reader.Close())
	}
	began := time.Now()
	runErr := r.watch(ctx, t)
	elapsed := time.Since(began)
	costs, costErr := r.costs()
	// The reader still has to work through what is in the buffer. That is a part of its cost.
	if err := errors.Join(runErr, costErr, r.recorder.detach(), reader.Flush()); err != nil {
		return errors.Join(err, reader.Close())
	}
	seen := <-counted
	readerCPU, err := ownCPU()
	if err := errors.Join(err, reader.Close()); err != nil {
		return err
	}
	return r.report(out, report{elapsed: elapsed, readerCPU: readerCPU - cpu, costs: costs, seen: seen})
}

func (a attached) read(into *ebpf.ProgramStats) error {
	stats, err := a.program.Stats()
	if err != nil {
		return fmt.Errorf("read the statistics of %s: %w", a.name, err)
	}
	*into = *stats
	return nil
}

// watch puts the target into the process tree and waits for it.
func (r *rig) watch(ctx context.Context, t target) (err error) {
	if len(t.command) > 0 {
		return r.runCommand(ctx, t.command)
	}
	if t.all {
		<-ctx.Done()
		return nil
	}
	p, err := openProcess(t.pid)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.close()) }()
	if err := r.loader.addTree(t.pid); err != nil {
		return err
	}
	return p.wait(ctx)
}

// runCommand runs a command whose processes are all in the tree. This program joins the tree while
// it starts it, since the probes add only what a member starts.
func (r *rig) runCommand(ctx context.Context, args []string) error {
	cmd := command(ctx, args)
	cmd.Stderr = os.Stderr
	if err := r.loader.add(os.Getpid()); err != nil {
		return err
	}
	err := cmd.Start()
	if leave := r.loader.tree.Delete(treeKey(os.Getpid())); leave != nil {
		return fmt.Errorf("leave the process tree: %w", leave)
	}
	if err != nil {
		return err
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return fmt.Errorf("the measured command was cut short: %w", ctx.Err())
	}
	if err != nil {
		return fmt.Errorf("the measured command: %w", err)
	}
	return nil
}

// countEvents reads events until the reader is flushed or closed.
func countEvents(reader *ringbuf.Reader) tally {
	t := tally{events: map[kind]uint64{}}
	var record ringbuf.Record
	for reader.ReadInto(&record) == nil {
		e, err := parseEvent(record.RawSample)
		if err != nil {
			continue
		}
		t.events[e.kind]++
		t.bytes += uint64(len(record.RawSample))
	}
	return t
}

func (r *rig) costs() ([]cost, error) {
	costs := make([]cost, 0, len(r.programs))
	for _, a := range r.programs {
		var after ebpf.ProgramStats
		if err := a.read(&after); err != nil {
			return nil, err
		}
		costs = append(costs, cost{
			name:    a.name,
			runs:    after.RunCount - a.before.RunCount,
			missed:  after.RecursionMisses - a.before.RecursionMisses,
			runtime: after.Runtime - a.before.Runtime,
		})
	}
	slices.SortFunc(costs, func(a, b cost) int { return cmp.Compare(b.runtime, a.runtime) })
	return costs, nil
}

type report struct {
	elapsed   time.Duration
	readerCPU time.Duration
	costs     []cost
	seen      tally
}

// share is a processor time as percentages of one core and of the machine the limit is for.
func (rep report) share(used time.Duration) string {
	core := 100 * used.Seconds() / rep.elapsed.Seconds()
	return fmt.Sprintf("%.2f%% of one core, %.2f%% of %d cores", core, core/machineCores, machineCores)
}

func (r *rig) report(out io.Writer, rep report) error {
	lost, err := r.recorder.counter(counterLost)
	if err != nil {
		return err
	}
	otherDNS, err := r.recorder.counter(counterOtherDNS)
	if err != nil {
		return err
	}
	memory, err := peakMemory()
	if err != nil {
		return err
	}
	var probes time.Duration
	var missed uint64
	for _, c := range rep.costs {
		probes += c.runtime
		missed += c.missed
	}
	table := &strings.Builder{}
	fmt.Fprintf(table, "measured for\t%.0f s\n", rep.elapsed.Seconds())
	fmt.Fprintf(table, "probes\t%s\n", rep.share(probes))
	fmt.Fprintf(table, "reader\t%s\n", rep.share(rep.readerCPU))
	fmt.Fprintf(table, "together\t%s\n", rep.share(probes+rep.readerCPU))
	fmt.Fprintf(table, "reader's memory\t%d MiB at most\n", memory)
	fmt.Fprintf(table, "events lost, buffer full\t%d\n", lost)
	fmt.Fprintf(table, "calls skipped by the kernel\t%d\n", missed)
	fmt.Fprintf(table, "DNS questions from other processes\t%d\n", otherDNS)
	fmt.Fprintf(table, "activities with no hook here\t%d\n", r.missing)
	fmt.Fprintln(table, "\nEVENT\tCOUNT\tPER SECOND")
	for _, k := range []kind{kindExec, kindOpen, kindConnect, kindDNS} {
		n := rep.seen.events[k]
		fmt.Fprintf(table, "%s\t%d\t%.1f\n", k, n, float64(n)/rep.elapsed.Seconds())
	}
	fmt.Fprintf(table, "bytes\t%d\t%.0f\n", rep.seen.bytes, float64(rep.seen.bytes)/rep.elapsed.Seconds())
	fmt.Fprintln(table, "\nPROGRAM\tCALLS\tNS PER CALL\tTOTAL MS")
	for _, c := range rep.costs {
		if c.runs > 0 {
			fmt.Fprintf(table, "%s\t%d\t%.0f\t%.1f\n", c.name, c.runs, float64(c.runtime)/float64(c.runs), float64(c.runtime.Microseconds())/1000)
		}
	}
	return printTable(out, table.String())
}

// runOverhead times a command with and without the probes, in turns, and compares the medians.
func runOverhead(ctx context.Context, out io.Writer, rounds int, args []string) error {
	var without, with []time.Duration
	for range rounds {
		plain, err := timeCommand(ctx, args)
		if err != nil {
			return err
		}
		probed, err := timeProbed(ctx, args)
		if err != nil {
			return err
		}
		without, with = append(without, plain), append(with, probed)
	}
	a, b := median(without), median(with)
	return printTable(out, fmt.Sprintf("median of %d runs: %.2f s without probes, %.2f s with them, %+.1f%%\n",
		rounds, a.Seconds(), b.Seconds(), 100*(b.Seconds()/a.Seconds()-1)))
}

func timeCommand(ctx context.Context, args []string) (time.Duration, error) {
	began := time.Now()
	if err := command(ctx, args).Run(); err != nil {
		return 0, fmt.Errorf("the timed command: %w", err)
	}
	return time.Since(began), nil
}

func timeProbed(ctx context.Context, args []string) (_ time.Duration, err error) {
	r, err := newRig(watch{})
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, r.close()) }()
	reader, err := ringbuf.NewReader(r.recorder.Maps[probesMapEvents])
	if err != nil {
		return 0, fmt.Errorf("read the events: %w", err)
	}
	counted := make(chan tally)
	go func() { counted <- countEvents(reader) }()
	began := time.Now()
	err = r.runCommand(ctx, args)
	took := time.Since(began)
	err = errors.Join(err, reader.Close())
	<-counted
	return took, err
}

func median[T cmp.Ordered](d []T) T {
	slices.Sort(d)
	return d[len(d)/2]
}
