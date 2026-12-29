package localfile

import "golang.org/x/sys/unix"

const quarantineAttr = "com.apple.quarantine"

func open(path string) (int, error) {
	return unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW_ANY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
}

func local(st *unix.Stat_t, fs *unix.Statfs_t) bool {
	return fs.Flags&unix.MNT_LOCAL != 0 && st.Flags&unix.SF_DATALESS == 0
}

// Quarantined reports whether f carries macOS's quarantine flag, which marks a download.
func (f *File) Quarantined() bool {
	_, err := unix.Fgetxattr(f.fd, quarantineAttr, nil)
	return err == nil
}
