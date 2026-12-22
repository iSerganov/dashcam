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
	// Start holds only the time and hash of the record that started the pause once retention has
	// removed that record, as the resume names them.
	Start event.PauseRecord
	// End is zero, and EndedBy empty, while the pause lasts.
	End     time.Time
	EndedBy event.PausedBy
}

// insertPause adds the pause that p starts, or ends the pause that p names. Reading either record
// a second time, as catching the index up does, changes nothing.
func insertPause(ctx context.Context, tx *sql.Tx, p PauseLine) error {
	id, err := segmentID(ctx, tx, p.Segment)
	if err != nil {
		return err
	}
	switch p.Record.Action {
	case event.PauseStart:
		return startPause(ctx, tx, p.Record, id)
	case event.PauseEnd:
		return endPause(ctx, tx, p.Record, id)
	}
	return nil
}

// startPause adds the pause that rec starts in segment, and ends any pause still open where it
// starts, by what started it. Only one pause is then ever open, even when dashcamd retried a write
// and the segments hold the same pause twice.
func startPause(ctx context.Context, tx *sql.Tx, rec *event.PauseRecord, segment int64) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode pause record: %w", err)
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO pauses (hash, segment, started_at, record)
		VALUES (?, ?, ?, ?)`, rec.Hash, segment, rec.Time.UnixNano(), string(raw))
	if err != nil {
		return fmt.Errorf("record pause: %w", err)
	}
	added, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("record pause: %w", err)
	}
	if added == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE pauses SET ended_at = ?, ended_by = ?
		WHERE ended_at IS NULL AND hash != ?`, rec.Time.UnixNano(), string(rec.By), rec.Hash); err != nil {
		return fmt.Errorf("end the pause before %s: %w", rec.Hash, err)
	}
	return nil
}

// endPause ends the pause that rec names, if it is open. When retention removed the record that
// started it, endPause adds the pause from the time and hash rec names, as a rebuild from the
// kept segments does.
func endPause(ctx context.Context, tx *sql.Tx, rec *event.PauseRecord, segment int64) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO pauses (hash, started_at, ended_at, ended_by, ended_segment)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (hash) DO UPDATE SET
			ended_at = excluded.ended_at, ended_by = excluded.ended_by, ended_segment = excluded.ended_segment
		WHERE ended_at IS NULL`,
		rec.Paused, rec.Since.UnixNano(), rec.Time.UnixNano(), string(rec.By), segment); err != nil {
		return fmt.Errorf("record resume: %w", err)
	}
	return nil
}

const pauseColumns = `hash, started_at, record, ended_at, ended_by FROM pauses`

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

// OpenPause returns the pause that has not ended, and false when there is none. dashcamd starting
// with a pause open ends it, so a crash never leaves recording paused.
func (ix *Index) OpenPause(ctx context.Context) (Pause, bool, error) {
	p, err := scanPause(ix.db.QueryRowContext(ctx, `SELECT `+pauseColumns+` WHERE ended_at IS NULL`))
	if errors.Is(err, sql.ErrNoRows) {
		return Pause{}, false, nil
	}
	if err != nil {
		return Pause{}, false, err
	}
	return p, true, nil
}

func scanPause(row interface{ Scan(dest ...any) error }) (Pause, error) {
	var hash string
	var started int64
	var raw, by sql.NullString
	var ended sql.NullInt64
	if err := row.Scan(&hash, &started, &raw, &ended, &by); err != nil {
		return Pause{}, fmt.Errorf("read pause: %w", err)
	}
	p := Pause{EndedBy: event.PausedBy(by.String)}
	if ended.Valid {
		p.End = time.Unix(0, ended.Int64).UTC()
	}
	if !raw.Valid {
		p.Start = event.PauseRecord{RecordType: event.RecordTypePause, Time: time.Unix(0, started).UTC(), Action: event.PauseStart, Hash: hash}
		return p, nil
	}
	if err := json.Unmarshal([]byte(raw.String), &p.Start); err != nil {
		return Pause{}, fmt.Errorf("decode pause: %w", err)
	}
	return p, nil
}
