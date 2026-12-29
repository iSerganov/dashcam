package localfile

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
	"golang.org/x/sys/unix"
)

type LocalFileSuite struct {
	suite.Suite
}

func TestLocalFileSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(LocalFileSuite))
}

func (s *LocalFileSuite) TestOpenFollowsNoSymlinkAndDoesNotWait() {
	cases := []struct {
		name        string
		prepare     func(dir string) string
		wantErr     error
		wantRegular bool
	}{
		{"a file opens", func(dir string) string { return s.write(dir) }, nil, true},
		{"a folder is not regular", func(dir string) string { return dir }, nil, false},
		{"a FIFO opens at once and is not regular", func(dir string) string {
			path := filepath.Join(dir, "fifo")
			s.Require().NoError(unix.Mkfifo(path, 0o600))
			return path
		}, nil, false},
		{"a symlink is refused", func(dir string) string { return s.link(dir, s.write(dir)) }, unix.ELOOP, false},
		{"a symlinked folder in the path is refused", func(dir string) string {
			target := filepath.Join(dir, "target")
			s.Require().NoError(os.Mkdir(target, 0o700))
			s.write(target)
			return filepath.Join(s.link(dir, target), "a.txt")
		}, unix.ELOOP, false},
		{"a missing file is reported as such", func(dir string) string { return filepath.Join(dir, "gone") }, unix.ENOENT, false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			f, err := Open(c.prepare(s.tempDir()))
			s.Require().ErrorIs(err, c.wantErr)
			if err != nil {
				return
			}
			defer func() { s.Require().NoError(f.Close()) }()

			info, err := f.Info()
			s.Require().NoError(err)
			s.Equal(c.wantRegular, info.Regular)
			s.True(info.Local)
		})
	}
}

func (s *LocalFileSuite) TestInfoDescribesTheOpenFile() {
	path := s.write(s.tempDir())
	want, err := os.Stat(path)
	s.Require().NoError(err)
	f, err := Open(path)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(f.Close()) }()

	info, err := f.Info()
	s.Require().NoError(err)
	content, err := io.ReadAll(f)
	s.Require().NoError(err)

	s.Equal("content", string(content))
	s.Equal(want.Size(), info.Size)
	s.True(want.ModTime().Equal(info.Mtime))
	s.Equal(os.Getuid(), info.UID)
	s.NotZero(info.Ino)
	s.False(f.Quarantined())
}

func (s *LocalFileSuite) write(dir string) string {
	path := filepath.Join(dir, "a.txt")
	s.Require().NoError(os.WriteFile(path, []byte("content"), 0o600))
	return path
}

func (s *LocalFileSuite) link(dir, target string) string {
	path := filepath.Join(dir, "link")
	s.Require().NoError(os.Symlink(target, path))
	return path
}

// tempDir is a temp folder by its real path: on macOS the default one is under /var, a symlink
// that Open refuses to follow.
func (s *LocalFileSuite) tempDir() string {
	dir, err := filepath.EvalSymlinks(s.T().TempDir())
	s.Require().NoError(err)
	return dir
}
