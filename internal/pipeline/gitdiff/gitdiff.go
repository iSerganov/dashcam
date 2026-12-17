// Package gitdiff counts the lines a file's new content adds and removes against the file in its
// git repository's HEAD commit. It reads the repository with package gitobj and never runs git.
// It keeps counts only, never the lines.
package gitdiff

import (
	"bytes"
	"context"
	"errors"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/gitobj"
)

const (
	// MaxSize is the largest file, old or new, whose lines are counted.
	MaxSize = 1 << 20
	// binaryProbe is how much of a file is searched for a NUL byte, which makes it binary.
	binaryProbe = 8 << 10
	// maxEdits bounds the search for the fewest changed lines; past it, Lines counts the lines
	// each version has more of than the other, which is a lower bound.
	maxEdits = 4000
)

// Reasons Count gives for a file whose lines it did not count.
const (
	SkipBinary     = "binary"
	SkipTooLarge   = "too_large"
	SkipNoRepo     = "no_repo"
	SkipNotOwned   = "not_owned"
	SkipNotLocal   = "not_local"
	SkipUnreadable = "unreadable"
	SkipTimeout    = "timeout"
)

// Count returns the lines content, the new content of the file at path, adds and removes
// against HEAD, or why it did not count them, such as SkipNoRepo. A file HEAD does not hold has
// every line added, with base untracked. It stops with SkipTimeout once ctx is done.
func Count(ctx context.Context, path string, content []byte) (event.Diff, string) {
	switch {
	case len(content) > MaxSize:
		return event.Diff{}, SkipTooLarge
	case isBinary(content):
		return event.Diff{}, SkipBinary
	}
	repo, rel, err := gitobj.Find(path)
	if err != nil {
		return event.Diff{}, skipOf(err)
	}
	defer func() { _ = repo.Close() }()
	old, err := repo.Blob(ctx, rel, MaxSize)
	switch {
	case errors.Is(err, gitobj.ErrNotInHead):
		return event.Diff{Added: lineCount(content), Base: event.DiffUntracked}, ""
	case err != nil:
		return event.Diff{}, skipOf(err)
	case isBinary(old):
		return event.Diff{}, SkipBinary
	}
	added, removed, exact := Lines(old, content)
	return event.Diff{Added: added, Removed: removed, Base: event.DiffHead, Approx: !exact}, ""
}

func skipOf(err error) string {
	switch {
	case errors.Is(err, gitobj.ErrNoRepo):
		return SkipNoRepo
	case errors.Is(err, gitobj.ErrTooLarge):
		return SkipTooLarge
	case errors.Is(err, gitobj.ErrNotOwned):
		return SkipNotOwned
	case errors.Is(err, gitobj.ErrNotLocal):
		return SkipNotLocal
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return SkipTimeout
	}
	return SkipUnreadable
}

// Lines counts the lines after adds and removes against before, as the fewest such changes, the
// way a line diff counts them: a change of one line is one removed and one added. When more than
// maxEdits lines change, it counts instead the lines each version has more copies of than the
// other, and exact is false; that is a lower bound, exact unless lines moved.
func Lines(before, after []byte) (added, removed int, exact bool) {
	a, b, distinct := ids(before, after)
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	edits, found := editDistance(a, b)
	if !found {
		added, removed = excess(a, b, distinct)
		return added, removed, false
	}
	common := (len(a) + len(b) - edits) / 2
	return len(b) - common, len(a) - common, true
}

// excess counts, over the distinct lines, the copies b has more of than a, and a more of than b.
func excess(a, b []int32, distinct int) (added, removed int) {
	more := make([]int, distinct)
	for _, id := range b {
		more[id]++
	}
	for _, id := range a {
		more[id]--
	}
	for _, n := range more {
		if n > 0 {
			added += n
		} else {
			removed -= n
		}
	}
	return added, removed
}

// editDistance returns the fewest lines to remove from a and add to make b, by Myers' greedy
// search, if it is at most maxEdits.
func editDistance(a, b []int32) (int, bool) {
	n, m := len(a), len(b)
	limit := min(n+m, maxEdits)
	// furthest[k+limit] is the furthest x reached on diagonal k = x - y.
	furthest := make([]int, 2*limit+2)
	for d := 0; d <= limit; d++ {
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && furthest[k-1+limit] < furthest[k+1+limit]) {
				x = furthest[k+1+limit]
			} else {
				x = furthest[k-1+limit] + 1
			}
			for y := x - k; x < n && y < m && a[x] == b[y]; y++ {
				x++
			}
			furthest[k+limit] = x
			if x >= n && x-k >= m {
				return d, true
			}
		}
	}
	return 0, false
}

// ids numbers the distinct lines of before and after, so lines compare as numbers, and returns
// how many distinct lines there are. It numbers each line as it finds it, without a slice of the
// lines, and looks a line up without copying it.
func ids(before, after []byte) (a, b []int32, distinct int) {
	seen := map[string]int32{}
	// next is the number of the next new line. MaxSize bounds the lines far below int32's range.
	var next int32
	number := func(data []byte) []int32 {
		out := make([]int32, 0, lineCount(data))
		for len(data) > 0 {
			end := bytes.IndexByte(data, '\n') + 1
			if end == 0 {
				end = len(data)
			}
			line := data[:end]
			id, known := seen[string(line)]
			if !known {
				id, next = next, next+1
				seen[string(line)] = id
			}
			out = append(out, id)
			data = data[end:]
		}
		return out
	}
	a, b = number(before), number(after)
	return a, b, len(seen)
}

// lineCount counts the lines of data; a last line with no newline is a line.
func lineCount(data []byte) int {
	n := bytes.Count(data, []byte("\n"))
	if len(data) > 0 && data[len(data)-1] != '\n' {
		n++
	}
	return n
}

func isBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), binaryProbe)], 0) >= 0
}
