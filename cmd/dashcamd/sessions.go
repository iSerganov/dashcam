package main

import (
	"context"
	"errors"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

// endOpenSessions ends the sessions an earlier dashcamd left open. An agent that still runs gets a
// new session, so nothing else would end them, and every later pause would count as theirs. It reads
// the health file of the earlier dashcamd, so it runs before this one writes its own.
func (r *recorder) endOpenSessions(ctx context.Context, w *store.Writer) error {
	open, err := w.OpenSessions(ctx)
	if err != nil || len(open) == 0 {
		return err
	}
	last, err := health.Read(r.cfg.dataDir)
	if err != nil && !errors.Is(err, health.ErrNoFile) {
		r.logger.WarnContext(ctx, "reading when dashcamd last ran failed; open sessions end at their last record", "err", err)
	}
	batch := make([]chain.Record, len(open))
	for i, rec := range open {
		rec.Ended = lastSeen(rec, last)
		rec.DurationS = int64(rec.Ended.Sub(rec.Started).Seconds())
		batch[i] = rec
	}
	r.logger.InfoContext(ctx, "ended the sessions left open when dashcamd last stopped", "sessions", len(open))
	return r.write(ctx, w, batch)
}

// lastSeen returns when dashcamd last knew the open session rec to run: when the run that last
// reported did so, or the time of rec itself when an earlier run wrote it. That time is rec's start
// plus its duration, which is cut to whole seconds.
func lastSeen(rec *event.SessionRecord, last health.File) time.Time {
	written := rec.Started.Add(time.Duration(rec.DurationS) * time.Second)
	if written.Add(time.Second).Before(last.Started) || last.Written.Before(written) {
		return written
	}
	return last.Written
}
