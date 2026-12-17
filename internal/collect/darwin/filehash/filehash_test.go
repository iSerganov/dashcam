//go:build darwin

package filehash

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"golang.org/x/sys/unix"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
)

type FilehashSuite struct {
	suite.Suite
}

func TestFilehashSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(FilehashSuite))
}

var content = []byte("package main\n\nfunc main() {}\n")

func (s *FilehashSuite) TestHashHashesOnlyARegularFileThatIsStillTheVersionItsCloseReported() {
	digest := sha256.Sum256(content)
	sum := hex.EncodeToString(digest[:])
	in := s.mainGo
	cases := []struct {
		name            string
		prepare         func(dir string) (string, eslogger.FileVersion)
		maxSize         int64
		wantSHA256      string
		wantSkipped     event.HashSkip
		wantQuarantined bool
	}{
		{"a regular file is hashed", in(func(string, *eslogger.FileVersion) {}), MaxSize, sum, "", false},
		{"a quarantined file is hashed and flagged", in(func(path string, _ *eslogger.FileVersion) {
			s.Require().NoError(unix.Setxattr(path, quarantineAttr, []byte("0081;675a1b2c;Safari;"), 0))
		}), MaxSize, sum, "", true},
		{"a file over the cap is not hashed", in(func(string, *eslogger.FileVersion) {}), 4, "", event.HashTooLarge, false},
		{"a file whose size changed after its close is not hashed", in(func(_ string, want *eslogger.FileVersion) {
			want.Size--
		}), MaxSize, "", event.HashChanged, false},
		{"a file whose mtime changed after its close is not hashed", in(func(_ string, want *eslogger.FileVersion) {
			want.Mtime = want.Mtime.Add(-time.Second)
		}), MaxSize, "", event.HashChanged, false},
		{"another file put at the path after the close is not hashed", in(func(_ string, want *eslogger.FileVersion) {
			want.Ino++
		}), MaxSize, "", event.HashChanged, false},
		{"a file removed after its close is not hashed", in(func(path string, _ *eslogger.FileVersion) {
			s.Require().NoError(os.Remove(path))
		}), MaxSize, "", event.HashChanged, false},
		{"a file that cannot be opened is unreadable", in(func(path string, _ *eslogger.FileVersion) {
			s.Require().NoError(os.Chmod(path, 0))
		}), MaxSize, "", event.HashUnreadable, false},
		{"a symlink is not followed", in(func(path string, _ *eslogger.FileVersion) {
			s.Require().NoError(os.Rename(path, path+".target"))
			s.Require().NoError(os.Symlink(path+".target", path))
		}), MaxSize, "", event.HashNotRegular, false},
		{"a symlinked folder in the path is not followed", func(dir string) (string, eslogger.FileVersion) {
			s.Require().NoError(os.Mkdir(filepath.Join(dir, "real"), 0o700))
			want := s.written(filepath.Join(dir, "real", "main.go"))
			s.Require().NoError(os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")))
			return filepath.Join(dir, "link", "main.go"), want
		}, MaxSize, "", event.HashNotRegular, false},
		{"a FIFO is not read", func(dir string) (string, eslogger.FileVersion) {
			path := filepath.Join(dir, "main.go")
			s.Require().NoError(unix.Mkfifo(path, 0o600))
			return path, eslogger.FileVersion{}
		}, MaxSize, "", event.HashNotRegular, false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			path, want := c.prepare(s.tempDir())

			got := Hash(Job{Key: 7, Path: path, Want: want}, c.maxSize)

			s.Equal(Result{Key: 7, SHA256: c.wantSHA256, Skipped: c.wantSkipped, Quarantined: c.wantQuarantined}, got)
		})
	}
}

func (s *FilehashSuite) TestAJobPastItsDeadlineIsBusyAndItsFileIsNotOpened() {
	missing := filepath.Join(s.tempDir(), "gone.go")

	got := Hash(Job{Key: 3, Path: missing, Deadline: time.Now().Add(-time.Second)}, MaxSize)

	s.Equal(Result{Key: 3, Skipped: event.HashBusy}, got, "an open of the missing file would say changed")
}

func (s *FilehashSuite) TestSubmitRefusesAJobWhenTheQueueIsFull() {
	p := New(1, 1, MaxSize)

	s.True(p.Submit(Job{Key: 1}))
	s.False(p.Submit(Job{Key: 2}))
}

func (s *FilehashSuite) TestRunDeliversAResultPerJobAndStopsWithItsContext() {
	path := filepath.Join(s.tempDir(), "main.go")
	want := s.written(path)
	p := New(2, 4, MaxSize)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		p.Run(ctx)
		close(stopped)
	}()

	s.Require().True(p.Submit(Job{Key: 9, Path: path, Want: want}))
	var got Result
	select {
	case got = <-p.Results():
	case <-time.After(5 * time.Second):
		s.FailNow("no result")
	}
	cancel()

	s.Equal(uint64(9), got.Key)
	s.NotEmpty(got.SHA256)
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		s.Fail("Run did not stop with its context")
	}
}

// mainGo returns a prepare func that writes main.go in a folder, applies change to it and to
// the version its close reported, and returns its path.
func (s *FilehashSuite) mainGo(
	change func(path string, want *eslogger.FileVersion),
) func(dir string) (string, eslogger.FileVersion) {
	return func(dir string) (string, eslogger.FileVersion) {
		path := filepath.Join(dir, "main.go")
		want := s.written(path)
		change(path, &want)
		return path, want
	}
}

// tempDir is a temp folder by its real path, as eslogger reports it: the default one is under
// /var, a symlink to /private/var, which Hash refuses to follow.
func (s *FilehashSuite) tempDir() string {
	dir, err := filepath.EvalSymlinks(s.T().TempDir())
	s.Require().NoError(err)
	return dir
}

// written writes content to path and returns the version a close of it would report.
func (s *FilehashSuite) written(path string) eslogger.FileVersion {
	s.Require().NoError(os.WriteFile(path, content, 0o600))
	var st unix.Stat_t
	s.Require().NoError(unix.Stat(path, &st))
	return eslogger.FileVersion{
		Size: st.Size, Dev: int64(st.Dev), Ino: st.Ino, Mtime: time.Unix(st.Mtim.Sec, st.Mtim.Nsec),
	}
}
