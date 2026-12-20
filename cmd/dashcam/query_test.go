package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/index"
)

type QuerySuite struct {
	cliSuite
}

func TestQuerySuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(QuerySuite))
}

func (s *QuerySuite) TestQueryMatchesItsGoldens() {
	cases := []struct {
		golden string
		color  bool
		args   string
	}{
		{golden: "query/table-spanning-sessions-and-days"},
		{golden: "query/table-one-session-today", args: "--session latest"},
		{golden: "query/table-color", color: true, args: "--session latest --sort level"},
		{golden: "query/group-by-agent", args: "--group-by agent"},
		{golden: "query/group-by-model-over-a-week", args: "--group-by model --since 7d --min-level info"},
		{golden: "query/group-by-session-of-one-provider", args: "--group-by session --provider openai --since 7d"},
		{golden: "query/group-by-output-json", args: "--group-by agent --output json"},
		{golden: "query/output-json", args: argJSON},
		{golden: "query/all-output-ndjson", args: "--all --since 7d --min-level info --output ndjson"},
	}
	for _, c := range cases {
		s.Run(c.golden, func() {
			s.writeStore()
			out, errOut, err := s.run(c.color, strings.Fields("query "+c.args)...)
			s.Require().NoError(err)
			s.Empty(errOut)
			s.golden(c.golden, out)
		})
	}
}

func (s *QuerySuite) TestQuerySelects() {
	newest := []int{20, 18, 17, 16, 15, 14, 13, 12, 11, 9, 7}
	byLevel := []int{16, 15, 11, 14, 17, 12, 7, 20, 13, 9, 18}
	cases := []struct {
		name string
		args string
		want []int
	}{
		{name: "the last 24 hours at LOW and above, newest first", want: newest},
		{name: "every page of --all", args: argAll, want: newest},
		{name: "INFO and above", args: "--min-level info", want: []int{20, 19, 18, 17, 16, 15, 14, 13, 12, 11, 10, 9, 8, 7}},
		{name: "HIGH and above", args: "--min-level HIGH", want: []int{16, 15, 14, 11}},
		{
			name: "a --until date is read in the local zone and excludes an event at its first instant",
			args: "--since 7d --until 2026-11-26", want: []int{4, 3, 2},
		},
		{name: "the latest session", args: "--session latest", want: []int{20, 18, 17, 16, 15, 14}},
		{name: "a session drops the 24-hour default", args: "--session s_01JDX4A1B2", want: []int{4, 3, 2}},
		{name: "a session with an explicit --since keeps it", args: "--session s_01JDX4A1B2 --since 24h"},
		{name: "one agent", args: "--agent codex-cli", want: []int{11, 9}},
		{name: "one provider", args: "--provider anthropic --since 7d", want: []int{20, 18, 17, 16, 15, 14, 4, 3, 2}},
		{name: "a model glob", args: "--model gpt-5*", want: []int{13, 12, 11, 9}},
		{name: "a kind glob", args: "--kind file.*", want: []int{15, 14, 13, 12}},
		{name: "a path glob under the home", args: "--path ~/.aws/*", want: []int{15}},
		{name: "a host glob", args: "--host webhook-relay.*", want: []int{16}},
		{name: "a host in capitals matches its lowercase name", args: "--host GITHUB.COM --since 400d --min-level info", want: []int{4}},
		{name: "unexplained events", args: "--unexplained", want: []int{17, 15, 11, 7}},
		{name: "worst first", args: argSortLevel, want: byLevel},
		{name: "least severe first, over every page", args: "--sort level --order asc --all", want: reversed(byLevel)},
		{name: "oldest first", args: argOrderAsc, want: reversed(newest)},
		{name: "the newest two", args: "--limit 2", want: []int{20, 18}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeStore()
			out, _, err := s.run(false, strings.Fields("query --output ndjson "+c.args)...)
			s.Require().NoError(err)
			s.Equal(s.fixtureIDs(c.want), s.ndjsonIDs(out))
		})
	}
}

func (s *QuerySuite) TestMoreEventsAreSaidOnStderrOnlyWhenTheyMatch() {
	cases := []struct {
		name    string
		args    string
		wantErr string
	}{
		{name: "a page shorter than the matches", args: "--limit 10", wantErr: "more events match: use --limit or --all\n"},
		{name: "a page as long as the matches", args: "--limit 11"},
		{name: "every page", args: argAll},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeStore()
			_, errOut, err := s.run(false, strings.Fields("query --output ndjson "+c.args)...)
			s.Require().NoError(err)
			s.Equal(c.wantErr, errOut)
		})
	}
}

func (s *QuerySuite) TestGroupByRefusesFlagsThatShapeAListing() {
	for _, flag := range []string{"--limit 5", argAll, "--sort level", "--order asc"} {
		s.Run(flag, func() {
			_, _, err := s.run(false, strings.Fields("query --group-by agent "+flag)...)
			s.Require().ErrorContains(err, "group-by")
		})
	}
}

func (s *QuerySuite) TestQueryRefuses() {
	cases := []struct {
		name    string
		noStore bool
		args    string
		wantErr error
	}{
		{name: caseNoStore, noStore: true, args: "--output ndjson", wantErr: errNoStore},
		{name: "a --until that is no time", args: "--until tomorrow", wantErr: errBadTime},
		{name: "an unknown --min-level", args: "--min-level SEVERE", wantErr: errBadValue},
		{name: "an unknown --sort", args: "--sort score", wantErr: errBadValue},
		{name: "an unknown --order", args: "--order up", wantErr: errBadValue},
		{name: "a --limit below 1", args: "--limit 0", wantErr: errBadValue},
		{name: "a --limit above the cap", args: "--limit 10001", wantErr: errBadValue},
		{name: "an unknown --group-by", noStore: true, args: "--group-by kind", wantErr: errBadValue},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			if !c.noStore {
				s.writeStore()
			}
			_, _, err := s.run(false, strings.Fields("query "+c.args)...)
			s.Require().ErrorIs(err, c.wantErr)
		})
	}
}

func (s *QuerySuite) TestQueryWritesNoJSONWhenTheStoreCannotBeRead() {
	s.writeStore()
	segments, err := filepath.Glob(filepath.Join(store.EventsDir(s.dir), "*"))
	s.Require().NoError(err)
	for _, seg := range segments {
		s.Require().NoError(os.RemoveAll(seg), "remove a segment, or a level's chain folder")
	}
	out, _, err := s.run(false, "query", "--output", "json", "--all")
	s.Require().ErrorIs(err, store.ErrRemoved)
	s.Empty(out)
}

type flakyReader struct {
	eventReader

	calls     int
	failCalls []int
}

func (f *flakyReader) Events(ctx context.Context, q index.Query) (store.Page, error) {
	f.calls++
	if slices.Contains(f.failCalls, f.calls) {
		return store.Page{}, fmt.Errorf("read: %w", store.ErrRemoved)
	}
	return f.eventReader.Events(ctx, q)
}

func (s *QuerySuite) TestWriteAllRereadsAPageWhoseSegmentRetentionRemoved() {
	cases := []struct {
		name      string
		failCalls []int
		wantErr   error
	}{
		{name: "a second page read again once", failCalls: []int{2}},
		{name: "a second page read again until the last try", failCalls: []int{2, 3}},
		{name: "a second page that fails every try", failCalls: []int{2, 3, 4}, wantErr: store.ErrRemoved},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeStore()
			r, err := store.OpenReader(s.T().Context(), s.dir)
			s.Require().NoError(err)
			defer func() { s.Require().NoError(r.Close()) }()
			var out bytes.Buffer
			jw := &jsonWriter{w: &out, format: outputNDJSON}
			q := index.Query{Since: testNow.Add(-24 * time.Hour), MinLevel: event.LevelLow, Limit: 3}

			err = writeAll(s.T().Context(), &flakyReader{eventReader: r, failCalls: c.failCalls}, q, func(ev *event.Event) error { return jw.write(ev) })
			s.Require().ErrorIs(err, c.wantErr)
			if c.wantErr == nil {
				s.Equal(11, strings.Count(out.String(), "\n"))
			}
		})
	}
}

func (s *QuerySuite) TestExpandHomeReadsTheHomeLiterally() {
	cases := []struct {
		name    string
		home    string
		path    string
		want    string
		wantErr error
	}{
		{name: "a glob with no tilde", home: "/Users/dev", path: "/etc/*", want: "/etc/*"},
		{name: "a glob under the home", home: "/Users/dev", path: "~/.aws/*", want: "/Users/dev/.aws/*"},
		{name: "a home with glob characters", home: "/Users/a*b?[c]", path: "~/x", want: "/Users/a[*]b[?][[]c]/x"},
		{name: "a tilde with no home", path: "~/.aws/*", wantErr: errNoHome},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			got, err := env{home: c.home}.expandHome(c.path)
			s.Require().ErrorIs(err, c.wantErr)
			s.Equal(c.want, got)
		})
	}
}

func (s *QuerySuite) TestAliasPathReadsMacOSLinksUnderPrivate() {
	cases := []struct {
		name        string
		path        string
		want        string
		wantAliased bool
	}{
		{name: "a file under /tmp", path: "/tmp/probe*", want: "/private/tmp/probe*", wantAliased: true},
		{name: "/tmp itself", path: "/tmp", want: "/private/tmp", wantAliased: true},
		{name: "a file under /var", path: "/var/db/dslocal/*", want: "/private/var/db/dslocal/*", wantAliased: true},
		{name: "a file under /etc", path: "/etc/sudoers", want: "/private/etc/sudoers", wantAliased: true},
		{name: "a path that only starts with the letters of /tmp", path: "/tmpfoo/x", want: "/tmpfoo/x"},
		{name: "a path that only starts with the letters of /var", path: "/variable", want: "/variable"},
		{name: "a path already under /private", path: "/private/tmp/x", want: "/private/tmp/x"},
		{name: "a path under the home", path: "/Users/dev/tmp/x", want: "/Users/dev/tmp/x"},
		{name: "a glob that starts with a star", path: "*/tmp/x", want: "*/tmp/x"},
		{name: "no path", path: "", want: ""},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			got, aliased := aliasPath(c.path)
			s.Equal(c.want, got)
			s.Equal(c.wantAliased, aliased)
		})
	}
}

func (s *QuerySuite) TestPathGlobNoticesAreSaidOnStderrOnlyWhenTheyApply() {
	cases := []struct {
		name string
		args string
		want string
	}{
		{
			name: "an aliased glob says how it was read, then that nothing matched",
			args: "--path /tmp/none*",
			want: "path /tmp/none* matched as /private/tmp/none* (macOS keeps /tmp, /var and /etc under /private)\n" +
				"no events match\n",
		},
		{name: "a glob under /private says nothing about aliases", args: "--path /private/tmp/none*", want: "no events match\n"},
		{
			name: "a glob with no leading slash says it must start with one",
			args: "--path README.md",
			want: "no events match: --path is matched against the whole stored path, so start it with /, ~/ or *\n",
		},
		{name: "a glob that starts with a star gets no hint", args: "--path *none", want: "no events match\n"},
		{
			name: "a grouped query says the same",
			args: "--path /etc/none* --group-by agent",
			want: "path /etc/none* matched as /private/etc/none* (macOS keeps /tmp, /var and /etc under /private)\n" +
				"no events match\n",
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeStore()
			out, errOut, err := s.run(false, strings.Fields("query --since 7d "+c.args)...)
			s.Require().NoError(err)
			s.Empty(out)
			s.Equal(c.want, errOut)
		})
	}
}

func (s *QuerySuite) TestNoMatchingEventsIsSaidOnStderr() {
	s.writeStore()
	out, errOut, err := s.run(false, "query", "--since", "1m")
	s.Require().NoError(err)
	s.Empty(out)
	s.Equal("no events match\n", errOut)
}

const exampleHost = "example.org"

func (s *QuerySuite) TestWhatShowsTheCountOfAReadThatStandsForRepeats() {
	e := env{home: testHome}
	read := func(count int) *event.Event {
		return &event.Event{Kind: event.KindFileRead, File: &event.File{Path: testHome + "/a"}, Count: count}
	}

	cases := []struct {
		name  string
		count int
		want  string
	}{
		{"a count of 3 is shown after the path", 3, "~/a ×3"},
		{"a count of 1 is not shown", 1, "~/a"},
		{"no count is not shown", 0, "~/a"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, e.what(read(c.count)))
		})
	}
}

func (s *QuerySuite) TestWhatDigestsFlows() {
	cases := []struct {
		name string
		ev   event.Event
		want string
	}{
		{
			name: "a flow to a DNS name seen for the first time",
			ev:   event.Event{Kind: event.KindNetSend, Net: &event.Net{DNSName: exampleHost, TLSSNI: "cdn." + exampleHost, BytesOut: 1342, BytesIn: 20, FirstSeen: true}},
			want: "↑1.3 KiB ↓20 B → " + exampleHost + " · first seen",
		},
		{
			name: "a connect shows only where it goes",
			ev:   event.Event{Kind: event.KindNetConnect, Net: &event.Net{DNSName: exampleHost, RemoteIP: "198.51.100.7", RemotePort: 443}},
			want: "→ " + exampleHost,
		},
		{
			name: "a server name alone is shown beside the address, not as the host",
			ev:   event.Event{Kind: event.KindNetConnect, Net: &event.Net{TLSSNI: exampleHost, RemoteIP: "198.51.100.7", RemotePort: 443}},
			want: "→ 198.51.100.7:443 (SNI " + exampleHost + ")",
		},
		{
			name: "a flow of a whole number of gigabytes and a few seconds",
			ev:   event.Event{Kind: event.KindNetSend, Net: &event.Net{DNSName: exampleHost, BytesOut: 20 << 30, DurationMS: 3240}},
			want: "↑20 GiB ↓0 B → " + exampleHost + " · 3.2 s",
		},
		{
			name: "a flow longer than a minute is shown in minutes and seconds",
			ev:   event.Event{Kind: event.KindNetSend, Net: &event.Net{DNSName: exampleHost, DurationMS: 125_400}},
			want: "↑0 B ↓0 B → " + exampleHost + " · 2m5s",
		},
		{
			name: "a flow with only an IPv6 address",
			ev:   event.Event{Kind: event.KindNetConnect, Net: &event.Net{RemoteIP: "2001:db8::1", RemotePort: 443}},
			want: "→ [2001:db8::1]:443",
		},
		{
			name: "a listener shows its port",
			ev:   event.Event{Kind: event.KindNetListen, Net: &event.Net{Proto: "tcp", LocalPort: 8080}},
			want: "listening on tcp port 8080",
		},
	}
	e := env{home: testHome}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, e.what(&c.ev))
		})
	}
}

func (s *QuerySuite) TestWhatDigestsEachKindFamily() {
	long := "python3 -c " + strings.Repeat("x", 60)
	cases := []struct {
		name string
		ev   event.Event
		want string
	}{
		{
			name: "a file under the home",
			ev:   event.Event{Kind: event.KindFileRead, File: &event.File{Path: testHome + "/.aws/credentials"}},
			want: "~/.aws/credentials",
		},
		{
			name: "a rename shows both paths",
			ev:   event.Event{Kind: event.KindFileRename, File: &event.File{OldPath: "/tmp/a", Path: testHome + "/b"}},
			want: "/tmp/a → ~/b",
		},
		{
			name: "a process shows its command line",
			ev:   event.Event{Kind: event.KindPrivSudo, Proc: event.Proc{Args: []string{"sudo", "-n", "true"}}},
			want: "sudo -n true",
		},
		{
			name: "a long command line loses its middle",
			ev:   event.Event{Kind: event.KindProcExec, Proc: event.Proc{Args: strings.Fields(long)}},
			want: "python3 -c xxxxxxxxxxxxxxxxxx…" + strings.Repeat("x", 30),
		},
		{
			name: "a process with no arguments shows its executable",
			ev:   event.Event{Kind: event.KindOSScreen, Proc: event.Proc{Exe: testHome + "/bin/grab"}},
			want: "~/bin/grab",
		},
	}
	e := env{home: testHome}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, e.what(&c.ev))
		})
	}
}

func (s *QuerySuite) TestWhatDigestsWritesAndExits() {
	cases := []struct {
		name string
		ev   event.Event
		want string
	}{
		{
			name: "an exit shows its code, run time and CPU time",
			ev: event.Event{Kind: event.KindProcExit, Proc: event.Proc{
				Args: []string{"go", "test"}, Exit: &event.Exit{Code: new(3), RunMS: 4120, CPUMS: 1230},
			}},
			want: "go test · exit 3 · 4.1 s · cpu 1.2 s",
		},
		{
			name: "an exit by a signal with no run time shows the signal",
			ev:   event.Event{Kind: event.KindProcExit, Proc: event.Proc{Args: []string{"sleep", "9"}, Exit: &event.Exit{Signal: 9}}},
			want: "sleep 9 · signal 9",
		},
		{
			name: "a run of a file the session wrote says so",
			ev:   event.Event{Kind: event.KindProcExec, Proc: event.Proc{Args: []string{"./build.sh"}, WrittenInSession: true}},
			want: "./build.sh · written in session",
		},
		{
			name: "a write shows its sizes and the lines it changed",
			ev: event.Event{Kind: event.KindFileWrite, File: &event.File{
				Path: testHome + "/r/retry.go", Stat: &event.FileStat{Size: 1434}, SizeBefore: new(int64(1229)),
				Diff: &event.Diff{Added: 12, Removed: 3, Base: event.DiffHead},
			}},
			want: "~/r/retry.go · 1.2 KiB → 1.4 KiB · +12 −3",
		},
		{
			name: "a write of a new file git does not track shows one size and says untracked",
			ev: event.Event{Kind: event.KindFileWrite, File: &event.File{
				Path: testHome + "/r/new.go", Stat: &event.FileStat{Size: 300}, Diff: &event.Diff{Added: 20, Base: event.DiffUntracked},
			}},
			want: "~/r/new.go · 300 B · +20 −0 untracked",
		},
		{
			name: "a write past the edit bound says its counts are about that many",
			ev: event.Event{Kind: event.KindFileWrite, File: &event.File{
				Path: testHome + "/r/big.go", Stat: &event.FileStat{Size: 300}, Diff: &event.Diff{Added: 4100, Removed: 4000, Approx: true},
			}},
			want: "~/r/big.go · 300 B · about +4100 −4000",
		},
		{
			name: "a write with no stat shows only its path",
			ev:   event.Event{Kind: event.KindFileWrite, File: &event.File{Path: testHome + "/r/a.go"}},
			want: "~/r/a.go",
		},
	}
	e := env{home: testHome}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, e.what(&c.ev))
		})
	}
}

func (s *QuerySuite) TestParseTimeReadsDurationsDaysTimesAndDates() {
	cases := []struct {
		name    string
		value   string
		want    time.Time
		wantErr error
	}{
		{name: "minutes", value: "90m", want: testNow.Add(-90 * time.Minute)},
		{name: "days", value: "7d", want: testNow.AddDate(0, 0, -7)},
		{name: "an RFC 3339 time", value: "2026-11-20T10:00:00+02:00", want: time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)},
		{name: "a date in the local zone", value: "2026-11-20", want: time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)},
		{name: "negative days", value: "-1d", wantErr: errBadTime},
		{name: "a word", value: "yesterday", wantErr: errBadTime},
		{name: "a date with no day", value: "2026-11", wantErr: errBadTime},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			got, err := parseTime(c.value, testNow, testZone)
			s.Require().ErrorIs(err, c.wantErr)
			s.True(c.want.Equal(got), "got %s", got)
		})
	}
}

func reversed(lines []int) []int {
	out := slices.Clone(lines)
	slices.Reverse(out)
	return out
}
