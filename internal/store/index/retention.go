package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

const (
	retentionKey       = "retention"
	retentionBySizeKey = "retention_by_size"
)

// SetRetention records rec as the latest retention. When the size cap caused it, it is also kept
// as the latest size-cap retention, which later retentions by age do not replace, so the UI can
// keep saying that the history is shorter than the retention period.
func (ix *Index) SetRetention(ctx context.Context, rec *event.RetentionRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode retention record: %w", err)
	}
	return ix.inTx(ctx, func(tx *sql.Tx) error {
		if err := setMeta(ctx, tx, retentionKey, string(raw)); err != nil {
			return fmt.Errorf("record retention: %w", err)
		}
		if rec.BySize {
			if err := setMeta(ctx, tx, retentionBySizeKey, string(raw)); err != nil {
				return fmt.Errorf("record size-cap retention: %w", err)
			}
		}
		return nil
	})
}

// Retention returns the latest retention record, and the latest one the size cap caused. Each is
// nil when there has been none.
func (ix *Index) Retention(ctx context.Context) (latest, bySize *event.RetentionRecord, err error) {
	recs := [2]*event.RetentionRecord{}
	for i, key := range []string{retentionKey, retentionBySizeKey} {
		rec, ok, err := ix.retentionRecord(ctx, key)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			recs[i] = &rec
		}
	}
	return recs[0], recs[1], nil
}

// Forget deletes, in one transaction, the rows of the events in segments, and the sessions that
// ended before endedBefore. Retention calls it before it removes those segments.
func (ix *Index) Forget(ctx context.Context, segments []string, endedBefore time.Time) error {
	return ix.inTx(ctx, func(tx *sql.Tx) error {
		if len(segments) > 0 {
			args := make([]any, len(segments))
			for i, name := range segments {
				args[i] = name
			}
			var q strings.Builder
			q.WriteString("DELETE FROM events WHERE segment IN (")
			q.WriteString(strings.TrimSuffix(strings.Repeat("?, ", len(segments)), ", "))
			q.WriteString(")")
			if _, err := tx.ExecContext(ctx, q.String(), args...); err != nil {
				return fmt.Errorf("forget events: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE ended_at < ?`, endedBefore.UnixNano()); err != nil {
			return fmt.Errorf("forget sessions: %w", err)
		}
		return nil
	})
}

func (ix *Index) retentionRecord(ctx context.Context, key string) (event.RetentionRecord, bool, error) {
	var raw string
	var rec event.RetentionRecord
	err := ix.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return rec, false, nil
	}
	if err != nil {
		return rec, false, fmt.Errorf("read %s: %w", key, err)
	}
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return rec, false, fmt.Errorf("decode %s: %w", key, err)
	}
	return rec, true, nil
}
