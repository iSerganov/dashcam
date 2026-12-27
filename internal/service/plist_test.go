package service

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type PlistSuite struct {
	suite.Suite
}

func TestPlistSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(PlistSuite))
}

func (s *PlistSuite) TestTheFlagsWrittenAreTheFlagsRead() {
	cases := []struct {
		name  string
		flags []string
	}{
		{"no flags", []string{}},
		{"plain flags", []string{agentsFlag, noNetworkFlag}},
		{"characters XML gives a meaning", []string{"--agents", `a<b>&"c'`}},
		{"a flag that looks like the end of the list", []string{"</string></array>"}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			args, err := programArguments(strings.NewReader(launchdPlist(c.flags)))
			s.Require().NoError(err)
			s.Equal(append([]string{daemonPath}, c.flags...), args)
		})
	}
}

func (s *PlistSuite) TestMacOSAcceptsThePlist() {
	if runtime.GOOS != "darwin" {
		s.T().Skip("plutil is a macOS program")
	}
	cmd := exec.CommandContext(s.T().Context(), "/usr/bin/plutil", "-lint", "-")
	cmd.Stdin = strings.NewReader(launchdPlist([]string{`a<b>&"c'`}))
	out, err := cmd.CombinedOutput()
	s.Require().NoError(err, string(out))
}

func (s *PlistSuite) TestAPlistWithoutArgumentsIsAnError() {
	cases := []struct {
		name  string
		plist string
	}{
		{"no ProgramArguments", "<plist><dict><key>Label</key><string>x</string></dict></plist>"},
		{"no arguments in it", "<plist><dict><key>ProgramArguments</key><array></array></dict></plist>"},
		{"a plist in Apple's binary format", "bplist00\x00\x01"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			_, err := programArguments(strings.NewReader(c.plist))
			s.Error(err)
		})
	}
}
