package eslogger

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/event"
)

// fixtureDirs holds the sanitized eslogger lines recorded on macOS 26.5 (doc/phase-0-results.md,
// G6) and, for the events no safe script causes, those recorded in a virtual machine on macOS 26.6,
// then the lines hand-written for the event with no recording yet.
var fixtureDirs = []fs.FS{
	os.DirFS(filepath.Join("..", "..", "..", "..", "testdata", "eslogger", "26.5")),
	os.DirFS(filepath.Join("..", "..", "..", "..", "testdata", "eslogger", "26.6")),
	os.DirFS(filepath.Join("testdata", "handwritten")),
}

type fixtureWant struct {
	kind event.Kind
	// skipped is true when no line of the file is stored.
	skipped bool
}

// fixtureKinds says what every subscribed eslogger event decodes to (doc/phase-0.md, D7). Each
// event has one fixture file, named after it, in one of fixtureDirs.
var fixtureKinds = map[string]fixtureWant{
	"exec.ndjson":     {kind: event.KindProcExec},
	"fork.ndjson":     {kind: event.KindProcFork},
	"exit.ndjson":     {kind: event.KindProcExit},
	"open.ndjson":     {kind: event.KindFileRead},
	"close.ndjson":    {skipped: true},
	"write.ndjson":    {kind: event.KindFileWrite},
	"create.ndjson":   {kind: event.KindFileCreate},
	"unlink.ndjson":   {kind: event.KindFileDelete},
	"rename.ndjson":   {kind: event.KindFileRename},
	"setmode.ndjson":  {kind: event.KindFileChmod},
	"setowner.ndjson": {kind: event.KindFileChown},
	"readdir.ndjson":  {kind: event.KindFileReaddir},

	"sudo.ndjson":                    {kind: event.KindPrivSudo},
	"su.ndjson":                      {kind: event.KindPrivSu},
	"setuid.ndjson":                  {kind: event.KindPrivSetuid},
	"authorization_judgement.ndjson": {kind: event.KindPrivAuth},
	"tcc_modify.ndjson":              {kind: event.KindPrivTCC},

	"btm_launch_item_add.ndjson":  {kind: event.KindOSPersist},
	"kextload.ndjson":             {kind: event.KindOSKext},
	"get_task.ndjson":             {kind: event.KindOSTaskAccess},
	"trace.ndjson":                {kind: event.KindOSTaskAccess},
	"remote_thread_create.ndjson": {kind: event.KindOSTaskAccess},
	"screensharing_attach.ndjson": {kind: event.KindOSScreen},
}

// pathKinds are the kinds stored with a file path, and userChangeKinds those stored with Priv.
var (
	pathKinds = []event.Kind{
		event.KindFileRead, event.KindFileOpen, event.KindFileWrite, event.KindFileCreate, event.KindFileDelete,
		event.KindFileRename, event.KindFileChmod, event.KindFileChown, event.KindFileReaddir, event.KindOSPersist,
	}
	userChangeKinds = []event.Kind{event.KindPrivSudo, event.KindPrivSu, event.KindPrivSetuid}
)

type FixturesSuite struct {
	suite.Suite
}

func TestFixturesSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(FixturesSuite))
}

func (s *FixturesSuite) TestTheDecoderCoversExactlyTheSubscribedEvents() {
	s.Len(fixtureKinds, 23, "the roadmap subscribes to 23 events")
	events := make([]string, 0, len(fixtureKinds))
	for file := range fixtureKinds {
		events = append(events, strings.TrimSuffix(file, ".ndjson"))
	}
	s.ElementsMatch(events, slices.Collect(maps.Keys(decoders)))
}

func (s *FixturesSuite) TestEverySubscribedEventHasOneFixtureFile() {
	var files []string
	for _, dir := range fixtureDirs {
		names, err := fs.Glob(dir, "*.ndjson")
		s.Require().NoError(err)
		files = append(files, names...)
	}
	s.ElementsMatch(slices.Collect(maps.Keys(fixtureKinds)), files)
}

func (s *FixturesSuite) TestEveryFixtureLineDecodesToItsKind() {
	for name, want := range fixtureKinds {
		s.Run(name, func() {
			lines := fixtureLines(s.T(), name)
			s.Require().NotEmpty(lines)
			for i, line := range lines {
				rec, stored, err := Decode(line)
				s.Require().NoError(err, "line %d", i+1)
				s.Require().Equal(!want.skipped, stored, "line %d", i+1)
				if stored {
					s.assertComplete(rec, line, want.kind, i+1)
				}
			}
		})
	}
}

func (s *FixturesSuite) TestARecordedRenameOntoANewNameJoinsFolderAndFileName() {
	const dir = "/private/tmp/dashcam-fixtures/dashcam-replay.nIOVNB/exfil.git"
	rec, stored, err := Decode(fixtureLines(s.T(), "rename.ndjson")[3])
	s.Require().NoError(err)
	s.Require().True(stored)
	s.Equal(&event.File{Path: dir + "/HEAD", OldPath: dir + "/HEAD.lock"}, rec.Event.File)
}

func (s *FixturesSuite) assertComplete(rec collect.Record, raw []byte, kind event.Kind, line int) {
	ev := rec.Event
	s.Equal(kind, ev.Kind, "line %d", line)
	s.Equal(Source, ev.Source, "line %d", line)
	s.False(ev.Time.IsZero(), "line %d: time", line)
	s.Equal(rawSeq(s.T(), raw), rec.Seq, "line %d: seq", line)
	s.NotZero(rec.PIDVersion, "line %d: pidversion", line)
	s.NotZero(ev.Proc.PID, "line %d: pid", line)
	s.NotEmpty(ev.Proc.Exe, "line %d: exe", line)
	if kind == event.KindProcExec {
		s.NotEmpty(ev.Proc.Args, "line %d: args", line)
		s.NotEmpty(ev.Proc.Cwd, "line %d: cwd", line)
	}
	if slices.Contains(pathKinds, kind) {
		s.Require().NotNil(ev.File, "line %d: file", line)
		s.NotEmpty(ev.File.Path, "line %d: path", line)
	}
	if kind == event.KindFileRename {
		s.NotEmpty(ev.File.OldPath, "line %d: old path", line)
	}
	if slices.Contains(userChangeKinds, kind) {
		s.Require().NotNil(ev.Priv, "line %d: priv", line)
		s.NotNil(ev.Priv.FromUID, "line %d: from uid", line)
		s.NotNil(ev.Priv.ToUID, "line %d: to uid", line)
	}
	if kind == event.KindOSTaskAccess {
		s.Require().NotNil(ev.Target, "line %d: target", line)
		s.NotZero(ev.Target.PID, "line %d: target pid", line)
		s.NotEmpty(ev.Target.Exe, "line %d: target exe", line)
	}
}

// rawSeq reads global_seq_num straight from the line. Decoding it again with the decoder's own
// field name would prove nothing, and eslogger numbers its first message 0.
func rawSeq(t *testing.T, raw []byte) uint64 {
	t.Helper()
	var m struct {
		Seq uint64 `json:"global_seq_num"`
	}
	require.NoError(t, json.Unmarshal(raw, &m))
	return m.Seq
}

func BenchmarkDecode(b *testing.B) {
	lines := make([][]byte, 0, 3*len(fixtureKinds))
	for name := range fixtureKinds {
		lines = append(lines, fixtureLines(b, name)...)
	}
	b.ResetTimer()
	for b.Loop() {
		for _, line := range lines {
			_, _, _ = Decode(line)
		}
	}
	b.ReportMetric(float64(b.N*len(lines))/b.Elapsed().Seconds(), "lines/s")
}

// fixtureLines returns the lines of a fixture file, without the comment line a hand-written
// file starts with.
func fixtureLines(tb testing.TB, name string) [][]byte {
	tb.Helper()
	for _, dir := range fixtureDirs {
		raw, err := fs.ReadFile(dir, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			tb.Fatal(err)
		}
		return slices.DeleteFunc(bytes.Split(bytes.TrimSpace(raw), []byte("\n")), func(line []byte) bool {
			return bytes.HasPrefix(line, []byte("#"))
		})
	}
	return nil
}
