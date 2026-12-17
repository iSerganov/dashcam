//go:build darwin && !cgo

package sockets

// Available reports whether this build can read sockets. Without cgo it cannot.
func Available() bool { return false }

// Snapshot returns nothing in a build without cgo; check Available first.
func Snapshot([]int) []Process { return nil }

// UsageOf reads nothing in a build without cgo; check Available first.
func UsageOf(int) (Usage, bool) { return Usage{}, false }
