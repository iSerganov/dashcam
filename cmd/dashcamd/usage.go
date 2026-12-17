package main

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
)

// usageEvery is how often the recorder samples the usage of the processes it tracks.
const usageEvery = time.Second

// procUsage is what a process used from its start: what sockets.UsageOf reads, in a type every
// platform builds.
type procUsage struct {
	cpu                   time.Duration
	diskRead, diskWritten int64
	peakMem               int64
	// born tells the process from a later one with its PID.
	born uint64
}

// usageSample is a process's usage and when it was read.
type usageSample struct {
	usage procUsage
	at    time.Time
}

// sampleUsage reads the usage of every tracked process, at most once per usageEvery. A process
// that can no longer be read keeps its last sample, for its exit to fall back on; a process the
// tree no longer tracks loses it.
func (r *recorder) sampleUsage() {
	now := r.now()
	if r.readUsage == nil || now.Sub(r.lastUsage) < usageEvery {
		return
	}
	r.lastUsage = now
	pids := r.tree.PIDs()
	samples := make(map[int]usageSample, len(pids))
	for _, pid := range pids {
		if u, read := r.readUsage(pid); read {
			samples[pid] = usageSample{usage: u, at: now}
		} else if last, had := r.usage[pid]; had {
			samples[pid] = last
		}
	}
	r.usage = samples
}

// fillUsage adds to the exit ev the usage of its process: read at the exit when the process can
// still be read and is the one last sampled under its PID, or else the last sample, with its time.
// A process that exited before its first sample and can no longer be read gets none.
func (r *recorder) fillUsage(ev *event.Event) {
	pid := ev.Proc.PID
	last, sampled := r.usage[pid]
	delete(r.usage, pid)
	use, at := last.usage, last.at
	if r.readUsage != nil {
		if u, read := r.readUsage(pid); read && (!sampled || u.born == last.usage.born) {
			use, at, sampled = u, time.Time{}, true
		}
	}
	if !sampled {
		return
	}
	if ev.Proc.Exit == nil {
		ev.Proc.Exit = &event.Exit{}
	}
	x := ev.Proc.Exit
	x.CPUMS, x.PeakMem = use.cpu.Milliseconds(), use.peakMem
	x.DiskRead, x.DiskWritten, x.SampledAt = use.diskRead, use.diskWritten, at
}

// markWrittenExec sets WrittenInSession on an exec of a program or script its session wrote: the
// executable, the script a shebang line ran, or the script an interpreter was given, as in
// python3 build.py.
func (r *recorder) markWrittenExec(ev *event.Event, script string) {
	id := ev.Session.ID
	for _, path := range []string{ev.Proc.Exe, script, interpreted(ev.Proc)} {
		if path != "" && r.sessions.WrittenIn(id, path) {
			ev.Proc.WrittenInSession = true
			return
		}
	}
}

// interpreters are the programs that run a script named as their first argument.
var interpreters = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true,
	"python": true, "python3": true, "node": true, "ruby": true, "perl": true, "php": true, "osascript": true,
}

// interpreted returns the script an interpreter p runs, its first argument that is not a flag,
// as a path from p's working folder; "" when p is no interpreter. A flag's value, as in
// bash -c "make", can be taken for the script, and then matches no written file.
func interpreted(p event.Proc) string {
	name := filepath.Base(p.Exe)
	if !interpreters[name] && !strings.HasPrefix(name, "python3.") {
		return ""
	}
	for _, arg := range p.Args[min(1, len(p.Args)):] {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		if filepath.IsAbs(arg) || p.Cwd == "" {
			return filepath.Clean(arg)
		}
		return filepath.Join(p.Cwd, arg)
	}
	return ""
}

// addDetail adds what eslogger does not say: the usage of a process that exits, and whether an
// exec runs a file its session wrote.
func (r *recorder) addDetail(rec *eslogger.Record, ev *event.Event) {
	if ev.Kind == event.KindProcExit {
		r.fillUsage(ev)
	}
	if ev.Kind == event.KindProcExec {
		r.markWrittenExec(ev, rec.Script)
	}
}
