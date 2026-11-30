package eslogger

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
)

// recordedFixtures holds the sanitized eslogger lines recorded on macOS 26.5
// (doc/phase-0-results.md, G6).
var recordedFixtures = os.DirFS(filepath.Join("..", "..", "..", "..", "testdata", "eslogger", "26.5"))

type fixtureWant struct {
	kind event.Kind
	// skipped is true when no line of the file is stored.
	skipped bool
	wantErr error
}

// fixtureKinds says what every fixture file decodes to. A fixture file with no row fails
// TestEveryFixtureFileHasARow, so a new recording can't go untested.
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
	"sudo.ndjson":     {wantErr: ErrUnknownEvent},
	"setuid.ndjson":   {wantErr: ErrUnknownEvent},
}

type FixturesSuite struct {
	suite.Suite
}

func TestFixturesSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(FixturesSuite))
}

func (s *FixturesSuite) TestEveryFixtureFileHasARow() {
	files, err := fs.Glob(recordedFixtures, "*.ndjson")
	s.Require().NoError(err)
	s.Require().NotEmpty(files)
	for _, name := range files {
		s.Contains(fixtureKinds, name)
	}
	s.Len(fixtureKinds, len(files))
}

func (s *FixturesSuite) TestEveryFixtureLineDecodesToItsKind() {
	for name, want := range fixtureKinds {
		s.Run(name, func() {
			lines := fixtureLines(s.T(), name)
			for i, line := range lines {
				rec, stored, err := Decode(line)
				if want.wantErr != nil {
					s.Require().ErrorIs(err, want.wantErr, "line %d", i+1)
					continue
				}
				s.Require().NoError(err, "line %d", i+1)
				s.Require().Equal(!want.skipped, stored, "line %d", i+1)
				if stored {
					s.assertComplete(rec, want.kind, i+1)
				}
			}
		})
	}
}

func (s *FixturesSuite) assertComplete(rec Record, kind event.Kind, line int) {
	ev := rec.Event
	s.Equal(kind, ev.Kind, "line %d", line)
	s.Equal(Source, ev.Source, "line %d", line)
	s.False(ev.Time.IsZero(), "line %d: time", line)
	s.NotZero(rec.Seq, "line %d: seq", line)
	s.NotZero(rec.PIDVersion, "line %d: pidversion", line)
	s.NotZero(ev.Proc.PID, "line %d: pid", line)
	s.NotEmpty(ev.Proc.Exe, "line %d: exe", line)
	if kind == event.KindProcExec {
		s.NotEmpty(ev.Proc.Args, "line %d: args", line)
		s.NotEmpty(ev.Proc.Cwd, "line %d: cwd", line)
	}
	if kind != event.KindProcExec && kind != event.KindProcFork && kind != event.KindProcExit {
		s.Require().NotNil(ev.File, "line %d: file", line)
		s.NotEmpty(ev.File.Path, "line %d: path", line)
	}
	if kind == event.KindFileRename {
		s.NotEmpty(ev.File.OldPath, "line %d: old path", line)
	}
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

func fixtureLines(tb testing.TB, name string) [][]byte {
	tb.Helper()
	raw, err := fs.ReadFile(recordedFixtures, name)
	if err != nil {
		tb.Fatal(err)
	}
	return bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
}
