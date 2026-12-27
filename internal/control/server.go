package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
)

// Path is where dashcamd listens for requests. /var/run belongs to root, so no other user can
// make a socket there first.
const Path = "/var/run/dashcamd.sock"

// The bounds of one connection: the largest request, how long the whole exchange may take, how much
// of that is kept for sending the reply of a handler that ran out of time, and how many
// connections are served at once. acceptRetry is the wait after an accept that failed for
// lack of file descriptors or memory.
const (
	maxRequest  = 4 << 10
	deadline    = 2 * time.Second
	replyTime   = 200 * time.Millisecond
	maxConns    = 8
	acceptRetry = 100 * time.Millisecond
)

// What a Request's Op asks for: the Status reply, or that recording pauses or starts again.
const (
	OpStatus = "status"
	OpPause  = "pause"
	OpResume = "resume"
)

// What a Reply's Error says when dashcamd does not answer the request.
const (
	ReplyBusy       = "busy: too many requests at once"
	ReplyTooLarge   = "request over 4 KiB"
	ReplyUnknownOp  = "unknown op"
	replyUnreadable = "unreadable request: "
)

// Request is what a client sends, as one JSON object per connection.
type Request struct {
	Op string `json:"op"`
	// After is the Cursor of the reply shown when the menu was last opened: Status counts the HIGH
	// and CRITICAL events stored after it, or all of them when it is zero.
	After Cursor `json:"after,omitzero"`
	// ForSeconds is how long to pause, 0 until resumed.
	ForSeconds int64 `json:"for_seconds,omitempty"`
	// Authorization is the Form that shows the user approved a pause or a resume. dashcam run with
	// sudo sends none.
	Authorization []byte `json:"authorization,omitempty"`
}

// Cursor marks how far the store was written when a reply was made. Row is the last event's row in
// the index, so an event stored late still counts as new. SQLite uses the numbers of removed rows
// again, so an event that happened after Time counts as new whatever its row.
type Cursor struct {
	Row  int64     `json:"row"`
	Time time.Time `json:"time"`
}

// Reply is dashcamd's answer to one request. Error says why it gave no answer or, next to a
// Status, why only part of it is filled in. A resume that was done has an empty Reply.
type Reply struct {
	Error  string  `json:"error,omitempty"`
	Status *Status `json:"status,omitempty"`
	// Paused is the pause a pause request started.
	Paused *health.Paused `json:"paused,omitempty"`
}

// Status is everything the menu bar shows.
type Status struct {
	State  health.State `json:"state"`
	Reason string       `json:"reason,omitempty"`
	// Paused is nil unless recording is paused.
	Paused *health.Paused `json:"paused,omitempty"`
	// DataDir is the folder of the store, which the app opens and has dashcam read.
	DataDir string `json:"data_dir"`
	// SessionsToday counts the sessions started since local midnight, and LastEvent is the time
	// of the latest event stored, zero when there is none.
	SessionsToday int       `json:"sessions_today"`
	LastEvent     time.Time `json:"last_event,omitzero"`
	// Alerts counts the HIGH and CRITICAL events stored after the request's After. Cursor is what
	// the next request sends to count from here; it stays After when the store could not be read.
	Alerts int    `json:"alerts"`
	Cursor Cursor `json:"cursor,omitzero"`
	// Sessions are the latest five sessions, the latest first.
	Sessions []Session `json:"sessions"`
	Notices  []string  `json:"notices,omitempty"`
}

// Session is one line of the menu's recent sessions.
type Session struct {
	ID        string      `json:"id"`
	Agent     string      `json:"agent"`
	Workspace string      `json:"workspace,omitempty"`
	Started   time.Time   `json:"started"`
	Ended     time.Time   `json:"ended,omitzero"`
	Worst     event.Level `json:"worst"`
}

// Handler answers one request. conn is the client's connection, for reading who it is. ctx ends
// shortly before the client can no longer be answered.
type Handler func(ctx context.Context, req Request, conn *net.UnixConn) Reply

// Listen makes the socket at path with mode 0660, in the group gid unless gid is negative. It
// replaces a socket an earlier run left there, but neither one a process still listens on nor any
// other kind of file.
func Listen(ctx context.Context, path string, gid int) (*net.UnixListener, error) {
	switch info, err := os.Lstat(path); {
	case err == nil && info.Mode().Type() != fs.ModeSocket:
		return nil, fmt.Errorf("listen on %s: the path exists and is not a socket", path)
	case err == nil:
		if err := removeDead(ctx, path); err != nil {
			return nil, fmt.Errorf("listen on %s: %w", path, err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}
	if gid >= 0 {
		err = os.Lchown(path, -1, gid)
	}
	if err == nil {
		err = os.Chmod(path, 0o660) //nolint:gosec // the admin group must reach the socket, so the menu bar app can
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("set the socket's group and mode: %w", err), l.Close())
	}
	return l, nil
}

// removeDead removes the socket at path if connecting to it is refused, which means no process
// listens on it.
func removeDead(ctx context.Context, path string) error {
	conn, err := (&net.Dialer{Timeout: deadline}).DialContext(ctx, "unix", path)
	if err == nil {
		_ = conn.Close()
		return errors.New("another process is listening there")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return err
	}
	return os.Remove(path)
}

// listener is the part of net.UnixListener that Serve uses.
type listener interface {
	AcceptUnix() (*net.UnixConn, error)
	Close() error
}

// Serve answers the connections l accepts with handle until ctx ends or accepting fails for good,
// then closes l and waits for the connections being answered. Past maxConns at once, a connection
// is told it is busy.
func Serve(ctx context.Context, l listener, handle Handler) error {
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	slots := make(chan struct{}, maxConns)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer func() { _ = l.Close() }()
	for {
		conn, err := l.AcceptUnix()
		if err != nil && ctx.Err() != nil {
			return nil
		}
		if outOfResources(err) {
			select {
			case <-ctx.Done():
			case <-time.After(acceptRetry):
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("accept: %w", err)
		}
		select {
		case slots <- struct{}{}:
			wg.Go(func() {
				defer func() { <-slots }()
				ctx, cancel := context.WithTimeout(ctx, deadline-replyTime)
				defer cancel()
				answer(conn, func() Reply {
					req, problem := readRequest(conn)
					if problem != "" {
						return Reply{Error: problem}
					}
					return handle(ctx, req, conn)
				})
			})
		default:
			answer(conn, func() Reply { return Reply{Error: ReplyBusy} })
		}
	}
}

// outOfResources reports whether err is an accept that can succeed once descriptors or memory are
// free again.
func outOfResources(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ENOBUFS) || errors.Is(err, syscall.ENOMEM)
}

// answer writes reply's result to conn and closes it, all within the deadline.
func answer(conn *net.UnixConn, reply func() Reply) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(deadline))
	raw, err := json.Marshal(reply())
	if err != nil {
		raw = []byte(`{"error":"the reply could not be encoded"}`)
	}
	_, _ = conn.Write(append(raw, '\n'))
}

// readRequest reads one request from conn, and says what is wrong with it when it cannot.
func readRequest(conn *net.UnixConn) (Request, string) {
	limited := &io.LimitedReader{R: conn, N: maxRequest}
	var req Request
	if err := json.NewDecoder(limited).Decode(&req); err != nil {
		if limited.N == 0 {
			return Request{}, ReplyTooLarge
		}
		return Request{}, replyUnreadable + err.Error()
	}
	return req, ""
}

// Ask sends req to the dashcamd listening at path and returns its reply.
func Ask(ctx context.Context, path string, req Request) (Reply, error) {
	c, err := new(net.Dialer).DialContext(ctx, "unix", path)
	if err != nil {
		return Reply{}, fmt.Errorf("reach dashcamd: %w", err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(deadline))
	return exchange(c, req)
}

// exchange writes req to c and reads the reply. A busy dashcamd replies and closes without reading
// the request, so the reply is read even when the write fails.
func exchange(c io.ReadWriter, req Request) (Reply, error) {
	sendErr := json.NewEncoder(c).Encode(req)
	var reply Reply
	err := json.NewDecoder(c).Decode(&reply)
	switch {
	case err == nil:
		return reply, nil
	case sendErr != nil:
		return Reply{}, fmt.Errorf("send to dashcamd: %w", sendErr)
	}
	return Reply{}, fmt.Errorf("read dashcamd's reply: %w", err)
}
