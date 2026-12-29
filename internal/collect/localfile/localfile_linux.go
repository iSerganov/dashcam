package localfile

import "golang.org/x/sys/unix"

func open(path string) (int, error) {
	return unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
}

// local knows the network and user-space filesystems by their type, since Linux has no flag that
// tells them from the others.
func local(_ *unix.Stat_t, fs *unix.Statfs_t) bool {
	switch fs.Type {
	case unix.NFS_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC, unix.SMB_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC,
		unix.CEPH_SUPER_MAGIC, unix.AFS_SUPER_MAGIC, unix.AFS_FS_MAGIC, unix.CODA_SUPER_MAGIC,
		unix.V9FS_MAGIC, unix.FUSE_SUPER_MAGIC, unix.AUTOFS_SUPER_MAGIC:
		return false
	}
	return true
}

// Quarantined is always false: Linux has no quarantine flag.
func (f *File) Quarantined() bool {
	return false
}
