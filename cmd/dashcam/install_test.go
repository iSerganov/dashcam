package main

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type InstallSuite struct {
	cliSuite
}

func TestInstallSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(InstallSuite))
}

func (s *InstallSuite) TestInstallAndUninstallRefuseWhatTheyCannotDo() {
	notAllowed := errNotRoot
	if runtime.GOOS != "darwin" {
		notAllowed = errNotMac
	}
	cases := []struct {
		name string
		args string
		want error
	}{
		{"install without root", "install", notAllowed},
		{"install with dashcamd's flags, without root", "install -- --no-network", notAllowed},
		{"uninstall without root", "uninstall", notAllowed},
		{"install to another data folder", "install --data-dir /tmp/dc", errFixedPlace},
		{"uninstall with another socket", "uninstall --socket /tmp/s", errFixedPlace},
		{"install with an argument before --", "install now -- --no-network", errFlagsUnclear},
		{"install with an argument and no --", "install now", errFlagsUnclear},
	}
	if os.Geteuid() == 0 {
		s.T().Skip("as root these commands would change this machine")
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			root := newRootCmd(env{stdout: s.T().Output(), stderr: s.T().Output()})
			root.SetArgs(strings.Fields(c.args))
			s.Require().ErrorIs(root.ExecuteContext(s.T().Context()), c.want)
		})
	}
}
