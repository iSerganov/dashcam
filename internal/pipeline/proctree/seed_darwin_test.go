//go:build darwin

package proctree

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type RunningSuite struct {
	suite.Suite
}

func TestRunningSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(RunningSuite))
}

func (s *RunningSuite) TestListsThisProcessWithItsParentNameArgsAndStart() {
	exe, err := os.Executable()
	s.Require().NoError(err)
	name := filepath.Base(exe)
	name = name[:min(len(name), 16)]

	procs, err := Running()

	s.Require().NoError(err)
	i := slices.IndexFunc(procs, func(p Proc) bool { return p.PID == os.Getpid() })
	s.Require().NotEqual(-1, i)
	s.Equal(Proc{PID: os.Getpid(), PPID: os.Getppid(), Name: name, Exe: procs[i].Exe, Args: os.Args[:2], Start: procs[i].Start}, procs[i])
	s.Equal(filepath.Base(exe), filepath.Base(procs[i].Exe))
	s.WithinDuration(time.Now(), procs[i].Start, time.Minute)
}
