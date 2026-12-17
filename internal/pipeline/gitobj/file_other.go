//go:build !darwin

package gitobj

import (
	"io/fs"
	"os"
	"syscall"
)

// openFlags opens a repository file without waiting for a writer when the file is a FIFO.
const openFlags = os.O_RDONLY | syscall.O_NONBLOCK

// checkFile returns an error unless fi is a regular file.
func checkFile(fi fs.FileInfo) error {
	if !fi.Mode().IsRegular() {
		return ErrCorrupt
	}
	return nil
}

// onLocalVolume reports true: only macOS tells a local volume here.
func onLocalVolume(string) bool { return true }

// ownerOf reports no owner: only macOS compares owners here.
func ownerOf(fs.FileInfo) (uint32, bool) { return 0, false }
