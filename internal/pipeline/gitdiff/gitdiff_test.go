package gitdiff

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/gitobj/gitobjtest"
)

const (
	abc    = "a\nb\nc\n"
	goFile = "a.go"
)

type GitdiffSuite struct {
	suite.Suite
}

func TestGitdiffSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(GitdiffSuite))
}

func (s *GitdiffSuite) TestLinesCountsTheFewestLinesAddedAndRemoved() {
	cases := []struct {
		name           string
		before, after  string
		added, removed int
	}{
		{"no change", "a\nb\n", "a\nb\n", 0, 0},
		{"a changed line is one removed and one added", abc, "a\nB\nc\n", 1, 1},
		{"an appended block", "a\n", "a\nb\nc\nd\n", 3, 0},
		{"a removed block", abc, "c\n", 0, 2},
		{"a line moved up is one removed and one added", abc, "c\na\nb\n", 1, 1},
		{"a last line with no newline is a line", "a", "a\nb", 2, 1},
		{"an empty file becoming one line", "", "a\n", 1, 0},
		{"interleaved changes", "a\nb\nc\nd\ne\n", "a\nx\nc\ny\ne\nz\n", 3, 2},
		{"empty lines shifted by one changed line", "\n\n\n\n", "z\n\n\n", 1, 2},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			added, removed, exact := Lines([]byte(c.before), []byte(c.after))

			s.Equal(c.added, added, "added")
			s.Equal(c.removed, removed, "removed")
			s.True(exact)
		})
	}
}

func (s *GitdiffSuite) TestPastTheEditBoundLinesCountsTheCopiesEachVersionHasMoreOf() {
	const pastBound = maxEdits/2 + 1
	cases := []struct {
		name           string
		before, after  string
		added, removed int
	}{
		{
			name:   "every line rewritten counts each line once",
			before: numbered("o", pastBound), after: numbered("n", pastBound),
			added: pastBound, removed: pastBound,
		},
		{
			name:   "scattered edits in repeated lines count the edits, not the lines between them",
			before: scattered("o", pastBound), after: scattered("n", pastBound),
			added: pastBound, removed: pastBound,
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			added, removed, exact := Lines([]byte(c.before), []byte(c.after))

			s.False(exact)
			s.Equal(c.added, added, "added")
			s.Equal(c.removed, removed, "removed")
		})
	}
}

func (s *GitdiffSuite) TestCountComparesTheFileWithHead() {
	cases := []struct {
		name     string
		content  string
		path     string
		wantDiff event.Diff
		wantSkip string
	}{
		{"a tracked file with a changed line", "package a\n\nfunc B() {}\n", goFile, event.Diff{Added: 1, Removed: 1, Base: event.DiffHead}, ""},
		{"an untracked file has every line added", "x\ny", "new.go", event.Diff{Added: 2, Base: event.DiffUntracked}, ""},
		{"a binary file is not counted", "a\x00b", goFile, event.Diff{}, SkipBinary},
		{"a file over the size bound is not counted", strings.Repeat("a\n", MaxSize), goFile, event.Diff{}, SkipTooLarge},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			dir := gitobjtest.TempDir(s.T())
			gitobjtest.Commit(s.T(), dir, goFile, "package a\n\nfunc A() {}\n")

			got, skip := Count(s.T().Context(), filepath.Join(dir, c.path), []byte(c.content))

			s.Equal(c.wantSkip, skip)
			s.Equal(c.wantDiff, got)
		})
	}
}

func (s *GitdiffSuite) TestCountSaysWhyItCountedNothing() {
	cases := []struct {
		name     string
		cancel   bool
		repo     bool
		wantSkip string
	}{
		{name: "a file in no repository", wantSkip: SkipNoRepo},
		{name: "a context that is done", cancel: true, repo: true, wantSkip: SkipTimeout},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			dir := gitobjtest.TempDir(s.T())
			if c.repo {
				gitobjtest.Commit(s.T(), dir, goFile, "a\n")
			}

			ctx, cancel := context.WithCancel(s.T().Context())
			defer cancel()
			if c.cancel {
				cancel()
			}

			_, skip := Count(ctx, filepath.Join(dir, goFile), []byte("b\n"))

			s.Equal(c.wantSkip, skip)
		})
	}
}

// numbered is n lines, each with its number after tag, so no two are alike.
func numbered(tag string, n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(tag + strconv.Itoa(i) + "\n")
	}
	return b.String()
}

// scattered is n lines, each with its number after tag, every one after 50 identical lines.
func scattered(tag string, n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(strings.Repeat("x\n", 50) + tag + strconv.Itoa(i) + "\n")
	}
	return b.String()
}
