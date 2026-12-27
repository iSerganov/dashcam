package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/control"
)

var (
	errNotListening = errors.New("dashcamd is not listening: is it running?")
	errNeedsSudo    = errors.New("only an administrator can reach dashcamd: run it with sudo")
	errRefused      = errors.New("dashcamd answered")
)

func newPauseCmd(a *app) *cobra.Command {
	const forFlag, untilResumeFlag = "for", "until-resume"
	var length time.Duration
	var untilResume bool
	cmd := &cobra.Command{
		Use:   "pause (--for 15m | --until-resume)",
		Short: "Pause recording, for a set time or until dashcam resume; needs sudo",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// A length of 0 asks dashcamd to pause until resumed, so none may round down to it.
			if cmd.Flags().Changed(forFlag) && (length < time.Second || length%time.Second != 0) {
				return fmt.Errorf("%w --%s %s: use whole seconds, minutes or hours, such as 15m", errBadValue, forFlag, length)
			}
			if cmd.Flags().Changed(untilResumeFlag) && !untilResume {
				return fmt.Errorf("%w --%s=false: use --%s to set how long to pause", errBadValue, untilResumeFlag, forFlag)
			}
			return a.pause(cmd.Context(), length)
		},
	}
	cmd.Flags().DurationVar(&length, forFlag, 0, "how long to pause, such as 15m or 1h")
	cmd.Flags().BoolVar(&untilResume, untilResumeFlag, false, "pause until dashcam resume")
	cmd.MarkFlagsOneRequired(forFlag, untilResumeFlag)
	cmd.MarkFlagsMutuallyExclusive(forFlag, untilResumeFlag)
	return cmd
}

func newResumeCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "resume",
		Short: "Start recording again after dashcam pause; needs sudo",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := a.ask(cmd.Context(), control.Request{Op: control.OpResume}); err != nil {
				return err
			}
			_, err := fmt.Fprintln(a.stdout, "recording resumed")
			return err
		},
	}
}

// pause pauses recording for length, or until resumed when it is 0.
func (a *app) pause(ctx context.Context, length time.Duration) error {
	reply, err := a.ask(ctx, control.Request{Op: control.OpPause, ForSeconds: int64(length / time.Second)})
	if err != nil {
		return err
	}
	until := "resumed"
	if reply.Paused != nil && !reply.Paused.Until.IsZero() {
		until = reply.Paused.Until.In(a.loc).Format(fullTime)
	}
	_, err = fmt.Fprintln(a.stdout, "recording paused until "+until)
	return err
}

// ask sends req to dashcamd, and returns an error when dashcamd did not do what it asks. With
// errRefused comes the reply, which can hold a part of the answer.
func (a *app) ask(ctx context.Context, req control.Request) (control.Reply, error) {
	reply, err := control.Ask(ctx, a.socket, req)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ECONNREFUSED):
		return control.Reply{}, fmt.Errorf("%w (looked at %s)", errNotListening, a.socket)
	case errors.Is(err, fs.ErrPermission):
		return control.Reply{}, errNeedsSudo
	case err != nil:
		return control.Reply{}, err
	case reply.Error != "":
		return reply, fmt.Errorf("%w: %s", errRefused, reply.Error)
	}
	return reply, nil
}
