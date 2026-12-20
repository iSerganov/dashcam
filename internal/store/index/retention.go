package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/iSerganov/dashcam/internal/event"
)

// SetRetention records rec, whose line is in segment. Recording the same record again changes
// nothing, as when catching the index up reads it a second time.
func (ix *Index) SetRetention(ctx context.Context, rec *event.RetentionRecord, segment string) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode retention record: %w", err)
	}
	return ix.inTx(ctx, func(tx *sql.Tx) error {
		id, err := segmentID(ctx, tx, segment)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO retentions (hash, segment, by_size, record)
			VALUES (?, ?, ?, ?)`, rec.Hash, id, rec.BySize, string(raw)); err != nil {
			return fmt.Errorf("record retention: %w", err)
		}
		return nil
	})
}

// Retention returns the latest retention record, and the latest one the size cap caused, which
// later retentions by age do not replace, so the UI can keep saying that the history is shorter
// than the retention period. Each is nil when the segments hold none. Both come from one query,
// so they are read from the same state of the index.
func (ix *Index) Retention(ctx context.Context) (latest, bySize *event.RetentionRecord, err error) {
	rows, err := ix.db.QueryContext(ctx, `SELECT by_size, record FROM retentions WHERE rowid IN (
		(SELECT max(rowid) FROM retentions), (SELECT max(rowid) FROM retentions WHERE by_size))
		ORDER BY rowid`)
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
		latest = rec
		if capped {
			bySize = rec
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read retentions: %w", err)
	}
	return latest, bySize, nil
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

// Forget deletes, in one transaction, the rows of the events, sessions and retention records
// whose lines are in segment through, named as SegmentName names it, or in a segment of the same
// chain before it. A session's line is its latest summary. Retention calls it before it removes
// those segments, and the index then holds what a rebuild from the kept segments would.
func (ix *Index) Forget(ctx context.Context, through string) error {
	const gone = `(SELECT id FROM segments WHERE chain = ? AND name <= ?)`
	return ix.inTx(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM events WHERE segment IN ` + gone,
			`DELETE FROM sessions WHERE segment IN ` + gone,
			`DELETE FROM retentions WHERE segment IN ` + gone,
			`DELETE FROM segments WHERE id IN ` + gone,
		} {
			if _, err := tx.ExecContext(ctx, q, ChainOf(through), through); err != nil {
				return fmt.Errorf("forget the rows through %s: %w", through, err)
			}
		}
		return nil
	})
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
