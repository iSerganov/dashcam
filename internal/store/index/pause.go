package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

// Pause is one pause in recording: the record that started it, and when and by what it ended.
type Pause struct {
	Start event.PauseRecord
	// End is zero, and EndedBy empty, while the pause lasts.
	End     time.Time
	EndedBy event.PausedBy
}

// insertPause adds the pause that p starts, or ends the latest pause that started at or before
// p's time, if it is still open. A resume with no pause before it, as when retention removed the
// pause's segment, changes nothing, which is what a rebuild from the kept segments finds too.
func insertPause(ctx context.Context, tx *sql.Tx, p PauseLine) error {
	rec := p.Record
	switch rec.Action {
	case event.PauseStart:
		raw, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("encode pause record: %w", err)
		}
		id, err := segmentID(ctx, tx, p.Segment)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO pauses (hash, segment, started_at, record)
			VALUES (?, ?, ?, ?)`, rec.Hash, id, rec.Time.UnixNano(), string(raw)); err != nil {
			return fmt.Errorf("record pause: %w", err)
		}
	case event.PauseEnd:
		if _, err := tx.ExecContext(ctx, `UPDATE pauses SET ended_at = ?, ended_by = ?
			WHERE rowid = (SELECT rowid FROM pauses WHERE started_at <= ? ORDER BY started_at DESC, rowid DESC LIMIT 1)
				AND ended_at IS NULL`, rec.Time.UnixNano(), string(rec.By), rec.Time.UnixNano()); err != nil {
			return fmt.Errorf("record resume: %w", err)
		}
	}
	return nil
}

const pauseColumns = `record, ended_at, ended_by FROM pauses`

// Pauses returns the pauses that overlap from through to, oldest first: those that started by to
// and had not ended before from.
func (ix *Index) Pauses(ctx context.Context, from, to time.Time) ([]Pause, error) {
	rows, err := ix.db.QueryContext(ctx, `SELECT `+pauseColumns+`
		WHERE started_at <= ? AND (ended_at IS NULL OR ended_at >= ?) ORDER BY started_at, rowid`,
		to.UnixNano(), from.UnixNano())
	if err != nil {
		return nil, fmt.Errorf("read pauses: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Pause
	for rows.Next() {
		p, err := scanPause(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read pauses: %w", err)
	}
	return out, nil
}

// OpenPause returns the latest pause when it has not ended, and false when it has or there is
// none. dashcamd starting with a pause open ends it, so a crash never leaves recording paused.
func (ix *Index) OpenPause(ctx context.Context) (Pause, bool, error) {
	p, err := scanPause(ix.db.QueryRowContext(ctx, `SELECT `+pauseColumns+` ORDER BY started_at DESC, rowid DESC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return Pause{}, false, nil
	}
	if err != nil {
		return Pause{}, false, err
	}
	return p, p.End.IsZero(), nil
}

func scanPause(row interface{ Scan(dest ...any) error }) (Pause, error) {
	var raw string
	var ended sql.NullInt64
	var by sql.NullString
	if err := row.Scan(&raw, &ended, &by); err != nil {
		return Pause{}, fmt.Errorf("read pause: %w", err)
	}
	p := Pause{EndedBy: event.PausedBy(by.String)}
	if err := json.Unmarshal([]byte(raw), &p.Start); err != nil {
		return Pause{}, fmt.Errorf("decode pause: %w", err)
	}
	if ended.Valid {
		p.End = time.Unix(0, ended.Int64).UTC()
	}
	return p, nil
}
