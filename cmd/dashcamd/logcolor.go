package main

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"

	"github.com/iSerganov/dashcam/internal/termcolor"
)

// logLevelColor is the colour of each log level: the worse the level, the redder.
var logLevelColor = map[slog.Level]string{
	slog.LevelDebug: termcolor.Blue,
	slog.LevelInfo:  termcolor.Green,
	slog.LevelWarn:  termcolor.Orange,
	slog.LevelError: termcolor.Red,
}

// A colorHandler writes each record as one line for a person at a terminal: the clock, the
// level, the message, then key=value pairs. A log file or launchd keeps the JSON handler.
type colorHandler struct {
	w      io.Writer
	mu     *sync.Mutex
	color  bool
	attrs  string
	prefix string
}

func newColorHandler(w io.Writer, color bool) *colorHandler {
	return &colorHandler{w: w, mu: &sync.Mutex{}, color: color}
}

func (h *colorHandler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= slog.LevelInfo
}

func (h *colorHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(termcolor.Paint(r.Time.Format("15:04:05.000"), termcolor.Dim, h.color))
	level := r.Level.String()
	b.WriteString(" " + termcolor.Paint(level, logLevelColor[r.Level], h.color) + strings.Repeat(" ", max(0, 5-len(level))))
	b.WriteString(" " + termcolor.Paint(r.Message, termcolor.Bold, h.color))
	b.WriteString(h.attrs)
	r.Attrs(func(a slog.Attr) bool {
		b.WriteString(h.attr(h.prefix, a))
		return true
	})
	b.WriteString("\n")
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := io.WriteString(h.w, b.String())
	return err
}

func (h *colorHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	for _, a := range attrs {
		c.attrs += h.attr(h.prefix, a)
	}
	return &c
}

func (h *colorHandler) WithGroup(name string) slog.Handler {
	c := *h
	c.prefix += name + "."
	return &c
}

// attr writes a as " key=value", with the key in its group's prefix, and an error value in red.
func (h *colorHandler) attr(prefix string, a slog.Attr) string {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return ""
	}
	if a.Value.Kind() == slog.KindGroup {
		var b strings.Builder
		for _, g := range a.Value.Group() {
			b.WriteString(h.attr(prefix+a.Key+".", g))
		}
		return b.String()
	}
	value := a.Value.String()
	if _, isErr := a.Value.Any().(error); isErr {
		value = termcolor.Paint(value, termcolor.Red, h.color)
	}
	return " " + termcolor.Paint(prefix+a.Key+"=", termcolor.Blue, h.color) + value
}
