package main

import (
	"errors"
	"log/slog"

	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
)

var errNoCollector = errors.New("dashcamd has no Linux collector yet")

func collector(config, *slog.Logger) (source, func() ([]proctree.Proc, error), error) {
	return nil, nil, errNoCollector
}

func networkSources(config, *slog.Logger) network {
	return network{}
}

func newHasher() hasher {
	return nil
}

func usageReader() func(pid int) (procUsage, bool) {
	return nil
}

func lineageReader() func(pid int) []proctree.Proc {
	return nil
}

func newModelReader() modelReader {
	return nil
}
