// Package version says which version of Dashcam a binary is.
package version

import "runtime/debug"

// set is the version given to the linker by make VERSION=…, for a build from a source archive,
// which has no git history to read it from.
var set string

// String returns the version the binary was built with.
func String() string {
	if set != "" {
		return set
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return "(unknown)"
}
