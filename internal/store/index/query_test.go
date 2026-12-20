package index

import (
	"fmt"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

const (
	agentClaude    = "claude-code"
	agentCodex     = "codex-cli"
	providerOpenAI = "openai"
	sessionClaude  = "s_claude"
	providerClaude = "anthropic"
	modelCodex     = "gpt-5.1-codex"
	modelClaude    = "claude-opus-4-6"
	kindNet        = "net.*"
)

func queryFixture() []*event.Event {
	claude := &event.Session{ID: sessionClaude, Agent: event.Agent{Name: agentClaude},
		Model: &event.Model{Provider: providerClaude, Name: modelClaude}}
	codex := &event.Session{ID: "s_codex", Agent: event.Agent{Name: agentCodex},
		Model: &event.Model{Provider: providerOpenAI, Name: modelCodex}}
	explained := &event.Intent{Tool: "Bash", ToolUseID: "toolu_1"}
	at := ts.Add
	return []*event.Event{
		{ID: "e1", Time: at(0), Session: claude, Kind: event.KindFileRead, Score: 45, Intent: explained,
			File: &event.File{Path: "/Users/dev/.aws/credentials", Class: event.PathSecret}},
		{ID: "e2", Time: at(time.Second), Session: claude, Kind: event.KindNetSend, Score: 85,
			Net: &event.Net{Proto: "tcp", RemoteIP: "198.51.100.7", RemotePort: 443, DNSName: "api.example.com"}},
		{ID: "e3", Time: at(2 * time.Second), Session: codex, Kind: event.KindFileWrite, Score: 65, Intent: explained,
			File: &event.File{Path: "/Users/dev/work/app/main.go", Class: event.PathWorkspace}},
		{ID: "e4", Time: at(2 * time.Second), Session: codex, Kind: event.KindProcExec, Score: 65},
		{ID: "e5", Time: at(3 * time.Hour), Session: codex, Kind: event.KindNetConnect, Score: 25, Intent: explained,
			Net: &event.Net{Proto: "tcp", RemoteIP: "198.51.100.9", RemotePort: 443}},
	}
}

func (s *IndexSuite) insertFixture() {
	evs := queryFixture()
	entries := make([]Entry, len(evs))
	for i, ev := range evs {
		ev.RecordType, ev.Level, ev.Hash = event.RecordTypeEvent, event.LevelOf(ev.Score), "sha256:"+ev.ID
		entries[i] = Entry{Event: ev, Segment: testSegment, Offset: int64(i) * 100}
	}
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: entries, Heads: map[string]Head{"": {Hash: evs[len(evs)-1].Hash}}}))
}

func (s *IndexSuite) TestQuerySelectsAndOrdersEvents() {
	cases := []struct {
		name string
		q    Query
		want []string
	}{
		{"no filter returns every event, newest first, later insert first on equal times", Query{}, ids("e5", "e4", "e3", "e2", "e1")},
		{"ascending returns oldest first", Query{Ascending: true}, ids("e1", "e2", "e3", "e4", "e5")},
		{"since is inclusive and until exclusive", Query{Since: ts.Add(time.Second), Until: ts.Add(3 * time.Hour)}, ids("e4", "e3", "e2")},
		{"session", Query{Session: sessionClaude}, ids("e2", "e1")},
		{"agent", Query{Agent: agentCodex}, ids("e5", "e4", "e3")},
		{"provider and model glob", Query{Provider: providerOpenAI, Model: "gpt-5*"}, ids("e5", "e4", "e3")},
		{"kind glob", Query{Kind: kindNet}, ids("e5", "e2")},
		{"path glob", Query{Path: "/Users/dev/.aws/*"}, ids("e1")},
		{"host glob matches the DNS name", Query{Host: "*.example.com"}, ids("e2")},
		{"host glob matches the address of a flow with no name", Query{Host: "198.51.100.*"}, ids("e5")},
		{"minimum level", Query{MinLevel: event.LevelHigh}, ids("e4", "e3", "e2")},
		{"unexplained keeps events with no tool call", Query{Unexplained: true}, ids("e4", "e2")},
		{"sort by level puts the worst first, later insert first on equal level, score and time", Query{Sort: SortLevel},
			ids("e2", "e4", "e3", "e1", "e5")},
		{"sort by level ascending puts the least severe first", Query{Sort: SortLevel, Ascending: true},
			ids("e5", "e1", "e3", "e4", "e2")},
		{"limit returns the first page", Query{Limit: 2}, ids("e5", "e4")},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.insertFixture()
			s.Equal(c.want, s.queryIDs(c.q))
		})
	}
}

func (s *IndexSuite) TestQueryPagesNeverRepeatOrSkipARow() {
	from, to := ts.Add(2*time.Second), ts.Add(3*time.Hour)
	cases := []struct {
		name string
		q    Query
	}{
		{"newest first", Query{}},
		{"oldest first", Query{Ascending: true}},
		{"worst first", Query{Sort: SortLevel}},
		{"least severe first", Query{Sort: SortLevel, Ascending: true}},
		{"newest first within a time range", Query{Since: from, Until: to}},
		{"oldest first within a time range", Query{Since: from, Until: to, Ascending: true}},
		{"worst first within a time range", Query{Since: from, Until: to, Sort: SortLevel}},
		{"least severe first within a time range", Query{Since: from, Until: to, Sort: SortLevel, Ascending: true}},
		{"oldest first above a level", Query{MinLevel: event.LevelMedium, Ascending: true}},
		{"worst first above a level", Query{MinLevel: event.LevelMedium, Sort: SortLevel}},
		{"least severe first above a level", Query{MinLevel: event.LevelMedium, Sort: SortLevel, Ascending: true}},
	}
	for _, c := range cases {
		q := c.q
		s.Run(c.name, func() {
			s.insertFixture()
			all := s.queryIDs(q)

			var paged []string
			q.Limit = 1
			for range len(all) + 1 {
				rows, err := s.ix.Query(s.T().Context(), q)
				s.Require().NoError(err)
				if len(rows) == 0 {
					break
				}
				for _, r := range rows {
					paged = append(paged, r.ID)
				}
				q.After = &rows[len(rows)-1]
			}
			s.Equal(all, paged)
		})
	}
}

func (s *IndexSuite) TestQueryRowsLocateTheRecord() {
	s.insertFixture()
	rows, err := s.ix.Query(s.T().Context(), Query{Session: sessionClaude, Ascending: true})
	s.Require().NoError(err)
	s.Require().Len(rows, 2)
	s.Equal(Row{ID: "e1", Time: ts, Level: event.LevelMedium, Score: 45, Segment: testSegment, Offset: 0, rowid: rows[0].rowid}, rows[0])
	s.Equal(int64(100), rows[1].Offset)
}

func (s *IndexSuite) TestQueryWithoutALimitReturnsOnePage() {
	entries := make([]Entry, DefaultLimit+1)
	for i := range entries {
		entries[i] = Entry{Event: newEvent(fmt.Sprintf("01EVENT%03d", i)), Segment: testSegment}
	}
	s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Events: entries, Heads: map[string]Head{"": {Hash: entries[len(entries)-1].Event.Hash}}}))
	s.Len(s.queryIDs(Query{}), DefaultLimit)
}

func (s *IndexSuite) TestHostsListsEachReachedHostOnce() {
	cases := []struct {
		name  string
		limit int
		want  int
	}{
		{"every host", 10, 2},
		{"no more than the limit", 1, 1},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.insertFixture()
			hosts, err := s.ix.Hosts(s.T().Context(), c.limit)
			s.Require().NoError(err)
			s.Len(hosts, c.want)
			s.Subset([]string{"api.example.com", "198.51.100.9"}, hosts)
		})
	}
}

func (s *IndexSuite) TestLatestSession() {
	cases := []struct {
		name    string
		started []time.Duration
		want    string
		wantErr error
	}{
		{name: "no session recorded", wantErr: ErrNoSessions},
		{name: "the session that started last wins over the one written last", started: []time.Duration{0, -time.Hour}, want: "s_first"},
		{name: "of equal starts the session written last wins", started: []time.Duration{0, 0}, want: "s_second"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			for i, d := range c.started {
				id := []string{"s_first", "s_second"}[i]
				rec := &event.SessionRecord{ID: id, Agent: event.Agent{Name: agentClaude}, Started: ts.Add(d)}
				s.Require().NoError(s.ix.Write(s.T().Context(), Batch{Sessions: []SessionLine{{Record: rec, Segment: testSegment}}}))
			}
			latest, err := s.ix.LatestSession(s.T().Context())
			s.Require().ErrorIs(err, c.wantErr)
			s.Equal(c.want, latest)
		})
	}
}

func (s *IndexSuite) TestInsertedReturnsTheRowsInARowidRangeInInsertOrder() {
	cases := []struct {
		name           string
		q              Query
		after, through int64
		want           []string
	}{
		{name: "the rows after one and through another", after: 2, through: 4, want: ids("e3", "e4")},
		{name: "the filters apply, and order and paging do not", q: Query{Kind: kindNet, Sort: SortLevel, Limit: 1}, through: 5, want: ids("e2", "e5")},
		{name: "nothing after the last row", after: 5, through: 5, want: nil},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.insertFixture()
			last, err := s.ix.MaxRowid(s.T().Context())
			s.Require().NoError(err)
			s.Equal(int64(5), last)
			rows, err := s.ix.Inserted(s.T().Context(), c.q, c.after, c.through)
			s.Require().NoError(err)
			var got []string
			for _, r := range rows {
				got = append(got, r.ID)
			}
			s.Equal(c.want, got)
		})
	}
}

func (s *IndexSuite) queryIDs(q Query) []string {
	rows, err := s.ix.Query(s.T().Context(), q)
	s.Require().NoError(err)
	got := make([]string, len(rows))
	for i, r := range rows {
		got[i] = r.ID
	}
	return got
}

func ids(v ...string) []string { return v }
