package main

import (
	"log/slog"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
)

func collector(cfg config, logger *slog.Logger) (source, func() ([]proctree.Proc, error), error) {
	return eslogger.New(eslogger.Config{Path: cfg.eslogger, Logger: logger}), proctree.Running, nil
}
