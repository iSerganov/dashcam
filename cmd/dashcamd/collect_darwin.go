package main

import (
	"log/slog"

	"github.com/iSerganov/dashcam/internal/collect/darwin/dnscap"
	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/collect/darwin/filehash"
	"github.com/iSerganov/dashcam/internal/collect/darwin/nettop"
	"github.com/iSerganov/dashcam/internal/collect/darwin/sessionfile"
	"github.com/iSerganov/dashcam/internal/collect/darwin/sockets"
	"github.com/iSerganov/dashcam/internal/pipeline/flows"
	"github.com/iSerganov/dashcam/internal/pipeline/gitdiff"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
)

func collector(cfg config, logger *slog.Logger) (source, func() ([]proctree.Proc, error), error) {
	return eslogger.New(eslogger.Config{Path: cfg.eslogger, Logger: logger}), proctree.Running, nil
}

// networkSources returns the socket reader, nettop and the DNS capture. A build without cgo
// cannot read sockets.
func networkSources(cfg config, logger *slog.Logger) network {
	n := network{
		counter: nettop.New(nettop.Config{Path: cfg.nettop, Logger: logger}),
		capture: dnscap.New(dnscap.Config{Logger: logger}),
	}
	if sockets.Available() {
		n.sockets = snapshot
	}
	return n
}

func snapshot(pids []int) []flows.Process {
	procs := sockets.Snapshot(pids)
	out := make([]flows.Process, len(procs))
	for i, p := range procs {
		socks := make([]flows.Socket, len(p.Sockets))
		for j, s := range p.Sockets {
			socks[j] = flows.Socket{Proto: string(s.Proto), Local: s.Local, Remote: s.Remote, State: s.State}
		}
		out[i] = flows.Process{PID: p.PID, Start: p.Start, Sockets: socks}
	}
	return out
}

// lineageReader returns proctree.Lineage, which reads a process's parents for the scorer.
func lineageReader() func(pid int) []proctree.Proc {
	return proctree.Lineage
}

// Hash workers and queue length: placeholders, to be set from a measured agent session.
const hashWorkers, hashQueue = 2, 256

func newHasher() hasher {
	return filehash.New(hashWorkers, hashQueue, filehash.MaxSize, gitdiff.Count)
}

// modelQueue is how many session-file reads and forgotten sessions wait for the reader.
const modelQueue = 256

func newModelReader() modelReader {
	return sessionfile.New(modelQueue)
}

// usageReader returns sockets.UsageOf as the recorder takes it, or nil in a build that cannot
// read libproc.
func usageReader() func(pid int) (procUsage, bool) {
	if !sockets.Available() {
		return nil
	}
	return func(pid int) (procUsage, bool) {
		u, read := sockets.UsageOf(pid)
		return procUsage{
			cpu: u.CPU, diskRead: u.DiskRead, diskWritten: u.DiskWritten, peakMem: u.PeakMem, born: u.Born,
		}, read
	}
}
