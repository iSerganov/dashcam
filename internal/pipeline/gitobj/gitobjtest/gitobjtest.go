// Package gitobjtest builds git repositories for tests, with the git command and no user or
// system config. dashcamd never runs git; only tests do, to make the repositories it reads.
package gitobjtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TempDir returns a new temp folder by its real path, as eslogger reports paths, or skips t when
// git is not installed.
func TempDir(tb testing.TB) string {
	tb.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		tb.Skip("git is not installed")
	}
	dir, err := filepath.EvalSymlinks(tb.TempDir())
	require.NoError(tb, err)
	return dir
}

// Commit writes content to name in the repository at dir, which it makes when missing, and
// commits it on branch main.
func Commit(tb testing.TB, dir, name, content string) {
	tb.Helper()
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		Git(tb, dir, "init", "-q", "-b", "main")
	}
	path := filepath.Join(dir, name)
	require.NoError(tb, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(tb, os.WriteFile(path, []byte(content), 0o600))
	Git(tb, dir, "add", name)
	Git(tb, dir, "commit", "-q", "-m", "change "+name)
}

// Git runs git in dir as a fixed author, with HOME at dir and no system or global config.
func Git(tb testing.TB, dir string, args ...string) {
	tb.Helper()
	cmd := exec.CommandContext(tb.Context(), "git", args...) //nolint:gosec // tests pass the git arguments
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "PATH=" + os.Getenv("PATH"),
		"GIT_AUTHOR_NAME=dev", "GIT_AUTHOR_EMAIL=dev@example.com",
		"GIT_COMMITTER_NAME=dev", "GIT_COMMITTER_EMAIL=dev@example.com",
	}
	out, err := cmd.CombinedOutput()
	require.NoError(tb, err, string(out))
}
