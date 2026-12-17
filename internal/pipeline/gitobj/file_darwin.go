//go:build darwin

package gitobj

import (
	"io/fs"
	"syscall"

	"golang.org/x/sys/unix"
)

// openFlags opens a repository file without following a symlink at the end of its path, and
// without waiting for a writer when the file is a FIFO.
const openFlags = unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_CLOEXEC

// checkFile returns an error unless fi is a regular file whose content is on disk. A FIFO or a
// device would block or never end, and reading a file whose content is in cloud storage would
// download it.
func checkFile(fi fs.FileInfo) error {
	if !fi.Mode().IsRegular() {
		return ErrCorrupt
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Flags&unix.SF_DATALESS != 0 {
		return ErrNotLocal
	}
	return nil
}

// onLocalVolume reports whether the folder dir is on a local volume, where a read cannot wait
// on the network.
func onLocalVolume(dir string) bool {
	var st unix.Statfs_t
	return unix.Statfs(dir, &st) == nil && st.Flags&unix.MNT_LOCAL != 0
}

// ownerOf returns the user that owns the file fi describes.
func ownerOf(fi fs.FileInfo) (uint32, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}
