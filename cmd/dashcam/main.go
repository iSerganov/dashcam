// Command dashcam answers questions about what AI coding agents did on this Mac, from the store
// that dashcamd writes.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/service"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/termcolor"
	"github.com/iSerganov/dashcam/internal/version"
)

func main() {
	// Ctrl-C cancels the context, which is how tail and query --follow end with status 0.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newRootCmd(processEnv()).ExecuteContext(ctx)
	stop()
	if err != nil {
		os.Exit(1)
	}
}

// app is what every command shares: the process it runs in, and the store it reads.
type app struct {
	env

	dataDir string
	// socket is where dashcamd takes requests to pause and resume.
	socket string
}

func newRootCmd(e env) *cobra.Command {
	a := &app{env: e}
	root := &cobra.Command{
		Use:          "dashcam",
		Short:        "Query what AI coding agents did on this Mac",
		Version:      e.version,
		SilenceUsage: true,
	}
	root.SetOut(e.stdout)
	root.SetErr(e.stderr)
	root.PersistentFlags().StringVar(&a.dataDir, "data-dir", store.DefaultDataDir, "folder holding the events and the index")
	root.PersistentFlags().StringVar(&a.socket, "socket", control.Path, "dashcamd's control socket, for pause and resume")
	root.AddCommand(newVerifyCmd(a), newSessionsCmd(a), newQueryCmd(a), newExplainCmd(a), newStatusCmd(a), newTailCmd(a),
		newPauseCmd(a), newResumeCmd(a), newInstallCmd(a), newUninstallCmd(a), newDoctorCmd(a))
	return root
}

func processEnv() env {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	return env{
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		now:        time.Now,
		loc:        time.Local, //nolint:gosmopolitan // tables show times in the viewer's own zone on purpose
		home:       home,
		color:      termcolor.Enabled(termcolor.IsTerminal(os.Stdout), os.Getenv),
		batch:      2000,
		retention:  store.DefaultRetention,
		poll:       time.Second,
		version:    version.String(),
		serviceDir: store.DefaultDataDir,
		inspect:    (&service.Installer{Root: "/", Run: runCommand}).Inspect,
	}
}
