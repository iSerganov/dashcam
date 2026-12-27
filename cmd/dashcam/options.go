package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/service"
	"github.com/iSerganov/dashcam/internal/store"
)

var (
	errNoStore   = errors.New("no store yet: is dashcamd running?")
	errBadTime   = errors.New("bad time")
	errBadOutput = errors.New("bad output format")
	errBadValue  = errors.New("bad value")
)

// env is what a command takes from the process it runs in. Tests fix every field, so the output
// does not depend on the machine.
type env struct {
	stdout, stderr io.Writer
	now            func() time.Time
	loc            *time.Location
	home           string
	color          bool
	// batch is how many events --all reads from the store at a time.
	batch int
	// retention is how much history the store is meant to keep, for the size-cap notice.
	retention store.Retention
	// poll is how often --follow asks the index for new events.
	poll time.Duration
	// version is this dashcam's version.
	version string
	// serviceDir is the data folder of the installed dashcamd, and inspect looks at its install.
	serviceDir string
	inspect    func(ctx context.Context) service.Inspection
}

func (a *app) openReader(ctx context.Context) (*store.Reader, error) {
	if _, err := os.Stat(store.IndexPath(a.dataDir)); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w (looked in %s)", errNoStore, a.dataDir)
	} else if err != nil {
		return nil, err
	}
	return store.OpenReader(ctx, a.dataDir)
}

// parseTime reads a --since or --until value: a duration back from now, such as 90m, 2h or 7d,
// an RFC 3339 timestamp, or a date YYYY-MM-DD in loc.
func parseTime(v string, now time.Time, loc *time.Location) (time.Time, error) {
	if days, ok := strings.CutSuffix(v, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n >= 0 {
			return now.AddDate(0, 0, -n), nil
		}
	}
	if d, err := time.ParseDuration(v); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation(time.DateOnly, v, loc); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%w %q: use a duration such as 2h or 7d, an RFC 3339 time, or a date YYYY-MM-DD", errBadTime, v)
}

// pick returns the choice that v names, for a flag such as --sort.
func pick[T any](flag, v string, choices map[string]T) (T, error) {
	if c, ok := choices[v]; ok {
		return c, nil
	}
	var zero T
	return zero, fmt.Errorf("%w --%s %q: use %s", errBadValue, flag, v, strings.Join(slices.Sorted(maps.Keys(choices)), " or "))
}

// output is a command's output format, for --output.
type output string

const (
	outputTable  output = "table"
	outputJSON   output = "json"
	outputNDJSON output = "ndjson"
)

func (o *output) String() string { return string(*o) }

func (o *output) Set(v string) error {
	switch output(v) {
	case outputTable, outputJSON, outputNDJSON:
		*o = output(v)
		return nil
	}
	return fmt.Errorf("%w %q: use table, json or ndjson", errBadOutput, v)
}

func (o *output) Type() string { return "format" }
