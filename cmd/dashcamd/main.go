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

	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/termcolor"
	"github.com/iSerganov/dashcam/internal/version"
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
	// socket is the control socket's path, empty for none.
	socket string
	// check makes dashcamd check its flags and exit, for dashcam install.
	check bool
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
	if cfg.check {
		return 0
	}
	logger := newLogger(os.Stderr, termcolor.IsTerminal(os.Stderr))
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
		readPeer:  control.ReadPeer,
		running:   running,
		lineage:   lineageReader(),
		logger:    logger,
		now:       time.Now,
		loc:       time.Local, //nolint:gosmopolitan // the menu's "today" and times are the user's own zone on purpose
		host:      host,
		log:       launchdLog(os.Getenv, os.Stderr),
	}
	r.cutLog(ctx)
	logger.InfoContext(ctx, "dashcamd started", "pid", os.Getpid(), "version", version.String(), "retention", cfg.retention.String())
	if warning := cfg.retention.Warning(); warning != "" {
		logger.WarnContext(ctx, warning)
	}
	if cfg.socket != "" {
		r.approved = r.approval(ctx, control.DefineRight)
	}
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
	fs.StringVar(&cfg.socket, "socket", control.Path, "control socket for status, pause and resume requests, empty for none")
	agents := fs.String("agents", strings.Join(defaultAgents, ","), "comma-separated command names of the agents to record")
	days := fs.Int("retention-days", 14, "days to keep CRITICAL events and the sessions; no level is kept longer")
	fs.Func("retention-size", "most disk space the store may use, such as 500MiB or 2.5GiB (default 2.5GiB)", func(v string) error {
		size, err := parseSize(v)
		cfg.retention.MaxBytes = size
		return err
	})
	levelFlags(fs, &cfg.retention)
	fs.BoolVar(&cfg.check, "check", false, "check the flags and exit without recording")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("dashcamd takes only flags, not %q", fs.Arg(0))
	}
	if *days <= 0 {
		return config{}, fmt.Errorf("--retention-days must be positive, not %d", *days)
	}
	cfg.retention.MaxAge = time.Duration(*days) * 24 * time.Hour
	if err := checkLevelFlags(fs, cfg.retention); err != nil {
		return config{}, err
	}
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

// levelFlags adds a --retention-<level> flag for each level below CRITICAL, which sets its period
// in r.
func levelFlags(fs *flag.FlagSet, r *store.Retention) {
	for level := range r.LevelAge {
		name := event.Level(level).String()
		usage := fmt.Sprintf("how long to keep %s events, in whole hours or days such as 36h or 7d (default %s)",
			name, periodFlag(r.LevelAge[level]))
		fs.Func(levelFlag(event.Level(level)), usage, func(v string) error {
			period, err := parsePeriod(v)
			r.LevelAge[level] = period
			return err
		})
	}
}

func levelFlag(level event.Level) string {
	return "retention-" + strings.ToLower(level.String())
}

// checkLevelFlags refuses a level flag set longer than --retention-days: that level's events would
// outlive the session records that describe them. A level left at its default is kept no longer
// than --retention-days instead.
func checkLevelFlags(fs *flag.FlagSet, r store.Retention) error {
	var err error
	fs.Visit(func(f *flag.Flag) {
		for level, period := range r.LevelAge {
			if f.Name == levelFlag(event.Level(level)) && period > r.MaxAge && err == nil {
				err = fmt.Errorf("--%s %s keeps %s events longer than --retention-days %d keeps the sessions they belong to",
					f.Name, periodFlag(period), event.Level(level), int(r.MaxAge.Hours()/24))
			}
		}
	})
	return err
}

// parsePeriod reads a positive whole number of hours or days, such as 36h or 7d.
func parsePeriod(s string) (time.Duration, error) {
	unit := time.Hour
	num, ok := strings.CutSuffix(s, "h")
	if !ok {
		num, ok = strings.CutSuffix(s, "d")
		unit = 24 * time.Hour
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if !ok || err != nil || n <= 0 || n > int64(math.MaxInt64/unit) {
		return 0, fmt.Errorf("period %q: want a positive whole number of hours or days, such as 36h or 7d", s)
	}
	return time.Duration(n) * unit, nil
}

// periodFlag writes d as parsePeriod reads it, in days when it is more than one.
func periodFlag(d time.Duration) string {
	if d%(24*time.Hour) == 0 && d > 24*time.Hour {
		return strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "d"
	}
	return strconv.FormatInt(int64(d/time.Hour), 10) + "h"
}

var sizeUnits = []struct {
	suffix string
	shift  uint
}{{"KiB", 10}, {"MiB", 20}, {"GiB", 30}, {"TiB", 40}}

// parseSize reads a byte count with an optional binary unit, such as 500MiB or 2.5GiB. A part of a
// byte is dropped.
func parseSize(s string) (int64, error) {
	num, shift := s, uint(0)
	for _, u := range sizeUnits {
		if n, ok := strings.CutSuffix(s, u.suffix); ok {
			num, shift = n, u.shift
			break
		}
	}
	whole, frac, _ := strings.Cut(num, ".")
	n, err := strconv.ParseFloat(num, 64)
	bytes := math.Ldexp(n, int(shift))
	if err != nil || !digits(whole) || !digits(frac) || bytes < 1 || bytes >= math.MaxInt64 {
		return 0, fmt.Errorf("size %q: want a positive number of bytes, KiB, MiB, GiB or TiB, such as 2.5GiB", s)
	}
	return int64(bytes), nil
}

// digits reports whether s holds only the digits 0 to 9.
func digits(s string) bool {
	return strings.Trim(s, "0123456789") == ""
}
