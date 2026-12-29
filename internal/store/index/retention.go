package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/iSerganov/dashcam/internal/event"
)

// insertRetention records the retention record r, then forgets the rows of the lines in the
// segments it removed: those of its chain through r.Record.Through.
func insertRetention(ctx context.Context, tx *sql.Tx, r RetentionLine) error {
	raw, err := json.Marshal(r.Record)
	if err != nil {
		return fmt.Errorf("encode retention record: %w", err)
	}
	id, err := segmentID(ctx, tx, r.Segment)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO retentions (hash, segment, at, by_size, record)
		VALUES (?, ?, ?, ?, ?)`, r.Record.Hash, id, r.Record.Time.UnixNano(), r.Record.BySize, string(raw)); err != nil {
		return fmt.Errorf("record retention: %w", err)
	}
	return forget(ctx, tx, SegmentName(ChainOf(r.Segment), r.Record.Through))
}

// Retention returns the latest retention record, nil when the segments hold none, and the latest
// record the size cap caused in each chain, oldest first. Later retentions by age do not replace
// a chain's size cut, so the UI can keep saying that the chain's history is shorter than its
// period. Both come from one query, so they are read from the same state of the index. Latest is
// by the record's time, so a rebuild, which reads the chains one after the other, finds the same.
// One retention writes its records, which share a time, lowest level first, as a rebuild reads
// them, and the last written wins.
func (ix *Index) Retention(ctx context.Context) (latest *event.RetentionRecord, cuts []event.RetentionRecord, err error) {
	rows, err := ix.db.QueryContext(ctx, `WITH cuts AS (
			SELECT retentions.rowid AS id, row_number() OVER (
				PARTITION BY segments.chain ORDER BY retentions.at DESC, retentions.rowid DESC) AS n
			FROM retentions JOIN segments ON segments.id = retentions.segment WHERE retentions.by_size)
		SELECT by_size, record FROM retentions
		WHERE rowid = (SELECT rowid FROM retentions ORDER BY at DESC, rowid DESC LIMIT 1)
			OR rowid IN (SELECT id FROM cuts WHERE n = 1)
		ORDER BY at, rowid`)
	if err != nil {
		return nil, nil, fmt.Errorf("read retentions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var capped bool
		var raw string
		if err := rows.Scan(&capped, &raw); err != nil {
			return nil, nil, fmt.Errorf("read retention: %w", err)
		}
		rec := &event.RetentionRecord{}
		if err := json.Unmarshal([]byte(raw), rec); err != nil {
			return nil, nil, fmt.Errorf("decode retention: %w", err)
		}
		// The rows come oldest first, and the latest of all is the last.
		latest = rec
		if capped {
			cuts = append(cuts, *rec)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read retentions: %w", err)
	}
	return latest, cuts, nil
}

// RetentionOf returns the latest retention record of chain, and false when chain holds none.
func (ix *Index) RetentionOf(ctx context.Context, chain string) (event.RetentionRecord, bool, error) {
	var raw string
	err := ix.db.QueryRowContext(ctx, `SELECT record FROM retentions
		WHERE segment IN (SELECT id FROM segments WHERE chain = ?) ORDER BY rowid DESC LIMIT 1`, chain).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return event.RetentionRecord{}, false, nil
	}
	if err != nil {
		return event.RetentionRecord{}, false, fmt.Errorf("read retention of chain %q: %w", chain, err)
	}
	var rec event.RetentionRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return event.RetentionRecord{}, false, fmt.Errorf("decode retention: %w", err)
	}
	return rec, true, nil
}

// forget deletes the rows of the events, sessions, retention records and pauses whose lines are
// in segment through, named as SegmentName names it, or in a segment of the same chain before it.
// A session's line is its latest summary. A pause's line is the resume that ended it, or its start
// when it was ended by the next pause starting. A pause that is open, or whose resume is kept,
// stays with only the time and hash of its start, which is what a rebuild finds in its resume.
func forget(ctx context.Context, tx *sql.Tx, through string) error {
	const gone = `(SELECT id FROM segments WHERE chain = ?1 AND name <= ?2)`
	var indexed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS `+gone, ChainOf(through), through).Scan(&indexed); err != nil {
		return fmt.Errorf("find the segments through %s: %w", through, err)
	}
	if !indexed {
		return nil
	}
	for _, q := range []string{
		`DELETE FROM events WHERE segment IN ` + gone,
		`DELETE FROM sessions WHERE segment IN ` + gone,
		`DELETE FROM retentions WHERE segment IN ` + gone,
		`DELETE FROM pauses WHERE ended_segment IN ` + gone +
			` OR (ended_at IS NOT NULL AND ended_segment IS NULL AND segment IN ` + gone + `)`,
		`UPDATE pauses SET segment = NULL, record = NULL WHERE segment IN ` + gone,
		`DELETE FROM segments WHERE id IN ` + gone,
	} {
		if _, err := tx.ExecContext(ctx, q, ChainOf(through), through); err != nil {
			return fmt.Errorf("forget the rows through %s: %w", through, err)
		}
	}
	return nil
}

// SegmentSizes returns about how many bytes of the index each segment's events take, by the
// segment's name as SegmentName gives it: the index's size, shared out by number of events.
func (ix *Index) SegmentSizes(ctx context.Context) (map[string]int64, error) {
	size, err := ix.Size(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := ix.db.QueryContext(ctx, `SELECT segments.name, count(*) FROM events
		JOIN segments ON segments.id = events.segment GROUP BY events.segment`)
	if err != nil {
		return nil, fmt.Errorf("count the events of each segment: %w", err)
	}
	defer func() { _ = rows.Close() }()
	sizes := map[string]int64{}
	var total int64
	for rows.Next() {
		var name string
		var events int64
		if err := rows.Scan(&name, &events); err != nil {
			return nil, fmt.Errorf("read the events of a segment: %w", err)
		}
		sizes[name] = events
		total += events
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count the events of each segment: %w", err)
	}
	for name, events := range sizes {
		sizes[name] = int64(float64(size) * float64(events) / float64(total))
	}
	return sizes, nil
}

// Size returns how many bytes the index's pages in use take. It leaves out the free pages that
// deleted rows leave, which later rows reuse but SQLite does not give back to the disk.
func (ix *Index) Size(ctx context.Context) (int64, error) {
	var size int64
	err := ix.db.QueryRowContext(ctx, `SELECT (p.page_count - f.freelist_count) * s.page_size
		FROM pragma_page_count() AS p, pragma_freelist_count() AS f, pragma_page_size() AS s`).Scan(&size)
	if err != nil {
		return 0, fmt.Errorf("size of index: %w", err)
	}
	return size, nil
}
