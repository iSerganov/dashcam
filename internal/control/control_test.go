package control

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
)

type DecideSuite struct {
	suite.Suite
}

func TestDecideSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(DecideSuite))
}

func (s *DecideSuite) TestDecide() {
	const (
		rootUID = 0
		devUID  = 501
		agent   = 700
		shell   = 710
		sudo    = 720
		cli     = 730
		app     = 800
		launchd = 1
	)
	start := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	lineage := func(pids ...int) []proctree.Proc {
		procs := make([]proctree.Proc, len(pids))
		for i, pid := range pids {
			procs[i] = proctree.Proc{PID: pid, Start: start}
		}
		return procs
	}
	cases := []struct {
		name      string
		peer      Peer
		approved  bool
		daemonUID uint32
		tree      []proctree.Proc
		want      Verdict
	}{
		{name: "dashcam run with sudo outside any agent is the command line",
			peer: Peer{UID: rootUID, Lineage: lineage(cli, sudo, shell, launchd)}, want: AcceptedCLI},
		{name: "a request the user approved is the app",
			peer: Peer{UID: devUID, Lineage: lineage(app, launchd)}, approved: true, want: AcceptedApp},
		{name: "a process in an agent's tree is refused",
			peer: Peer{UID: rootUID, Lineage: lineage(cli, sudo, shell, agent)}, tree: lineage(cli, sudo, shell, agent),
			want: RefusedAgentTree},
		{name: "a process the tree does not know yet is refused through its agent ancestor",
			peer: Peer{UID: rootUID, Lineage: lineage(cli, sudo, shell, agent)}, tree: lineage(agent), want: RefusedAgentTree},
		{name: "an approved request from an agent's tree is refused",
			peer: Peer{UID: devUID, Lineage: lineage(app, agent)}, approved: true, tree: lineage(agent), want: RefusedAgentTree},
		{name: "a process that reuses an agent's PID with another start time is not in the tree",
			peer: Peer{UID: devUID, Lineage: lineage(cli, shell)}, tree: []proctree.Proc{{PID: shell, Start: start.Add(-time.Hour)}}, daemonUID: devUID, want: AcceptedCLI},
		{name: "another user's process without approval is refused",
			peer: Peer{UID: devUID, Lineage: lineage(cli, shell, launchd)}, want: RefusedUntrusted},
		{name: "a root process whose lineage was cut before launchd is refused",
			peer: Peer{UID: rootUID, Lineage: []proctree.Proc{{PID: cli, PPID: sudo, Start: start}}}, want: RefusedUntrusted},
		{name: "an approved request whose lineage was cut before launchd is refused",
			peer: Peer{UID: devUID, Lineage: []proctree.Proc{{PID: app, PPID: shell, Start: start}}}, approved: true, want: RefusedUntrusted},
		{name: "a root process whose lineage ends below launchd is the command line",
			peer: Peer{UID: rootUID, Lineage: []proctree.Proc{{PID: cli, PPID: launchd, Start: start}}}, want: AcceptedCLI},
		{name: "a peer that could not be read, whose UID is then root's, is refused", peer: Peer{}, want: RefusedUntrusted},
		{name: "a process of dashcamd's own user is the command line when dashcamd does not run as root",
			peer: Peer{UID: devUID, Lineage: lineage(cli, shell)}, daemonUID: devUID, want: AcceptedCLI},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			inTree := func(pid int, at time.Time) bool {
				return slices.ContainsFunc(c.tree, func(p proctree.Proc) bool { return p.PID == pid && p.Start.Equal(at) })
			}

			s.Equal(c.want, Decide(c.peer, c.approved, c.daemonUID, inTree))
		})
	}
}
