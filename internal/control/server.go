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
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
)

// Path is where dashcamd listens for requests. /var/run belongs to root, so no other user can
// make a socket there first.
const Path = "/var/run/dashcamd.sock"

// The bounds of one connection: the largest request, how long the whole exchange may take, and
// how many connections are served at once.
const (
	maxRequest = 4 << 10
	deadline   = 2 * time.Second
	maxConns   = 8
)

// OpStatus asks for the Status reply.
const OpStatus = "status"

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
	// Since is when the menu was last opened: Status counts the HIGH and CRITICAL events after it.
	Since time.Time `json:"since,omitzero"`
}

// Reply is dashcamd's answer to one request. Error says why it gave no answer.
type Reply struct {
	Error  string  `json:"error,omitempty"`
	Status *Status `json:"status,omitempty"`
}

// Status is everything the menu bar shows.
type Status struct {
	State  health.State `json:"state"`
	Reason string       `json:"reason,omitempty"`
	// SessionsToday counts the sessions started since local midnight, and LastEvent is the time
	// of the latest event stored, zero when there is none.
	SessionsToday int       `json:"sessions_today"`
	LastEvent     time.Time `json:"last_event,omitzero"`
	// Alerts counts the HIGH and CRITICAL events stored after the request's Since.
	Alerts int `json:"alerts"`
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

// Handler answers one request. conn is the client's connection, for reading who it is.
type Handler func(ctx context.Context, req Request, conn *net.UnixConn) Reply

// Listen makes the socket at path with mode 0660, in the group gid unless gid is negative. It
// replaces a socket an earlier run left there, but no other kind of file.
func Listen(path string, gid int) (*net.UnixListener, error) {
	switch info, err := os.Lstat(path); {
	case err == nil && info.Mode().Type() != fs.ModeSocket:
		return nil, fmt.Errorf("listen on %s: the path exists and is not a socket", path)
	case err == nil:
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove the old socket: %w", err)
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

// Serve answers the connections l accepts with handle until ctx ends, then closes l and waits
// for the connections being answered. Past maxConns at once, a connection is told it is busy.
func Serve(ctx context.Context, l *net.UnixListener, handle Handler) error {
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	slots := make(chan struct{}, maxConns)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := l.AcceptUnix()
		if err != nil && ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("accept: %w", err)
		}
		select {
		case slots <- struct{}{}:
			wg.Go(func() {
				defer func() { <-slots }()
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
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return Reply{}, fmt.Errorf("send to dashcamd: %w", err)
	}
	var reply Reply
	if err := json.NewDecoder(c).Decode(&reply); err != nil {
		return Reply{}, fmt.Errorf("read dashcamd's reply: %w", err)
	}
	return reply, nil
}
