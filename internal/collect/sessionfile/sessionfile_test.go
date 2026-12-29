package sessionfile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"golang.org/x/sys/unix"

	"github.com/iSerganov/dashcam/internal/pipeline/modelid"
)

type SessionFileSuite struct {
	suite.Suite
}

func TestSessionFileSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(SessionFileSuite))
}

const (
	session = "s-1"
	opus    = "claude-opus-5-5"
	sonnet  = "claude-sonnet-5-5"
	gpt     = "gpt-5.2"
	user    = `{"type":"user","message":{"role":"user","content":"which model are you?"}}` + "\n"
)

func assistant(model string) string {
	return `{"type":"assistant","message":{"model":"` + model + `","content":[]}}` + "\n"
}

func (s *SessionFileSuite) TestReadReportsTheModelsTheNewLinesName() {
	cases := []struct {
		name     string
		kind     modelid.Kind
		lines    string
		want     []string
		subagent bool
	}{
		{"one model repeated is reported once", modelid.KindClaude, assistant(opus) + user + assistant(opus), []string{opus}, false},
		{"a switch reports both models in order", modelid.KindClaude, assistant(opus) + assistant(sonnet), []string{opus, sonnet}, false},
		{"a user line that mentions a model is not read", modelid.KindClaude, user + `{"type":"user","model":"x"}` + "\n", nil, false},
		{"the synthetic placeholder is not a model", modelid.KindClaude, assistant("<synthetic>"), nil, false},
		{"a line that is not json is ignored", modelid.KindClaude, `{"model": ` + "\n" + assistant(opus), []string{opus}, false},
		{"a subagent file is marked", modelid.KindClaudeSubagent, assistant(sonnet), []string{sonnet}, true},
		{"codex names the model at the top of a turn context", modelid.KindCodex,
			`{"type":"turn_context","model":"` + gpt + `"}` + "\n", []string{gpt}, false},
		{"codex names the model in a turn context's payload", modelid.KindCodex,
			`{"type":"turn_context","payload":{"model":"` + gpt + `"}}` + "\n", []string{gpt}, false},
		{"a claude line in a codex file is not read", modelid.KindCodex, assistant(opus), nil, false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			path := s.write(s.tempDir(), c.lines)
			res, found := New(1).read(s.T().Context(), s.job(path, c.kind))

			s.Equal(c.want != nil, found)
			s.Equal(c.want, res.Models)
			s.Equal(c.subagent, res.Subagent)
			s.Empty(res.Skipped)
		})
	}
}

func (s *SessionFileSuite) TestReadTakesOnlyCompleteLinesAddedSinceTheLastRead() {
	half := assistant(sonnet)[:20]
	tail := strings.Repeat(user, Tail/len(user)+1)
	long := `{"type":"user","message":{"content":"` + strings.Repeat("a", maxLine) + `"}}` + "\n"
	cases := []struct {
		name     string
		first    string
		change   func(path string)
		wantLong int
		want     []string
	}{
		{"a line split across two writes is read once it ends", assistant(opus) + half,
			func(path string) { s.appendTo(path, assistant(sonnet)[20:]) }, 0, []string{sonnet}},
		{"a read with no new lines reports nothing", assistant(opus), func(string) {}, 0, nil},
		{"the same model in new lines reports nothing", assistant(opus),
			func(path string) { s.appendTo(path, assistant(opus)) }, 0, nil},
		{"a file put in place of the last one is read from its start", assistant(opus), func(path string) {
			// Linux gives a new file the inode of one just deleted, so the new file is written first.
			next := s.write(s.tempDir(), assistant(opus))
			s.Require().NoError(os.Rename(next, path))
		}, 0, []string{opus}},
		{"a file cut short is read again from its start", assistant(opus) + assistant(sonnet), func(path string) {
			s.Require().NoError(os.WriteFile(path, []byte(assistant(opus)), 0o600))
		}, 0, []string{opus}},
		{"a line over the limit is skipped and the next is read", assistant(opus),
			func(path string) { s.appendTo(path, long+assistant(sonnet)) }, 1, []string{sonnet}},
		{"a file seen first is read from its tail", "", func(path string) {
			s.Require().NoError(os.WriteFile(path, []byte(assistant(opus)+tail+assistant(sonnet)), 0o600))
		}, 0, []string{sonnet}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			r := New(1)
			path := s.write(s.tempDir(), c.first)
			if c.first != "" {
				r.read(s.T().Context(), s.job(path, modelid.KindClaude))
			}
			c.change(path)
			res, _ := r.read(s.T().Context(), s.job(path, modelid.KindClaude))

			s.Equal(c.want, res.Models)
			s.Equal(c.wantLong, res.LongLines)
		})
	}
}

func (s *SessionFileSuite) TestReadSkipsAFileItMustNotRead() {
	cases := []struct {
		name    string
		prepare func(dir string) string
		uid     int
		want    string
	}{
		{"a file another user owns is not read", func(dir string) string { return s.write(dir, assistant(opus)) },
			os.Getuid() + 1, SkipNotOwned},
		{"a symlink is not followed", func(dir string) string {
			target := s.write(dir, assistant(opus))
			s.Require().NoError(os.Symlink(target, filepath.Join(dir, "link.jsonl")))
			return filepath.Join(dir, "link.jsonl")
		}, os.Getuid(), SkipNotRegular},
		{"a symlinked folder in the path is not followed", func(dir string) string {
			s.Require().NoError(os.Mkdir(filepath.Join(dir, "real"), 0o700))
			s.write(filepath.Join(dir, "real"), assistant(opus))
			s.Require().NoError(os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")))
			return filepath.Join(dir, "link", "s.jsonl")
		}, os.Getuid(), SkipNotRegular},
		{"a FIFO is not read", func(dir string) string {
			path := filepath.Join(dir, "s.jsonl")
			s.Require().NoError(unix.Mkfifo(path, 0o600))
			return path
		}, os.Getuid(), SkipNotRegular},
		{"a file that cannot be opened is unreadable", func(dir string) string {
			path := s.write(dir, assistant(opus))
			s.Require().NoError(os.Chmod(path, 0))
			return path
		}, os.Getuid(), SkipUnreadable},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			j := s.job(c.prepare(s.tempDir()), modelid.KindClaude)
			j.UID = c.uid
			res, found := New(1).read(s.T().Context(), j)

			s.True(found)
			s.Equal(c.want, res.Skipped)
			s.Empty(res.Models)
		})
	}
}

func (s *SessionFileSuite) TestReadOfARemovedFileOrWithADoneContextReportsNothing() {
	path := s.write(s.tempDir(), assistant(opus))
	ctx, cancel := context.WithCancel(s.T().Context())
	cancel()
	_, found := New(1).read(ctx, s.job(path, modelid.KindClaude))
	s.False(found)

	s.Require().NoError(os.Remove(path))
	_, found = New(1).read(s.T().Context(), s.job(path, modelid.KindClaude))
	s.False(found)
}

func (s *SessionFileSuite) TestSubmitAndForgetShareAQueueAndRefuseWhenItIsFull() {
	r := New(2)

	s.True(r.Submit(Job{Session: session}))
	s.True(r.Forget(session))
	s.False(r.Submit(Job{Session: session}))
	s.False(r.Forget(session))
}

func (s *SessionFileSuite) TestRunReportsAgainAfterForgetAndStopsWithItsContext() {
	path := s.write(s.tempDir(), assistant(opus))
	r := New(2)
	ctx, cancel := context.WithCancel(s.T().Context())
	stopped := make(chan struct{})
	go func() {
		r.Run(ctx)
		close(stopped)
	}()

	for range 2 {
		s.Require().True(r.Submit(s.job(path, modelid.KindClaude)))
		select {
		case res := <-r.Results():
			s.Equal(Result{Session: session, Models: []string{opus}}, res)
		case <-time.After(5 * time.Second):
			s.FailNow("no result")
		}
		s.Require().True(r.Forget(session))
	}
	cancel()

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		s.Fail("Run did not stop with its context")
	}
}

func (s *SessionFileSuite) TestRunKeepsReadingWhileResultsWaitToBeTaken() {
	first := s.write(s.tempDir(), assistant(opus))
	second := s.write(s.tempDir(), assistant(sonnet))
	r := New(2)
	go r.Run(s.T().Context())

	s.Require().True(r.Submit(s.job(first, modelid.KindClaude)))
	s.Require().True(r.Submit(s.job(second, modelid.KindClaude)))

	s.Eventually(func() bool { return len(r.Results()) == 2 }, 5*time.Second, 10*time.Millisecond)
	s.Equal([]string{opus}, (<-r.Results()).Models)
	s.Equal([]string{sonnet}, (<-r.Results()).Models)
}

func (s *SessionFileSuite) TestTheFileReadLongestAgoIsForgottenPastTheCap() {
	r := New(1)
	for i := range maxFiles {
		r.files[strconv.Itoa(i)] = &file{used: uint64(i) + 1}
	}
	r.clock = maxFiles
	path := s.write(s.tempDir(), assistant(opus))

	r.read(s.T().Context(), s.job(path, modelid.KindClaude))

	s.Len(r.files, maxFiles)
	s.NotContains(r.files, "0")
	s.Contains(r.files, path)
}

func (s *SessionFileSuite) job(path string, kind modelid.Kind) Job {
	return Job{Session: session, Path: path, UID: os.Getuid(), Kind: kind}
}

// write writes lines to s.jsonl in dir and returns its path.
func (s *SessionFileSuite) write(dir, lines string) string {
	path := filepath.Join(dir, "s.jsonl")
	s.Require().NoError(os.WriteFile(path, []byte(lines), 0o600))
	return path
}

func (s *SessionFileSuite) appendTo(path, lines string) {
	f, err := os.OpenFile(filepath.Clean(path), os.O_APPEND|os.O_WRONLY, 0)
	s.Require().NoError(err)
	_, err = f.WriteString(lines)
	s.Require().NoError(errors.Join(err, f.Close()))
}

// tempDir is a temp folder by its real path: the default one is under /var, a symlink to
// /private/var, which a read refuses to follow.
func (s *SessionFileSuite) tempDir() string {
	dir, err := filepath.EvalSymlinks(s.T().TempDir())
	s.Require().NoError(err)
	return dir
}
