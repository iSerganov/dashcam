package localfile

import "golang.org/x/sys/unix"

func (s *LocalFileSuite) TestLocalLeavesOutNetworkAndUserSpaceFilesystems() {
	cases := []struct {
		name   string
		fsType int64
		want   bool
	}{
		{"ext4 is local", unix.EXT4_SUPER_MAGIC, true},
		{"btrfs is local", unix.BTRFS_SUPER_MAGIC, true},
		{"a container's overlay is local", unix.OVERLAYFS_SUPER_MAGIC, true},
		{"tmpfs is local", unix.TMPFS_MAGIC, true},
		{"NFS is not", unix.NFS_SUPER_MAGIC, false},
		{"an SMB share is not", unix.SMB2_SUPER_MAGIC, false},
		{"FUSE is not", unix.FUSE_SUPER_MAGIC, false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, local(nil, &unix.Statfs_t{Type: c.fsType}))
		})
	}
}
