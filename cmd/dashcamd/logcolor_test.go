package main

import (
	"bytes"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/termcolor"
)

type ColorHandlerSuite struct {
	suite.Suite
}

func TestColorHandlerSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ColorHandlerSuite))
}

func (s *ColorHandlerSuite) TestLinesWithoutColour() {
	cases := []struct {
		name string
		log  func(l *slog.Logger)
		want string
	}{
		{"info with an attribute", func(l *slog.Logger) { l.Info("dashcamd started", "pid", 42) }, "INFO  dashcamd started pid=42\n"},
		{"warn with an error", func(l *slog.Logger) { l.Warn("health", "err", errors.New("disk full")) }, "WARN  health err=disk full\n"},
		{"debug is left out", func(l *slog.Logger) { l.Debug("noise") }, ""},
		{"With and WithGroup prefix the keys", func(l *slog.Logger) {
			l.With("src", "nettop").WithGroup("flow").Info("seen", "port", 443)
		}, "INFO  seen src=nettop flow.port=443\n"},
		{"a group attribute spells out its keys", func(l *slog.Logger) {
			l.Info("seen", slog.Group("net", "in", 1, "out", 2))
		}, "INFO  seen net.in=1 net.out=2\n"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			var out bytes.Buffer
			c.log(slog.New(newColorHandler(&out, false)))
			got := out.String()
			if got != "" {
				s.Regexp(`^\d\d:\d\d:\d\d\.\d{3} `, got)
				got = got[len("15:04:05.000 "):]
			}
			s.Equal(c.want, got)
		})
	}
}

func (s *ColorHandlerSuite) TestLevelsGetRedderAsTheyWorsen() {
	cases := []struct {
		level slog.Level
		color string
	}{
		{slog.LevelInfo, termcolor.Green},
		{slog.LevelWarn, termcolor.Orange},
		{slog.LevelError, termcolor.Red},
	}
	for _, c := range cases {
		s.Run(c.level.String(), func() {
			var out bytes.Buffer
			slog.New(newColorHandler(&out, true)).Log(s.T().Context(), c.level, "msg")
			s.Contains(out.String(), termcolor.Paint(c.level.String(), c.color, true))
		})
	}
}

func (s *ColorHandlerSuite) TestNewLoggerKeepsJSONOffATerminal() {
	var out bytes.Buffer
	newLogger(&out, false).Info("dashcamd started")
	s.Contains(out.String(), `"msg":"dashcamd started"`)
}
