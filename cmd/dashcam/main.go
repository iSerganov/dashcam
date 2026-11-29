// Command dashcam answers questions about what AI coding agents did on this Mac, from the store
// that dashcamd writes.
package main

import (
	"os"
	"runtime/debug"

	"github.com/spf13/cobra"
)

func main() {
	if err := newRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "dashcam",
		Short:        "Query what AI coding agents did on this Mac",
		Version:      version(),
		SilenceUsage: true,
	}
	root.AddCommand(newVerifyCmd())
	return root
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return "(unknown)"
}
