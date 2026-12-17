package gitobj

import (
	"bytes"
	"compress/zlib"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/pipeline/gitobj/gitobjtest"
)

type GitobjSuite struct {
	suite.Suite
}

func TestGitobjSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(GitobjSuite))
}

// lines is n numbered lines, so that versions of a file differ in a few lines and git stores
// them as deltas of each other.
func lines(n int, tag string) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(tag + " line " + strings.Repeat("x", i%40) + "\n")
	}
	return b.String()
}

func (s *GitobjSuite) TestBlobReadsTheContentAPathHasInHead() {
	for _, c := range s.blobCases() {
		s.Run(c.name, func() {
			path := c.setup(s.tempDir())

			got, err := s.blob(path, c.maxSize)

			s.Require().ErrorIs(err, c.wantErr)
			s.Equal(c.want, string(got))
		})
	}
}

func (s *GitobjSuite) TestCorruptDataIsAnErrorAndNeverAPanic() {
	deflated := func(data string) []byte {
		var b bytes.Buffer
		z := zlib.NewWriter(&b)
		_, _ = z.Write([]byte(data))
		_ = z.Close()
		return b.Bytes()
	}
	cases := []struct {
		name string
		run  func() error
	}{
		{"a loose object that is not zlib", func() error { _, _, err := readLoose(strings.NewReader("plain"), 100); return err }},
		{"a loose object with no header end", func() error { _, _, err := readLoose(bytes.NewReader(deflated("blob 3")), 100); return err }},
		{"a loose object of an unknown type", func() error { _, _, err := readLoose(bytes.NewReader(deflated("thing 1\x00a")), 100); return err }},
		{"a loose object shorter than its size", func() error { _, _, err := readLoose(bytes.NewReader(deflated("blob 9\x00ab")), 100); return err }},
		{"a delta whose base size is wrong", func() error { _, err := applyDelta([]byte("abc"), []byte{5, 3, 0x91, 0, 3}, 100); return err }},
		{"a delta that copies past its base", func() error { _, err := applyDelta([]byte("abc"), []byte{3, 9, 0x91, 2, 9}, 100); return err }},
		{"a delta that inserts past its own end", func() error { _, err := applyDelta([]byte("abc"), []byte{3, 4, 9, 'x'}, 100); return err }},
		{"a delta whose result is the wrong size", func() error { _, err := applyDelta([]byte("abc"), []byte{3, 7, 0x91, 0, 3}, 100); return err }},
		{"a packed object header cut short", func() error { _, _, err := objectHeader(bytes.NewReader([]byte{0x9f})); return err }},
		{"an ofs-delta offset cut short", func() error { _, err := ofsDeltaOffset(bytes.NewReader([]byte{0x80})); return err }},
		{"a tree entry cut short", func() error { _, _, _, err := lookup([]byte("100644 a.go\x00abc"), "a.go"); return err }},
		{"a commit with no tree", func() error { _, err := treeOf(kindCommit, []byte("author x\n")); return err }},
		{"an object name of the wrong length", func() error { _, err := parseHash("abc"); return err }},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Require().NotPanics(func() { s.Error(c.run()) })
		})
	}
}

func (s *GitobjSuite) TestADeltaCopiesAndInsertsToBuildTheObject() {
	base := []byte("hello, world")
	// sizes 12 and 11, copy 5 bytes from 0, insert " go", copy 3 bytes from 9.
	delta := []byte{12, 11, 0x91, 0, 5, 3, ' ', 'g', 'o', 0x91, 9, 3}

	got, err := applyDelta(base, delta, 100)

	s.Require().NoError(err)
	s.Equal("hello gorld", string(got))
}

func (s *GitobjSuite) TestACorruptLooseObjectInARepositoryIsAnError() {
	dir := s.tempDir()
	s.commit(dir, "a.go", "a\n")
	loose, err := filepath.Glob(filepath.Join(dir, ".git", "objects", "??", "*"))
	s.Require().NoError(err)
	s.Require().NotEmpty(loose)
	for _, path := range loose {
		s.Require().NoError(os.Chmod(path, 0o600))
		s.Require().NoError(os.WriteFile(path, []byte("garbage"), 0o600))
	}

	_, err = s.blob(filepath.Join(dir, "a.go"), 1<<20)

	s.ErrorIs(err, ErrCorrupt)
}

func (s *GitobjSuite) TestARepositoryThatCouldBlockOrIsAnotherUsersIsRefused() {
	cases := []struct {
		name       string
		setup      func(dir string)
		cancel     bool
		darwinOnly bool
		wantErr    error
	}{
		{name: "a HEAD that is a FIFO", setup: func(dir string) {
			s.commit(dir, "a.go", "a\n")
			s.fifo(filepath.Join(dir, ".git", "HEAD"))
		}, wantErr: ErrCorrupt},
		{name: "loose objects that are FIFOs", setup: func(dir string) {
			s.commit(dir, "a.go", "a\n")
			loose, err := filepath.Glob(filepath.Join(dir, ".git", "objects", "??", "*"))
			s.Require().NoError(err)
			for _, path := range loose {
				s.fifo(path)
			}
		}, wantErr: ErrCorrupt},
		{name: "a .git file that names a folder another user owns", setup: func(dir string) {
			s.Require().NoError(os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /usr/share\n"), 0o600))
		}, darwinOnly: true, wantErr: ErrNotOwned},
		{name: "a context that is done", setup: func(dir string) { s.commit(dir, "a.go", "a\n") }, cancel: true, wantErr: context.Canceled},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			if c.darwinOnly && runtime.GOOS != "darwin" {
				s.T().Skip("only macOS compares owners")
			}
			dir := s.tempDir()
			c.setup(dir)
			ctx, cancel := context.WithCancel(s.T().Context())
			if c.cancel {
				cancel()
			}
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.blobErr(ctx, filepath.Join(dir, "a.go")) }()

			select {
			case err := <-done:
				s.Require().ErrorIs(err, c.wantErr)
			case <-time.After(5 * time.Second):
				s.Fail("the read blocked")
			}
		})
	}
}

// blobErr returns the error of reading path at HEAD with ctx.
func (s *GitobjSuite) blobErr(ctx context.Context, path string) error {
	repo, rel, err := Find(path)
	if err != nil {
		return err
	}
	defer func() { _ = repo.Close() }()
	_, err = repo.Blob(ctx, rel, 1<<20)
	return err
}

// fifo puts a FIFO at path, in place of the file there.
func (s *GitobjSuite) fifo(path string) {
	s.Require().NoError(os.Remove(path))
	s.Require().NoError(syscall.Mkfifo(path, 0o600))
}

func (s *GitobjSuite) blob(path string, maxSize int64) ([]byte, error) {
	repo, rel, err := Find(path)
	if err != nil {
		return nil, err
	}
	defer func() { s.NoError(repo.Close()) }()
	return repo.Blob(s.T().Context(), rel, maxSize)
}

func (s *GitobjSuite) commit(dir, name, content string) { gitobjtest.Commit(s.T(), dir, name, content) }

func (s *GitobjSuite) git(dir string, args ...string) { gitobjtest.Git(s.T(), dir, args...) }

func (s *GitobjSuite) tempDir() string { return gitobjtest.TempDir(s.T()) }

// blobCase is a repository that setup makes in dir, and what Blob reads at the path it returns.
type blobCase struct {
	name    string
	setup   func(dir string) string
	maxSize int64
	want    string
	wantErr error
}

func (s *GitobjSuite) blobCases() []blobCase {
	big := lines(400, "v1")
	return []blobCase{
		{"a loose blob", func(dir string) string {
			s.commit(dir, "a.go", "package a\n")
			return filepath.Join(dir, "a.go")
		}, 1 << 20, "package a\n", nil},
		{"a blob in a folder", func(dir string) string {
			s.commit(dir, "pkg/b/b.go", "package b\n")
			return filepath.Join(dir, "pkg/b/b.go")
		}, 1 << 20, "package b\n", nil},
		{"a packed blob stored as a delta of an older version", func(dir string) string {
			s.commit(dir, "big.txt", big)
			s.commit(dir, "big.txt", big[:len(big)/2])
			s.git(dir, "repack", "-a", "-d", "-f", "--depth=10", "--window=10")
			s.git(dir, "prune-packed")
			return filepath.Join(dir, "big.txt")
		}, 1 << 20, big[:len(big)/2], nil},
		{"a branch only in packed-refs", func(dir string) string {
			s.commit(dir, "a.go", "packed\n")
			s.git(dir, "pack-refs", "--all")
			return filepath.Join(dir, "a.go")
		}, 1 << 20, "packed\n", nil},
		{"a detached HEAD", func(dir string) string {
			s.commit(dir, "a.go", "first\n")
			s.git(dir, "checkout", "-q", "--detach")
			s.commit(dir, "a.go", "detached\n")
			return filepath.Join(dir, "a.go")
		}, 1 << 20, "detached\n", nil},
		{"a linked work tree, whose .git is a file", func(dir string) string {
			s.commit(dir, "a.go", "main\n")
			s.git(dir, "worktree", "add", "-q", "-b", "side", filepath.Join(dir, "wt"))
			s.commit(filepath.Join(dir, "wt"), "a.go", "side\n")
			return filepath.Join(dir, "wt", "a.go")
		}, 1 << 20, "side\n", nil},
		{"an untracked file", func(dir string) string {
			s.commit(dir, "a.go", "a\n")
			return filepath.Join(dir, "new.go")
		}, 1 << 20, "", ErrNotInHead},
		{"a folder", func(dir string) string {
			s.commit(dir, "pkg/a.go", "a\n")
			return filepath.Join(dir, "pkg")
		}, 1 << 20, "", ErrNotInHead},
		{"a repository with no commit", func(dir string) string {
			s.git(dir, "init", "-q")
			return filepath.Join(dir, "a.go")
		}, 1 << 20, "", ErrNotInHead},
		{"a blob over the size bound", func(dir string) string {
			s.commit(dir, "a.go", "0123456789\n")
			return filepath.Join(dir, "a.go")
		}, 4, "", ErrTooLarge},
		{"a path in no repository", func(dir string) string { return filepath.Join(dir, "a.go") }, 1 << 20, "", ErrNoRepo},
	}
}
