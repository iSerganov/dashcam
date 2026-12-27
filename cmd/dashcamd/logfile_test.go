package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/service"
)

type LogFileSuite struct {
	suite.Suite
}

func TestLogFileSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(LogFileSuite))
}

func (s *LogFileSuite) TestOnlyALogOverTheLimitIsEmptied() {
	cases := []struct {
		name string
		flag int
		size int64
		want string
	}{
		{"at the limit it is kept", os.O_APPEND, maxLog, ""},
		{"over the limit the next line starts the file again", os.O_APPEND, maxLog + 1, "next"},
		{"also when the file is not opened for appending", 0, maxLog + 1, "next"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			f, err := os.OpenFile(filepath.Join(s.T().TempDir(), "log"), os.O_CREATE|os.O_RDWR|c.flag, 0o600)
			s.Require().NoError(err)
			_, err = f.Write(make([]byte, c.size))
			s.Require().NoError(err)
			(&recorder{log: f, logger: slog.New(slog.DiscardHandler)}).cutLog(s.T().Context())
			_, err = f.WriteString("next")
			s.Require().NoError(err)
			s.Require().NoError(f.Close())
			info, err := os.Stat(f.Name())
			s.Require().NoError(err)
			if c.want == "" {
				s.Equal(c.size+4, info.Size())
				return
			}
			data, err := os.ReadFile(f.Name())
			s.Require().NoError(err)
			s.Equal(c.want, string(data))
		})
	}
}

func (s *LogFileSuite) TestOnlyTheInstalledServiceCutsItsLog() {
	cases := []struct {
		name    string
		service string
		want    *os.File
	}{
		{"started by launchd as the installed service", service.Label, os.Stderr},
		{"started from a terminal", "", nil},
		{"started by launchd as part of something else", "com.example.other", nil},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			got := launchdLog(func(string) string { return c.service }, os.Stderr)
			s.Same(c.want, got)
		})
	}
}
