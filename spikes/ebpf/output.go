//go:build linux && ebpf

package main

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"text/tabwriter"
)

// printTable aligns the columns of text, which has a tab between them.
func printTable(out io.Writer, text string) error {
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := io.WriteString(table, text); err != nil {
		return fmt.Errorf("print a table: %w", err)
	}
	if err := table.Flush(); err != nil {
		return fmt.Errorf("print a table: %w", err)
	}
	return nil
}

func command(ctx context.Context, args []string) *exec.Cmd {
	return exec.CommandContext(ctx, args[0], args[1:]...) //nolint:gosec // The commands come from the person who runs the spike.
}
