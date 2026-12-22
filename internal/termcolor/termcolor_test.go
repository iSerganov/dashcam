package termcolor

import (
	"os"
	"testing"

	"github.com/stretchr/testify/suite"
)

type TermcolorSuite struct {
	suite.Suite
}

func TestTermcolorSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(TermcolorSuite))
}

func (s *TermcolorSuite) TestColorIsOnOnlyInATerminalWithoutNoColorOrADumbTerm() {
	cases := []struct {
		name     string
		terminal bool
		vars     map[string]string
		want     bool
	}{
		{name: "terminal", terminal: true, want: true},
		{name: "pipe", terminal: false},
		{name: "terminal with NO_COLOR set", terminal: true, vars: map[string]string{"NO_COLOR": "1"}},
		{name: "terminal with NO_COLOR empty", terminal: true, vars: map[string]string{"NO_COLOR": ""}, want: true},
		{name: "dumb terminal", terminal: true, vars: map[string]string{"TERM": "dumb"}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, Enabled(c.terminal, func(k string) string { return c.vars[k] }))
		})
	}
}

func (s *TermcolorSuite) TestPaint() {
	const high = "HIGH"
	cases := []struct {
		name, text, color string
		on                bool
		want              string
	}{
		{name: "on wraps the text in the colour and a reset", text: high, color: Orange, on: true, want: Orange + high + reset},
		{name: "off leaves the text plain", text: high, color: Orange, want: high},
		{name: "no colour leaves the text plain", text: "LOW", on: true, want: "LOW"},
		{name: "empty text gets no codes", color: Red, on: true, want: ""},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, Paint(c.text, c.color, c.on))
		})
	}
}

func (s *TermcolorSuite) TestIsTerminal() {
	pipeReader, pipeWriter, err := os.Pipe()
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = pipeReader.Close(); _ = pipeWriter.Close() })
	devNull, err := os.Open(os.DevNull)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = devNull.Close() })
	regular, err := os.Create(s.T().TempDir() + "/out")
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = regular.Close() })
	closed, err := os.Open(os.DevNull)
	s.Require().NoError(err)
	s.Require().NoError(closed.Close())

	cases := []struct {
		name string
		file *os.File
		want bool
	}{
		{name: "pipe is not a terminal", file: pipeWriter},
		{name: "regular file is not a terminal", file: regular},
		{name: "character device is a terminal", file: devNull, want: true},
		{name: "closed file is not a terminal", file: closed},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, IsTerminal(c.file))
		})
	}
}
