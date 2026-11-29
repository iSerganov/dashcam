// Package store joins the two halves of the store: the segments, which hold every record, and
// the index, which finds them. It fixes where both live inside a data folder.
package store

import "path/filepath"

// DefaultDataDir is where dashcamd keeps the store.
const DefaultDataDir = "/Library/Application Support/Dashcam"

// EventsDir returns the folder that holds the segments of the store in dataDir.
func EventsDir(dataDir string) string {
	return filepath.Join(dataDir, "events")
}

// IndexPath returns the path of the index of the store in dataDir.
func IndexPath(dataDir string) string {
	return filepath.Join(dataDir, "index.db")
}
