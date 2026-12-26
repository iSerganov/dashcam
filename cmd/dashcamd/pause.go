package main

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net"
	"os"
	"path"
	"slices"
	"time"

	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/score"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

// controlSource is the source of the events dashcamd writes about requests on its control socket.
const controlSource = "dashcamd.control"

// maxPause is the longest pause for_seconds can ask for, the longest time.Duration holds.
const maxPause = int64(math.MaxInt64 / time.Second)

// What a Reply's Error says when dashcamd does not pause or resume.
const (
	replyBadLength     = "for_seconds is out of range"
	replyNoAnswer      = "dashcamd did not take the request in time"
	replyUnknown       = "dashcamd took the request but did not finish in time: check the status for whether recording is paused"
	replyAlreadyPaused = "recording is already paused"
	replyNotPaused     = "recording is not paused"
	replyNotWritten    = "the pause record could not be written"
	replyAgentTree     = "refused: the request comes from an agent session"
	replyUntrusted     = "refused: run it with sudo, or approve it in Dashcam.app"
	replyNotAuthorized = "refused: "
)

// pauseRequest is a request to pause or resume, on its way from the control socket's goroutine to
// the recorder's, which owns the tree and the writer.
type pauseRequest struct {
	action event.PauseAction
	// length is how long to pause, 0 until resumed.
	length time.Duration
	// peer has no lineage when it could not be read.
	peer control.Peer
	// approved is true when the request brought the user's approval; approvalErr is what was wrong
	// with the authorization it brought, nil when it brought none.
	approved    bool
	approvalErr error
	// gone reports whether the client can no longer be answered.
	gone  func() bool
	reply chan<- control.Reply
}

// askRecorder reads who asks and whether the user approved, which can take a while, then passes
// the request to the recorder's goroutine and waits for its reply.
func (r *recorder) askRecorder(ctx context.Context, action event.PauseAction, req control.Request, conn *net.UnixConn) control.Reply {
	if req.ForSeconds < 0 || req.ForSeconds > maxPause {
		return control.Reply{Error: replyBadLength}
	}
	reply := make(chan control.Reply, 1)
	p := &pauseRequest{
		action: action, length: time.Duration(req.ForSeconds) * time.Second,
		gone: func() bool { return ctx.Err() != nil }, reply: reply,
	}
	var err error
	if p.peer, err = r.readPeer(conn); err != nil {
		r.logger.WarnContext(ctx, "reading who asks to pause or resume failed", "err", err)
		p.peer = control.Peer{}
	}
	if len(req.Authorization) > 0 {
		p.approvalErr = r.checkForm(req.Authorization)
		p.approved = p.approvalErr == nil
	}
	select {
	case r.requests <- p:
	case <-ctx.Done():
		return control.Reply{Error: replyNoAnswer}
	}
	select {
	case answer := <-reply:
		return answer
	case <-ctx.Done():
		return control.Reply{Error: replyUnknown}
	}
}

func (r *recorder) checkForm(authorization []byte) error {
	var form control.Form
	if len(authorization) != len(form) {
		return fmt.Errorf("the authorization is %d bytes long, not %d", len(authorization), len(form))
	}
	copy(form[:], authorization)
	return r.approved(form)
}

// approval defines the right that approves a pause and returns the check of it. When the right
// cannot be defined the check refuses every form, since macOS would apply a weaker rule.
func (r *recorder) approval(ctx context.Context, define func() (bool, error)) func(control.Form) error {
	written, err := define()
	if err != nil {
		r.logger.WarnContext(ctx, "only sudo can pause recording, not Dashcam.app", "err", err)
		return func(control.Form) error { return err }
	}
	if written {
		r.logger.InfoContext(ctx, "defined the authorization right that approves a pause", "right", control.Right)
	}
	return control.Approved
}

// onRequest answers req: it pauses or resumes recording, or refuses to. A request from an agent's
// tree is also stored as an event of its session. It returns the batch still to write.
func (r *recorder) onRequest(ctx context.Context, w *store.Writer, batch []chain.Record, req *pauseRequest) ([]chain.Record, error) {
	if req.gone() {
		return batch, nil
	}
	verdict := r.verdict(req)
	switch verdict {
	case control.AcceptedApp:
		return r.pauseOrResume(ctx, w, batch, req, event.ByApp)
	case control.AcceptedCLI:
		return r.pauseOrResume(ctx, w, batch, req, event.ByCLI)
	case control.RefusedAgentTree:
		batch = append(batch, r.refusedEvent(req))
		req.reply <- control.Reply{Error: replyAgentTree}
	case control.RefusedNotAuthorized:
		req.reply <- control.Reply{Error: replyNotAuthorized + req.approvalErr.Error()}
	case control.RefusedUntrusted:
		req.reply <- control.Reply{Error: replyUntrusted}
	}
	r.refused[string(verdict)]++
	r.logger.WarnContext(ctx, "refused a request to pause or resume", "action", req.action, "reason", verdict, "uid", req.peer.UID)
	return batch, nil
}

func (r *recorder) verdict(req *pauseRequest) control.Verdict {
	inTree := func(pid int, start time.Time) bool {
		_, tracked := r.tree.Lookup(pid, start)
		return tracked
	}
	verdict := control.Decide(req.peer, req.approved, uint32(os.Geteuid()), inTree) //nolint:gosec // a UID fits in 32 bits
	if verdict == control.RefusedUntrusted && req.approvalErr != nil {
		return control.RefusedNotAuthorized
	}
	return verdict
}

// refusedEvent is the event of a request from inside an agent's tree, scored and counted in the
// session of the nearest process of the peer's lineage that the tree tracks.
func (r *recorder) refusedEvent(req *pauseRequest) *event.Event {
	asker := req.peer.Lineage[0]
	ev := &event.Event{
		RecordType: event.RecordTypeEvent, Time: r.now(), Source: controlSource, Kind: event.KindLoggerPause, Requested: req.action,
		Proc: event.Proc{PID: asker.PID, PPID: asker.PPID, Exe: asker.Exe, UID: int(req.peer.UID)},
	}
	var untracked []string
	for _, p := range req.peer.Lineage {
		if att, tracked := r.tree.Lookup(p.PID, p.Start); tracked {
			att.Lineage = slices.Concat(untracked, att.Lineage)
			r.stampSession(ev, att)
			break
		}
		untracked = append(untracked, fmt.Sprintf("%s %d", path.Base(cmp.Or(p.Exe, p.Name)), p.PID))
	}
	r.scorer.Score(ev)
	r.sessions.Observe(ev.Session.ID, ev)
	return ev
}

// pauseOrResume does what req asks, writes its record with batch, and answers once it is written.
// What was held when a pause starts happened before it, so it is written first.
func (r *recorder) pauseOrResume(
	ctx context.Context, w *store.Writer, batch []chain.Record, req *pauseRequest, by event.PausedBy,
) ([]chain.Record, error) {
	paused := r.paused.Load()
	pausing := req.action == event.PauseStart
	switch {
	case pausing && paused != nil:
		req.reply <- control.Reply{Error: replyAlreadyPaused}
		return batch, nil
	case !pausing && paused == nil:
		req.reply <- control.Reply{Error: replyNotPaused}
		return batch, nil
	}
	asker := req.peer.Lineage[0]
	rec := r.pauseRecord(req.action, by)
	rec.Requester = &event.Requester{UID: req.peer.UID, PID: asker.PID, Exe: asker.Exe}
	if pausing {
		batch = r.withDue(batch, true)
		if req.length > 0 {
			rec.Until = rec.Time.Add(req.length)
		}
	} else {
		rec.Paused, rec.Since = paused.Hash, paused.Time
	}
	if err := r.write(ctx, w, append(batch, rec)); err != nil {
		req.reply <- control.Reply{Error: replyNotWritten}
		return nil, err
	}
	if pausing {
		r.paused.Store(rec)
	} else {
		r.endPause(rec)
	}
	r.logger.InfoContext(ctx, "recording paused or resumed", "action", req.action, "by", by)
	r.health(ctx, false)
	req.reply <- control.Reply{Paused: pausedHealth(r.paused.Load())}
	return nil, nil
}

// pauseRecord returns a pause record for now. Its time has no monotonic reading, which stands
// still while the Mac sleeps, so a pause ends at the time of day it was set for.
func (r *recorder) pauseRecord(action event.PauseAction, by event.PausedBy) *event.PauseRecord {
	return &event.PauseRecord{RecordType: event.RecordTypePause, Time: r.now().Round(0).UTC(), Action: action, By: by}
}

// pauseSpan is the time from a pause's start up to its end.
type pauseSpan struct {
	start, end time.Time
}

// endPause turns recording on again as of the time of rec, the record that ends the pause.
func (r *recorder) endPause(rec *event.PauseRecord) {
	r.paused.Store(nil)
	r.lastPause = pauseSpan{start: rec.Since, end: rec.Time}
}

// endDuePause ends a pause whose time is over, and returns batch with the record that says so.
func (r *recorder) endDuePause(batch []chain.Record) []chain.Record {
	paused := r.paused.Load()
	if paused == nil || paused.Until.IsZero() || r.now().Before(paused.Until) {
		return batch
	}
	rec := r.pauseRecord(event.PauseEnd, event.ByTimer)
	rec.Paused, rec.Since = paused.Hash, paused.Time
	r.endPause(rec)
	return append(batch, rec)
}

// endOpenPause ends the pause an earlier dashcamd left open, so a restart never leaves recording
// off.
func (r *recorder) endOpenPause(ctx context.Context, w *store.Writer) error {
	open, found, err := w.OpenPause(ctx)
	if err != nil || !found {
		return err
	}
	rec := r.pauseRecord(event.PauseEnd, event.ByRestart)
	rec.Paused, rec.Since = open.Start.Hash, open.Start.Time
	r.logger.InfoContext(ctx, "ended the pause left open when dashcamd last stopped", "since", open.Start.Time)
	return r.write(ctx, w, []chain.Record{rec})
}

// leftOut reports whether a pause keeps ev out of the store: any event but one already scored as
// R10.
func (r *recorder) leftOut(ev *event.Event) bool {
	return r.whilePaused(ev.Time) && !slices.Contains(ev.Rules, score.LoggerTampering)
}

// whilePaused reports whether an event of time at happened during the pause now on or the last one.
// It goes by at, since the source delivers an event some time after it happened. A clock that reads
// earlier than the pause's start, or than the last one's end, was set back, and at then says
// nothing: the event counts as happening now.
func (r *recorder) whilePaused(at time.Time) bool {
	now := r.now()
	if paused := r.paused.Load(); paused != nil && (!at.Before(paused.Time) || now.Before(paused.Time)) {
		return true
	}
	last := r.lastPause
	return !at.Before(last.start) && at.Before(last.end) && !now.Before(last.end)
}

// pausedHealth returns the pause rec started, as the health file and the status reply show it,
// and nil for none.
func pausedHealth(rec *event.PauseRecord) *health.Paused {
	if rec == nil {
		return nil
	}
	return &health.Paused{By: rec.By, UID: rec.Requester.UID, Since: rec.Time, Until: rec.Until}
}
