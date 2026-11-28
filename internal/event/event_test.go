package event

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type EventSuite struct {
	suite.Suite
}

func TestEventSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(EventSuite))
}

func (s *EventSuite) TestJSONShape() {
	ts := time.Date(2026, 11, 27, 10, 9, 41, 0, time.UTC)
	cases := []struct {
		name  string
		event Event
		want  string
	}{
		{
			name: "unattributed and unexplained event keeps null session and intent",
			event: Event{
				RecordType: "event", ID: "01JDX7Q8T2AAAAAAAAAAAAAAAA", Time: ts,
				Host: "dev-mac", Source: "darwin.eslogger", Kind: "proc.exec",
				Proc:  Proc{PID: 10, Exe: "/bin/zsh"},
				Score: 5, Level: LevelInfo, PrevHash: "sha256:a", Hash: "sha256:b",
			},
			want: `{
				"record_type": "event", "id": "01JDX7Q8T2AAAAAAAAAAAAAAAA",
				"time": "2026-11-27T10:09:41Z", "host": "dev-mac",
				"source": "darwin.eslogger", "kind": "proc.exec",
				"session": null, "proc": {"pid": 10, "exe": "/bin/zsh"},
				"intent": null, "score": 5, "level": "INFO",
				"prev_hash": "sha256:a", "hash": "sha256:b"
			}`,
		},
		{
			name: "file event from a session with a linked tool call",
			event: Event{
				RecordType: "event", ID: "01JDX7Q8T2AAAAAAAAAAAAAAAA", Time: ts,
				Host: "dev-mac", Source: "darwin.eslogger", Kind: "file.read",
				Session: &Session{ID: "s_01JDX7F2A0AAAAAAAAAAAAAAAA"},
				Proc:    Proc{PID: 48961, Exe: "node"},
				File:    &File{Path: "/Users/dev/.aws/credentials", Class: "secret"},
				Intent:  &Intent{Tool: "Bash", ToolUseID: "toolu_01H8XK"},
				Score:   67, Level: LevelHigh, Rules: []string{"R01-secret-read"},
				PrevHash: "sha256:a", Hash: "sha256:b",
			},
			want: `{
				"record_type": "event", "id": "01JDX7Q8T2AAAAAAAAAAAAAAAA",
				"time": "2026-11-27T10:09:41Z", "host": "dev-mac",
				"source": "darwin.eslogger", "kind": "file.read",
				"session": {"id": "s_01JDX7F2A0AAAAAAAAAAAAAAAA"},
				"proc": {"pid": 48961, "exe": "node"},
				"file": {"path": "/Users/dev/.aws/credentials", "class": "secret"},
				"intent": {"tool": "Bash", "tool_use_id": "toolu_01H8XK"},
				"score": 67, "level": "HIGH", "rules": ["R01-secret-read"],
				"prev_hash": "sha256:a", "hash": "sha256:b"
			}`,
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			encoded, err := json.Marshal(c.event)
			s.Require().NoError(err)
			s.JSONEq(c.want, string(encoded))

			var decoded Event
			s.Require().NoError(json.Unmarshal(encoded, &decoded))
			s.Equal(c.event, decoded)
		})
	}
}
