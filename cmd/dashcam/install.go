package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/service"
	"github.com/iSerganov/dashcam/internal/termcolor"
)

var (
	errNotRoot      = errors.New("this changes system folders: run it with sudo")
	errNotMac       = errors.New("dashcamd can be installed only on macOS")
	errFixedPlace   = errors.New("an installed dashcamd always uses the default folder and socket")
	errFlagsUnclear = errors.New("put dashcamd's flags after --, as in: dashcam install -- --retention-size 5GiB")
)

func newInstallCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "install [-- dashcamd flags]",
		Short: "Install or upgrade dashcamd as a service that starts with the Mac; needs sudo",
		Long: `Installs dashcamd, dashcam and Dashcam.app from the folder this dashcam is in, and starts dashcamd
now and at every boot. Run it again after an upgrade.

Flags after -- are dashcamd's own. They are kept by later installs that give none; -- alone clears
them.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			var flags []string // nil keeps the installed flags
			switch cmd.ArgsLenAtDash() {
			case -1:
				if len(args) > 0 {
					return errFlagsUnclear
				}
			case 0:
				flags = append([]string{}, args...)
			default:
				return errFlagsUnclear
			}
			i, err := a.installer(cmd)
			if err != nil {
				return err
			}
			ctx, stop := withHangup(cmd.Context())
			defer stop()
			if err := i.Install(ctx, flags); err != nil || ctx.Err() != nil {
				return err
			}
			// Install did its work whatever doctor finds, such as Full Disk Access still to give.
			_, _ = fmt.Fprintln(a.stdout)
			if err := a.doctor(ctx, outputTable); !errors.Is(err, errUnhealthy) {
				return err
			}
			return nil
		},
	}
}

func newUninstallCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Stop dashcamd and remove what install put on the Mac, but keep the store; needs sudo",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			i, err := a.installer(cmd)
			if err != nil {
				return err
			}
			ctx, stop := withHangup(cmd.Context())
			defer stop()
			return i.Uninstall(ctx)
		},
	}
}

func (a *app) installer(cmd *cobra.Command) (*service.Installer, error) {
	if cmd.Flags().Changed("data-dir") || cmd.Flags().Changed("socket") {
		return nil, errFixedPlace
	}
	if runtime.GOOS != "darwin" {
		return nil, errNotMac
	}
	if os.Geteuid() != 0 {
		return nil, errNotRoot
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	// Homebrew's dashcam is a link, and dashcamd is next to the file it leads to.
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return nil, fmt.Errorf("find the folder dashcam is in: %w", err)
	}
	return &service.Installer{
		Root: "/", Source: filepath.Dir(self), Run: runCommand, Chown: os.Lchown, Out: a.stdout,
		Interactive: termcolor.IsTerminal(os.Stdout), Timing: service.DefaultTiming,
	}, nil
}

// withHangup cancels the context when the terminal closes or the reader of the output goes away.
// Either would otherwise end dashcam at once, with dashcamd stopped and its files half replaced.
func withHangup(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, syscall.SIGHUP, syscall.SIGPIPE)
}

// runCommand runs a command in a session of its own. In dashcam's, a Ctrl-C would go from the
// terminal straight to the command, also to one that ctx protects from it.
func runCommand(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // the installer names every program by its full path
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.CombinedOutput()
	return string(out), err
}
