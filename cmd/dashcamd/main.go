// Command dashcamd is the Dashcam daemon: it records what AI coding agents do on this machine.
// On macOS it runs eslogger, keeps the events of agent process trees and writes them to the
// store, with the network flows of those trees, until it receives SIGINT or SIGTERM. Linux has no collector yet.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mattn/go-isatty"

	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/termcolor"
)

// defaultAgents are the command names of the agents dashcamd follows unless --agents says otherwise.
var defaultAgents = []string{"claude", "codex", "gemini", "cursor-agent", "grok", "aider"}

type config struct {
	dataDir   string
	eslogger  string
	nettop    string
	noNetwork bool
	agents    []string
	retention store.Retention
	timing    timing
}

func main() {
	os.Exit(start(os.Args[1:]))
}

func start(args []string) int {
	cfg, err := parseFlags(args)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "dashcamd:", err)
		return 2
	}
	logger := newLogger(os.Stderr, isatty.IsTerminal(os.Stderr.Fd()))
	src, running, err := collector(cfg, logger)
	if err != nil {
		logger.Error("dashcamd cannot record here", "err", err)
		return 1
	}
	host, err := os.Hostname()
	if err != nil {
		logger.Error("reading the host name failed", "err", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	r := &recorder{
		cfg:       cfg,
		src:       src,
		net:       networkSources(cfg, logger),
		hasher:    newHasher(),
		files:     newModelReader(),
		readUsage: usageReader(),
		running:   running,
		logger:    logger,
		now:       time.Now,
		host:      host,
	}
	logger.InfoContext(ctx, "dashcamd started", "pid", os.Getpid())
	if err := r.run(ctx); err != nil {
		logger.ErrorContext(ctx, "dashcamd stopped", "err", err)
		return 1
	}
	logger.InfoContext(ctx, "dashcamd stopped")
	return 0
}

// newLogger logs to w in JSON, or in coloured lines when w is a terminal.
func newLogger(w io.Writer, terminal bool) *slog.Logger {
	if !terminal {
		return slog.New(slog.NewJSONHandler(w, nil))
	}
	return slog.New(newColorHandler(w, termcolor.Enabled(terminal, os.Getenv)))
}

func parseFlags(args []string) (config, error) {
	cfg := config{retention: store.DefaultRetention, timing: defaultTiming}
	fs := flag.NewFlagSet("dashcamd", flag.ContinueOnError)
	fs.StringVar(&cfg.dataDir, "data-dir", store.DefaultDataDir, "folder that holds the store")
	fs.StringVar(&cfg.eslogger, "eslogger", "", "eslogger binary to run on macOS (default /usr/bin/eslogger)")
	fs.StringVar(&cfg.nettop, "nettop", "", "nettop binary to run on macOS (default /usr/bin/nettop)")
	fs.BoolVar(&cfg.noNetwork, "no-network", false, "do not record network flows")
	agents := fs.String("agents", strings.Join(defaultAgents, ","), "comma-separated command names of the agents to record")
	days := fs.Int("retention-days", 14, "days to keep HIGH and CRITICAL events and the sessions; no level is kept longer")
	fs.Func("retention-size", "most disk space the store may use, such as 500MiB (default 2560MiB, 2.5 GiB)", func(v string) error {
		size, err := parseSize(v)
		cfg.retention.MaxBytes = size
		return err
	})
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if *days <= 0 {
		return config{}, fmt.Errorf("--retention-days must be positive, not %d", *days)
	}
	cfg.retention.MaxAge = time.Duration(*days) * 24 * time.Hour
	for name := range strings.SplitSeq(*agents, ",") {
		if name = strings.TrimSpace(name); name != "" {
			cfg.agents = append(cfg.agents, name)
		}
	}
	if len(cfg.agents) == 0 {
		return config{}, errors.New("--agents names no agent")
	}
	return cfg, nil
}

var sizeUnits = []struct {
	suffix string
	shift  uint
}{{"KiB", 10}, {"MiB", 20}, {"GiB", 30}, {"TiB", 40}}

// parseSize reads a byte count with an optional binary unit, such as 20GiB.
func parseSize(s string) (int64, error) {
	num, shift := s, uint(0)
	for _, u := range sizeUnits {
		if n, ok := strings.CutSuffix(s, u.suffix); ok {
			num, shift = n, u.shift
			break
		}
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n <= 0 || n > math.MaxInt64>>shift {
		return 0, fmt.Errorf("size %q: want a positive whole number of bytes, KiB, MiB, GiB or TiB", s)
	}
	return n << shift, nil
}
