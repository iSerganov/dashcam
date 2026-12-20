// Package index keeps the SQLite index over the NDJSON segments: one row per event pointing at
// the segment and byte offset of its full record, and one row per agent session.
// The segments stay the record of truth; the index can always be rebuilt from them.
package index

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/event"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

// SchemaVersion is the index layout this package reads and writes.
const SchemaVersion = 6

// headKey is the meta key of a chain's head: chain_head for the main chain, chain_head:<chain>
// for another.
func headKey(chain string) string {
	if chain == "" {
		return "chain_head"
	}
	return "chain_head:" + chain
}

// SegmentName returns how the index names segment name of chain: the main chain's segments by
// their own name, another chain's under its folder, as "info/events-…".
func SegmentName(chain, name string) string {
	if chain == "" {
		return name
	}
	return chain + "/" + name
}

// ChainOf returns the chain of a segment named by SegmentName.
func ChainOf(segment string) string {
	chain, _, found := strings.Cut(segment, "/")
	if !found {
		return ""
	}
	return chain
}

// ErrSchemaVersion is returned when an index file was written with a different schema version.
var ErrSchemaVersion = errors.New("index schema version mismatch")

//go:embed schema.sql
var schemaSQL string

// Index is a writable handle on one index file. Only dashcamd writes the index.
type Index struct {
	db        *sql.DB
	immutable bool
}

// Entry is one event and the location of its full record in the segments. Segment is named as
// SegmentName names it.
type Entry struct {
	Event   *event.Event
	Segment string
	Offset  int64
}

// Open opens or creates the index at path in WAL mode, so readers never block the writer.
func Open(ctx context.Context, path string) (*Index, error) {
	// journal_size_limit cuts the WAL back to 64 MiB after a checkpoint, so one large retention
	// does not leave it large for as long as dashcamd runs.
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)" +
		"&_pragma=busy_timeout(5000)&_pragma=journal_size_limit(67108864)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open index %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)

	if err := migrate(ctx, db); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return &Index{db: db}, nil
}

// OpenReadOnly opens an existing index for reading. It never creates or changes a file, so
// dashcam can read the index that dashcamd writes, also without write access to its folder.
func OpenReadOnly(ctx context.Context, path string) (*Index, error) {
	dsn := "file:" + path + "?mode=ro&_pragma=busy_timeout(5000)"
	// A reader of a WAL database must create the -shm file, which needs a writable folder.
	// SQLite removes -wal and -shm when the last writer closes, so no -wal file means no writer:
	// the file cannot change while it is read, and immutable reads it with no -shm at all.
	_, err := os.Stat(path + "-wal")
	immutable := errors.Is(err, fs.ErrNotExist)
	if immutable {
		dsn += "&immutable=1"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open index %s: %w", path, err)
	}
	if err := checkVersion(ctx, db); err != nil {
		return nil, errors.Join(fmt.Errorf("open index %s: %w", path, err), db.Close())
	}
	return &Index{db: db, immutable: immutable}, nil
}

// Immutable reports whether the index was opened read-only with no writer running. Such a handle
// never sees rows written later: reopen it to read them.
func (ix *Index) Immutable() bool {
	return ix.immutable
}

func migrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("create schema: %w", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT OR IGNORE INTO meta (key, value) VALUES ('schema_version', ?)`,
		strconv.Itoa(SchemaVersion)); err != nil {
		return fmt.Errorf("record schema version: %w", err)
	}
	return checkVersion(ctx, db)
}

func checkVersion(ctx context.Context, db *sql.DB) error {
	var stored string
	if err := db.QueryRowContext(ctx,
		`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&stored); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if stored != strconv.Itoa(SchemaVersion) {
		return fmt.Errorf("%w: file has %s, want %d", ErrSchemaVersion, stored, SchemaVersion)
	}
	return nil
}

// Close closes the index.
func (ix *Index) Close() error {
	return ix.db.Close()
}

// InsertEvents adds entries, all of chain, in one transaction, which is how dashcamd batches its
// writes. In the same transaction it records head, the hash of the last record the batch wrote to
// chain, as the head that verifying chain ends at.
func (ix *Index) InsertEvents(ctx context.Context, chain string, entries []Entry, head string) error {
	return ix.inTx(ctx, func(tx *sql.Tx) error {
		fields := make([]eventFields, len(entries))
		for i, e := range entries {
			fields[i] = fieldsOf(e.Event)
		}
		refs, err := storeRefs(ctx, tx, entries, fields)
		if err != nil {
			return err
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO events
			(id, ts, session_id, agent, provider, model, kind, level, score,
			 path, remote_host, tool_use_id, rules, count, segment, offset)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("prepare event insert: %w", err)
		}
		defer func() { _ = stmt.Close() }()

		for i, e := range entries {
			if _, err := stmt.ExecContext(ctx, eventRow(e, fields[i], refs)...); err != nil {
				return fmt.Errorf("insert event %s: %w", e.Event.ID, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, headKey(chain), head); err != nil {
			return fmt.Errorf("record chain head: %w", err)
		}
		return nil
	})
}

// Head returns the head of chain recorded by the last InsertEvents, or "" before the first one.
func (ix *Index) Head(ctx context.Context, chain string) (string, error) {
	var head string
	err := ix.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, headKey(chain)).Scan(&head)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read chain head: %w", err)
	}
	return head, nil
}

// UpsertSession writes a session summary, replacing any earlier summary of the same session.
// segment is the segment that holds the summary's line, so Forget removes the session when
// retention removes that segment, as a rebuild would no longer find it.
func (ix *Index) UpsertSession(ctx context.Context, rec *event.SessionRecord, segment string) error {
	models, err := json.Marshal(rec.Models)
	if err != nil {
		return fmt.Errorf("encode models of session %s: %w", rec.ID, err)
	}
	counts, err := json.Marshal(rec.Events)
	if err != nil {
		return fmt.Errorf("encode counts of session %s: %w", rec.ID, err)
	}
	net, err := json.Marshal(rec.Net)
	if err != nil {
		return fmt.Errorf("encode net totals of session %s: %w", rec.ID, err)
	}
	return ix.inTx(ctx, func(tx *sql.Tx) error {
		id, err := segmentID(ctx, tx, segment)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO sessions
			(id, agent, agent_version, agent_vendor, models, workspace,
			 started_at, ended_at, worst_score, counts, net, segment)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rec.ID, rec.Agent.Name, nullable(rec.Agent.Version), nullable(rec.Agent.Vendor),
			string(models), nullable(rec.Workspace), rec.Started.UnixNano(), nullableTime(rec.Ended),
			rec.WorstScore, string(counts), string(net), id)
		if err != nil {
			return fmt.Errorf("upsert session %s: %w", rec.ID, err)
		}
		return nil
	})
}

// segmentID returns the id of the segment named segment, adding it when the index does not hold
// it yet.
func segmentID(ctx context.Context, tx *sql.Tx, segment string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO segments (chain, name) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET name = excluded.name RETURNING id`, ChainOf(segment), segment).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("store segment %s: %w", segment, err)
	}
	return id, nil
}

func (ix *Index) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	if err := fn(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// eventFields are the text values of an event's row.
type eventFields struct {
	sessionID, agent, provider, model, kind, path, remoteHost, toolUseID string
}

func fieldsOf(ev *event.Event) eventFields {
	f := eventFields{kind: string(ev.Kind)}
	if s := ev.Session; s != nil {
		f.sessionID, f.agent = s.ID, s.Agent.Name
		if s.Model != nil {
			f.provider, f.model = s.Model.Provider, s.Model.Name
		}
	}
	if ev.Intent != nil {
		f.toolUseID = ev.Intent.ToolUseID
		if ev.Intent.Model != "" {
			f.model = ev.Intent.Model
		}
	}
	if ev.File != nil {
		f.path = ev.File.Path
	}
	if ev.Net != nil {
		f.remoteHost = ev.Net.Host()
	}
	return f
}

// refs maps the strings and segment names of a batch to their ids in the strings and segments
// tables.
type refs struct {
	strings, segments map[string]int64
}

// storeRefs adds the batch's strings and segment names that the index does not hold yet, and
// returns the ids of all of them. It runs in the batch's transaction, so a rolled back batch adds
// none.
func storeRefs(ctx context.Context, tx *sql.Tx, entries []Entry, fields []eventFields) (refs, error) {
	r := refs{strings: map[string]int64{}, segments: map[string]int64{}}
	for i, e := range entries {
		f := fields[i]
		r.strings[f.kind] = 0
		for _, v := range []string{f.sessionID, f.agent, f.provider, f.model} {
			if v != "" {
				r.strings[v] = 0
			}
		}
		r.segments[e.Segment] = 0
	}
	for v := range r.strings {
		var id int64
		err := tx.QueryRowContext(ctx, `INSERT INTO strings (value) VALUES (?)
			ON CONFLICT (value) DO UPDATE SET value = excluded.value RETURNING id`, v).Scan(&id)
		if err != nil {
			return refs{}, fmt.Errorf("store %q: %w", v, err)
		}
		r.strings[v] = id
	}
	for name := range r.segments {
		id, err := segmentID(ctx, tx, name)
		if err != nil {
			return refs{}, err
		}
		r.segments[name] = id
	}
	return r, nil
}

// stringRef returns the id of v, or NULL for an empty v.
func (r refs) stringRef(v string) any {
	if v == "" {
		return nil
	}
	return r.strings[v]
}

func eventRow(e Entry, f eventFields, r refs) []any {
	ev := e.Event
	return []any{
		ev.ID, ev.Time.UnixNano(), r.stringRef(f.sessionID), r.stringRef(f.agent), r.stringRef(f.provider),
		r.stringRef(f.model), r.strings[f.kind], int(ev.Level), ev.Score, nullable(f.path),
		nullable(f.remoteHost), nullable(f.toolUseID), nullable(strings.Join(ev.Rules, ",")),
		countOf(ev.Count), r.segments[e.Segment], e.Offset,
	}
}

// valueOf is the SQL for the string an events column refers to.
func valueOf(column string) string {
	return "(SELECT value FROM strings WHERE strings.id = events." + column + ")"
}

// countOf stores a count of 1, which events omit, as NULL.
func countOf(n int) any {
	if n > 1 {
		return n
	}
	return nil
}

// nullable stores an empty string as NULL, so "IS NULL" filters such as --unexplained work.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixNano()
}
