package main

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
)

type ExplainSuite struct {
	cliSuite
}

func TestExplainSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ExplainSuite))
}

// The fixture's net.send to webhook-relay.dev, related to the read of ~/.aws/credentials, and
// its curl run outside any session.
const (
	uploadSuffix = "k0dt7m1e"
	curlID       = "01M8BZ2040K3M5N7P9M1EV8N2F"
	writeSuffix  = "8N2FW9P3"
	exitSuffix   = "P91EV8N2FW"
	scriptSuffix = "P92FW9P3GX"
)

// Models of the model tests; mysteryModel has no known provider.
const (
	anthropic    = "anthropic"
	openai       = "openai"
	claudeOpus   = "claude-opus-5-5"
	mysteryModel = "mystery-1"
)

func (s *ExplainSuite) TestExplainMatchesItsGoldens() {
	cases := []struct {
		golden string
		color  bool
		args   string
	}{
		{golden: "explain/explained-with-related-by-suffix", args: uploadSuffix},
		{golden: "explain/unexplained-outside-a-session", args: curlID},
		{golden: "explain/color", color: true, args: uploadSuffix},
		{golden: "explain/output-json", args: uploadSuffix + " --output json"},
		{golden: "explain/a-write-with-its-content", args: writeSuffix},
		{golden: "explain/an-exit-with-its-usage", args: exitSuffix},
		{golden: "explain/an-exit-with-its-usage-color", color: true, args: exitSuffix},
		{golden: "explain/a-script-written-in-its-session", args: scriptSuffix},
	}
	for _, c := range cases {
		s.Run(c.golden, func() {
			s.writeStore()
			out, errOut, err := s.run(c.color, strings.Fields("explain "+c.args)...)
			s.Require().NoError(err)
			s.Empty(errOut)
			s.golden(c.golden, out)
		})
	}
}

func (s *ExplainSuite) TestARelatedEventThatRetentionRemovedIsSaidToBeGone() {
	const id = "01M8E80000K3M5N7P9REL8TED0"
	s.appendAt(testNow.Add(-48*time.Hour), fillerEvent(testNow.Add(-48*time.Hour)))
	s.writeStore()
	ev := fillerEvent(testNow)
	ev.ID, ev.Related = id, []string{fillerID}
	s.appendAt(testNow, ev)
	s.retain(testNow, store.Retention{MaxAge: store.DefaultRetention.MaxAge, MaxBytes: 1})

	out, _, err := s.run(false, "explain", id)
	s.Require().NoError(err)
	s.Contains(out, "Related  "+fillerID+"  no longer stored\n")
}

func (s *ExplainSuite) TestExplainRefuses() {
	cases := []struct {
		name    string
		noStore bool
		id      string
		wantErr error
	}{
		{name: caseNoStore, noStore: true, id: curlID, wantErr: errNoStore},
		{name: "a suffix shorter than 6 characters", id: "M1E", wantErr: errBadValue},
		{name: "an ID no event has", id: "ZZZZZZZZ", wantErr: store.ErrNoEvent},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			if !c.noStore {
				s.writeStore()
			}
			_, _, err := s.run(false, "explain", c.id)
			s.Require().ErrorIs(err, c.wantErr)
		})
	}
}

func (s *ExplainSuite) TestRelativeTimeSaysBeforeOrAfter() {
	cases := []struct {
		name string
		d    time.Duration
		want string
	}{
		{name: "earlier, to the second", d: -3200 * time.Millisecond, want: "3s earlier"},
		{name: "later, in minutes", d: 125 * time.Second, want: "2m5s later"},
		{name: "under half a second", d: 400 * time.Millisecond, want: "at the same time"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, relativeTime(c.d))
		})
	}
}

func (s *ExplainSuite) TestModelLineSaysTheProviderAndWhereTheModelWasLearned() {
	cases := []struct {
		name  string
		model event.Model
		want  string
	}{
		{"a model from a session file", event.Model{Provider: anthropic, Name: claudeOpus, Source: event.SourceSessionFile},
			claudeOpus + " (anthropic, session file)"},
		{"a model from the command line", event.Model{Provider: openai, Name: "gpt-5.2", Source: event.SourceCLIFlag},
			"gpt-5.2 (openai, command line)"},
		{"a provider from the api host", event.Model{Provider: openai, Source: event.SourceAPIHost}, "[openai] (API host)"},
		{"a model of no known provider", event.Model{Name: mysteryModel, Source: event.SourceCLIFlag}, mysteryModel + " (command line)"},
		{"a source dashcam does not fill is shown as stored", event.Model{Provider: anthropic, Name: claudeOpus, Source: "hook"},
			claudeOpus + " (anthropic, hook)"},
		{"a model with no source", event.Model{Name: mysteryModel}, mysteryModel},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, modelLine(c.model))
		})
	}
}

func (s *ExplainSuite) TestProcessChainNamesEachAncestorWithItsPID() {
	cases := []struct {
		name string
		proc event.Proc
		want string
	}{
		{name: "a lineage", proc: event.Proc{Lineage: []string{"npm exec 48902", "zsh 48890"}}, want: "npm exec (48902) ← zsh (48890)"},
		{name: "no lineage", proc: event.Proc{PID: 7, Exe: "/bin/zsh"}, want: "/bin/zsh (7)"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, processChain(c.proc))
		})
	}
}

func (s *ExplainSuite) TestExitLineSaysTheCodeOrSignalAndRunTime() {
	code := func(c int) *int { return &c }
	cases := []struct {
		name string
		exit *event.Exit
		want string
	}{
		{name: "no exit", want: ""},
		{name: "a code and a run time", exit: &event.Exit{Code: code(3), RunMS: 4120}, want: "code 3, ran 4.1 s"},
		{name: "code 0 is shown", exit: &event.Exit{Code: code(0)}, want: "code 0"},
		{name: "a signal and a long run", exit: &event.Exit{Signal: 9, RunMS: 125000}, want: "killed by signal 9, ran 2m5s"},
		{name: "a run time alone", exit: &event.Exit{RunMS: 500}, want: "ran 0.5 s"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, exitLine(c.exit))
		})
	}
}

func (s *ExplainSuite) TestFileStatLineSaysSizeModeAndOwner() {
	cases := []struct {
		name string
		file *event.File
		want string
	}{
		{name: "no file", want: ""},
		{name: "a file with no stat", file: &event.File{Path: "/x"}, want: ""},
		{
			name: "a regular file drops the type bits from its mode",
			file: &event.File{Stat: &event.FileStat{Size: 1432, Mode: 0o100644, UID: 501, GID: 20}},
			want: "1.4 KiB, mode 0644, uid 501 gid 20",
		},
		{
			name: "an empty root-owned setuid file keeps its zeros and the setuid bit",
			file: &event.File{Stat: &event.FileStat{Mode: 0o104755}},
			want: "0 B, mode 4755, uid 0 gid 0",
		},
		{
			name: "a write that grew a new file says it was empty",
			file: &event.File{Stat: &event.FileStat{Size: 2048, Mode: 0o100600, UID: 501, GID: 20}, SizeBefore: new(int64(0))},
			want: "2 KiB (was 0 B), mode 0600, uid 501 gid 20",
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, fileStatLine(c.file))
		})
	}
}

func (s *ExplainSuite) TestUsageLineSaysWhatTheProcessUsedAndWhenItWasRead() {
	exited := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		exit *event.Exit
		want string
	}{
		{name: "no exit", want: ""},
		{name: "an exit with no usage", exit: &event.Exit{Code: new(0)}, want: ""},
		{
			name: "every figure read at the exit",
			exit: &event.Exit{CPUMS: 1230, PeakMem: 48 << 20, DiskRead: 2 << 20, DiskWritten: 4096},
			want: "cpu 1.2 s, peak memory 48 MiB, read 2 MiB, wrote 4 KiB",
		},
		{
			name: "a usage sampled before the exit says how long before",
			exit: &event.Exit{CPUMS: 500, SampledAt: exited.Add(-3 * time.Second)},
			want: "cpu 0.5 s, sampled 3s earlier",
		},
		{name: "a sample time with no figures says nothing", exit: &event.Exit{SampledAt: exited}, want: ""},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, usageLine(c.exit, exited))
		})
	}
}

func (s *ExplainSuite) TestContentLineSaysTheDigestQuarantineAndLines() {
	const digestHex = "ab12"
	cases := []struct {
		name string
		file *event.File
		want string
	}{
		{name: "no file", want: ""},
		{name: "a file with nothing known of its content", file: &event.File{Path: "/x"}, want: ""},
		{
			name: "a hashed file changed against HEAD",
			file: &event.File{SHA256: digestHex, Diff: &event.Diff{Added: 12, Removed: 3, Base: event.DiffHead}},
			want: "sha256 " + digestHex + ", +12 −3 against HEAD",
		},
		{
			name: "a file git does not track counts every line as added",
			file: &event.File{SHA256: digestHex, Diff: &event.Diff{Added: 40, Base: event.DiffUntracked}},
			want: "sha256 " + digestHex + ", +40 −0, not in git",
		},
		{
			name: "a count past the edit bound says it is about that many",
			file: &event.File{SHA256: digestHex, Diff: &event.Diff{Added: 4100, Removed: 4000, Base: event.DiffHead, Approx: true}},
			want: "sha256 " + digestHex + ", about +4100 −4000 against HEAD",
		},
		{
			name: "a skipped hash gives the reason, and a quarantined file says so",
			file: &event.File{HashSkipped: event.HashTooLarge, Quarantined: true},
			want: "not hashed: too_large, quarantined",
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, contentLine(c.file))
		})
	}
}
