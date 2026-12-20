package index

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
)

type IndexSuite struct {
	suite.Suite

	path string
	ix   *Index
}

func TestIndexSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(IndexSuite))
}

func (s *IndexSuite) SetupTest() {
	s.path = filepath.Join(s.T().TempDir(), "index.db")
	ix, err := Open(s.T().Context(), s.path)
	s.Require().NoError(err)
	s.ix = ix
}

func (s *IndexSuite) TearDownTest() {
	s.Require().NoError(s.ix.Close())
}

func (s *IndexSuite) SetupSubTest() {
	s.TearDownTest()
	s.SetupTest()
}

const (
	testSegment = "events-2026112710.ndjson"
	remoteIP    = "203.0.113.47"
)

var ts = time.Date(2026, 11, 27, 10, 9, 41, 0, time.UTC)

func newEvent(id string) *event.Event {
	return &event.Event{
		RecordType: event.RecordTypeEvent, ID: id, Time: ts, Kind: event.KindProcExec,
		Score: 5, Level: event.LevelInfo, Hash: "sha256:" + id,
	}
}

type indexedRow struct {
	SessionID, Agent, Provider, Model, Path, RemoteHost, ToolUseID, Rules sql.NullString
	Level, Score                                                          int
}

func str(v string) sql.NullString { return sql.NullString{String: v, Valid: true} }

type columnCase struct {
	name   string
	mutate func(*event.Event)
	want   indexedRow
}

func columnCases() []columnCase {
	session := &event.Session{
		ID:    "s_1",
		Agent: event.Agent{Name: "claude-code"},
		Model: &event.Model{Provider: "anthropic", Name: "claude-opus-4-6", Source: "hook"},
	}
	return []columnCase{
		{
			name:   "unattributed unexplained event stores NULL session, agent and tool call",
			mutate: func(*event.Event) {},
			want:   indexedRow{Level: 0, Score: 5},
		},
		{
			name: "session agent and model are copied onto the row",
			mutate: func(ev *event.Event) {
				ev.Session = session
			},
			want: indexedRow{SessionID: str("s_1"), Agent: str("claude-code"), Provider: str("anthropic"),
				Model: str("claude-opus-4-6"), Score: 5},
		},
		{
			name: "model of the linked tool call wins over the session model",
			mutate: func(ev *event.Event) {
				ev.Session = session
				ev.Intent = &event.Intent{Tool: "Bash", ToolUseID: "toolu_1", Model: "claude-sonnet-4-5"}
			},
			want: indexedRow{SessionID: str("s_1"), Agent: str("claude-code"), Provider: str("anthropic"),
				Model: str("claude-sonnet-4-5"), ToolUseID: str("toolu_1"), Score: 5},
		},
		{
			name: "file path, rules and level are stored",
			mutate: func(ev *event.Event) {
				ev.File = &event.File{Path: "/Users/dev/.aws/credentials", Class: event.PathSecret}
				ev.Rules = []string{"R01-secret-read", "R11-outside-workspace"}
				ev.Score, ev.Level = 67, event.LevelHigh
			},
			want: indexedRow{Path: str("/Users/dev/.aws/credentials"),
				Rules: str("R01-secret-read,R11-outside-workspace"), Level: 3, Score: 67},
		},
		{
			name: "remote host prefers the DNS name",
			mutate: func(ev *event.Event) {
				ev.Net = &event.Net{RemoteIP: remoteIP, DNSName: "webhook-relay.dev", TLSSNI: "sni.dev"}
			},
			want: indexedRow{RemoteHost: str("webhook-relay.dev"), Score: 5},
		},
		{
			name: "remote host falls back to the IP when no name is known",
			mutate: func(ev *event.Event) {
				ev.Net = &event.Net{RemoteIP: remoteIP}
			},
			want: indexedRow{RemoteHost: str(remoteIP), Score: 5},
		},
		{
			name: "remote host is the IP when only the client's server name is known",
			mutate: func(ev *event.Event) {
				ev.Net = &event.Net{RemoteIP: remoteIP, TLSSNI: "sni.dev"}
			},
			want: indexedRow{RemoteHost: str(remoteIP), Score: 5},
		},
	}
}

func (s *IndexSuite) TestInsertEventsMapsColumns() {
	for i, c := range columnCases() {
		s.Run(c.name, func() {
			ev := newEvent(fmt.Sprintf("01EVENT%02d", i))
			c.mutate(ev)
			s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: []Entry{{Event: ev, Segment: testSegment, Offset: 7}}, Heads: map[string]Head{"": {Hash: ev.Hash}}}))
			s.Equal(c.want, s.readRow(ev.ID))
		})
	}
}

func (s *IndexSuite) TestInsertEventsStoresEachRepeatedValueOnce() {
	session := &event.Session{ID: "s_repeat", Agent: event.Agent{Name: agentClaude}}
	for batch := range 2 {
		entries := make([]Entry, 3)
		for i := range entries {
			ev := newEvent(fmt.Sprintf("01REPEAT%d%d", batch, i))
			ev.Session = session
			entries[i] = Entry{Event: ev, Segment: testSegment, Offset: int64(i)}
		}
		s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: entries, Heads: map[string]Head{"": {Hash: "sha256:head"}}}))
	}
	s.Equal(3, s.count("strings"), "the session ID, the agent and the kind")
	s.Equal(1, s.count("segments"))
}

func (s *IndexSuite) TestInsertEventsRecordsTheChainHeadOfEachBatch() {
	s.Empty(s.head(), "no head before the first batch")
	for _, id := range []string{"01FIRST", "01SECOND"} {
		ev := newEvent(id)
		s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: []Entry{{Event: ev, Segment: testSegment}}, Heads: map[string]Head{"": {Hash: ev.Hash}}}))
		s.Equal(ev.Hash, s.head())
	}
}

func (s *IndexSuite) TestInsertEventsRollsBackTheWholeBatchAndItsHeadOnError() {
	first := newEvent("01FIRST")
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: []Entry{{Event: first, Segment: testSegment}}, Heads: map[string]Head{"": {Hash: first.Hash}}}))

	batch := []Entry{{Event: newEvent("01DUP"), Segment: testSegment}, {Event: newEvent("01DUP"), Segment: testSegment}}
	s.Require().Error(s.ix.Write(s.T().Context(), Batch{Events: batch, Heads: map[string]Head{"": {Hash: "sha256:dup"}}}))
	s.Equal(1, s.count("events"))
	s.Equal(first.Hash, s.head())
}

func (s *IndexSuite) TestUpsertSessionReplacesTheRunningSummary() {
	rec := &event.SessionRecord{ID: "s_1", Agent: event.Agent{Name: "codex-cli"}, Started: ts}
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Sessions: []SessionLine{{Record: rec, Segment: testSegment}}}))

	rec.Ended = ts.Add(time.Hour)
	rec.WorstScore = 44
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Sessions: []SessionLine{{Record: rec, Segment: testSegment}}}))

	var endedAt sql.NullInt64
	var worst int
	s.Require().NoError(s.ix.db.QueryRowContext(s.T().Context(),
		`SELECT ended_at, worst_score FROM sessions WHERE id = 's_1'`).Scan(&endedAt, &worst))
	s.Equal(1, s.count("sessions"))
	s.Equal(ts.Add(time.Hour).UnixNano(), endedAt.Int64)
	s.Equal(44, worst)
}

func (s *IndexSuite) TestReopenKeepsTheSchemaVersion() {
	s.Require().NoError(s.ix.Close())
	ix, err := Open(s.T().Context(), s.path)
	s.Require().NoError(err)
	s.ix = ix
}

func (s *IndexSuite) TestOpenRejectsAnotherSchemaVersion() {
	_, err := s.ix.db.ExecContext(s.T().Context(), `UPDATE meta SET value = '0' WHERE key = 'schema_version'`)
	s.Require().NoError(err)
	s.Require().NoError(s.ix.Close())

	_, err = Open(s.T().Context(), s.path)
	s.Require().ErrorIs(err, ErrSchemaVersion)

	ix, err := Open(s.T().Context(), filepath.Join(s.T().TempDir(), "fresh.db"))
	s.Require().NoError(err)
	s.ix = ix
}

func (s *IndexSuite) TestOpenReadOnlyReadsTheHeadAndRefusesWrites() {
	ev := newEvent("01FIRST")
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: []Entry{{Event: ev, Segment: testSegment}}, Heads: map[string]Head{"": {Hash: ev.Hash}}}))

	ro, err := OpenReadOnly(s.T().Context(), s.path)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(ro.Close()) }()
	head, err := ro.Head(s.T().Context(), "")
	s.Require().NoError(err)
	s.Equal(ev.Hash, head.Hash)
	second := newEvent("01SECOND")
	s.Require().Error(ro.Write(s.T().Context(), Batch{Events: []Entry{{Event: second, Segment: testSegment}}, Heads: map[string]Head{"": {Hash: second.Hash}}}))
}

func (s *IndexSuite) TestOpenReadOnlyDoesNotCreateAMissingIndex() {
	missing := filepath.Join(s.T().TempDir(), "missing.db")
	_, err := OpenReadOnly(s.T().Context(), missing)
	s.Require().Error(err)
	s.NoFileExists(missing)
}

func (s *IndexSuite) head() string {
	head, err := s.ix.Head(s.T().Context(), "")
	s.Require().NoError(err)
	return head.Hash
}

func (s *IndexSuite) column(query string) []string {
	rows, err := s.ix.db.QueryContext(s.T().Context(), query)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(rows.Close()) }()
	var out []string
	for rows.Next() {
		var v string
		s.Require().NoError(rows.Scan(&v))
		out = append(out, v)
	}
	s.Require().NoError(rows.Err())
	return out
}

func (s *IndexSuite) count(table string) int {
	var n int
	s.Require().NoError(s.ix.db.QueryRowContext(s.T().Context(), "SELECT COUNT(*) FROM "+table).Scan(&n))
	return n
}

func (s *IndexSuite) readRow(id string) indexedRow {
	var r indexedRow
	err := s.ix.db.QueryRowContext(s.T().Context(), `SELECT `+valueOf("session_id")+`, `+valueOf("agent")+`,
		`+valueOf("provider")+`, `+valueOf("model")+`, path, remote_host, tool_use_id, rules, level, score
		FROM events WHERE id = ?`, id).Scan(
		&r.SessionID, &r.Agent, &r.Provider, &r.Model, &r.Path, &r.RemoteHost, &r.ToolUseID, &r.Rules,
		&r.Level, &r.Score)
	s.Require().NoError(err)
	return r
}
