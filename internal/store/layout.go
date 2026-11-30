// Package store joins the two halves of the store: the segments, which hold every record, and
// the index, which finds them. It fixes where both live inside a data folder.
package store

import (
	"errors"
	"io/fs"
	"path/filepath"
)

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

// DiskSize returns how many bytes the files in dataDir take: the segments, the index and its
// journal. A file removed while it walks, as retention does, counts as nothing. It needs only
// read access.
func DiskSize(dataDir string) (int64, error) {
	var size int64
	err := filepath.WalkDir(dataDir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		n, err := fileSize(d)
		size += n
		return err
	})
	return size, err
}

// fileSize is the size of the file d names, or 0 when the file is gone.
func fileSize(d fs.DirEntry) (int64, error) {
	info, err := d.Info()
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}
