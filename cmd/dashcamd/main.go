// Command dashcamd is the Dashcam daemon: it records what AI coding agents do on this Mac.
// It runs until it receives SIGINT or SIGTERM.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	run(ctx, slog.New(slog.NewJSONHandler(os.Stderr, nil)))
}

func run(ctx context.Context, logger *slog.Logger) {
	logger.InfoContext(ctx, "dashcamd started", "pid", os.Getpid())
	<-ctx.Done()
	logger.InfoContext(context.WithoutCancel(ctx), "dashcamd stopped")
}
