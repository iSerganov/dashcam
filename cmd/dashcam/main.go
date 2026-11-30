// Command dashcam answers questions about what AI coding agents did on this Mac, from the store
// that dashcamd writes.
package main

import (
	"os"
	"runtime/debug"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/store"
)

func main() {
	if err := newRootCmd(processEnv()).Execute(); err != nil {
		os.Exit(1)
	}
}

// app is what every command shares: the process it runs in, and the store it reads.
type app struct {
	env

	dataDir string
}

func newRootCmd(e env) *cobra.Command {
	a := &app{env: e}
	root := &cobra.Command{
		Use:          "dashcam",
		Short:        "Query what AI coding agents did on this Mac",
		Version:      version(),
		SilenceUsage: true,
	}
	root.SetOut(e.stdout)
	root.SetErr(e.stderr)
	root.PersistentFlags().StringVar(&a.dataDir, "data-dir", store.DefaultDataDir, "folder holding the events and the index")
	root.AddCommand(newVerifyCmd(a), newSessionsCmd(a), newQueryCmd(a), newExplainCmd(a), newStatusCmd(a))
	return root
}

func processEnv() env {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	return env{
		stdout:    os.Stdout,
		stderr:    os.Stderr,
		now:       time.Now,
		loc:       time.Local, //nolint:gosmopolitan // tables show times in the viewer's own zone on purpose
		home:      home,
		color:     colorOn(isatty.IsTerminal(os.Stdout.Fd()), os.Getenv),
		batch:     2000,
		retention: store.DefaultRetention,
	}
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return "(unknown)"
}
