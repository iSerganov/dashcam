package event

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type GoldenSuite struct {
	suite.Suite
}

func TestGoldenSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(GoldenSuite))
}

func (s *GoldenSuite) TestEventRecordsRoundTrip() {
	cases := []struct {
		name string
		file string
	}{
		{"net.send upload with full session, proc, net and intent", "event_net_send_critical.json"},
		{"secret file read linked to a tool call", "event_file_read_secret.json"},
		{"unexplained persistence write keeps a null intent", "event_file_write_unexplained.json"},
		{"process not attributed to any session keeps a null session", "event_proc_exec_unattributed.json"},
		{"exec of a third-party binary keeps its signing and Team IDs", "event_proc_exec_signed.json"},
		{"sudo to root keeps who became whom and the command", "event_priv_sudo.json"},
		{"task access keeps the target process apart from the actor", "event_os_task_access.json"},
		{"write to a path the OS cut short keeps the truncation flag", "event_file_write_truncated.json"},
		{"write keeps the file's size before, its stat and hash after, and how many writes it joins", "event_file_write_stat.json"},
		{"write of a file too large to hash keeps why it has no hash", "event_file_write_hash_skipped.json"},
		{"refused pause request keeps what it asked for", "event_logger_pause.json"},
		{"exit of a process keeps its code, run time and usage", "event_proc_exit.json"},
		{"exit of a process a signal killed keeps the signal, no code, and when its usage was sampled", "event_proc_exit_signal.json"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			raw := s.readGolden(c.file)
			var ev Event
			s.decodeStrict(raw, &ev)

			s.Equal(RecordTypeEvent, ev.RecordType)
			s.Equal(LevelOf(ev.Score), ev.Level, "level must match the score band")
			s.reencodesTo(raw, ev)
		})
	}
}

func (s *GoldenSuite) TestSessionRecordsRoundTrip() {
	cases := []struct {
		name string
		file string
	}{
		{"ended session with exact model and level counts", "session_ended.json"},
		{"running session with only the provider known has no ended time", "session_running.json"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			raw := s.readGolden(c.file)
			var rec SessionRecord
			s.decodeStrict(raw, &rec)

			s.Equal(RecordTypeSession, rec.RecordType)
			s.reencodesTo(raw, rec)
		})
	}
}

func (s *GoldenSuite) TestPauseRecordsRoundTrip() {
	cases := []struct {
		name string
		file string
	}{
		{"pause from the app until a set time keeps who asked", "pause_by_app.json"},
		{"pause from the CLI run with sudo keeps uid 0", "pause_by_cli_as_root.json"},
		{"resume at restart has no requester", "resume_by_restart.json"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			raw := s.readGolden(c.file)
			var rec PauseRecord
			s.decodeStrict(raw, &rec)

			s.Equal(RecordTypePause, rec.RecordType)
			s.reencodesTo(raw, rec)
		})
	}
}

func (s *GoldenSuite) readGolden(name string) []byte {
	raw, err := fs.ReadFile(os.DirFS(filepath.Join("testdata", "golden")), name)
	s.Require().NoError(err)
	return raw
}

// decodeStrict fails on any golden field the schema does not have, so a field
// dropped or renamed in the Go types breaks the test instead of vanishing silently.
func (s *GoldenSuite) decodeStrict(raw []byte, into any) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	s.Require().NoError(dec.Decode(into))
}

func (s *GoldenSuite) reencodesTo(want []byte, record any) {
	got, err := json.Marshal(record)
	s.Require().NoError(err)
	s.JSONEq(string(want), string(got))
}
