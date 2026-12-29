package filehash

import (
	"path/filepath"

	"golang.org/x/sys/unix"
)

func (s *FilehashSuite) TestAQuarantinedFileIsHashedAndFlagged() {
	path := filepath.Join(s.tempDir(), "main.go")
	want := s.written(path)
	s.Require().NoError(unix.Setxattr(path, "com.apple.quarantine", []byte("0081;675a1b2c;Safari;"), 0))

	got := Hash(s.T().Context(), Job{Path: path, Want: want}, MaxSize, nil)

	s.True(got.Quarantined)
	s.NotEmpty(got.SHA256)
}
