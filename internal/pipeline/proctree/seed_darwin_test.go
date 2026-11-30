//go:build darwin

package proctree

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type RunningSuite struct {
	suite.Suite
}

func TestRunningSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(RunningSuite))
}

func (s *RunningSuite) TestListsThisProcessWithItsParentAndName() {
	exe, err := os.Executable()
	s.Require().NoError(err)
	name := filepath.Base(exe)
	name = name[:min(len(name), 16)]

	procs, err := Running()

	s.Require().NoError(err)
	s.Contains(procs, Proc{PID: os.Getpid(), PPID: os.Getppid(), Name: name})
}
