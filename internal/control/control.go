// Package control is how the menu bar app and the CLI talk to dashcamd: a Unix socket that
// answers one JSON request per connection. It also decides who may pause and resume recording: a
// process outside every agent's tree, that either brings the user's approval through macOS
// Authorization Services or runs as the user dashcamd runs as.
package control

import (
	"time"

	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
)

// Right is the authorization right the user approves to pause recording.
const Right = "com.github.iserganov.dashcam.pause"

// Form is the external form of an authorization, as AuthorizationMakeExternalForm gives it: an
// opaque handle that only the Security framework reads.
type Form [32]byte

// Peer is the process on the other end of a control connection.
type Peer struct {
	// UID is the effective user ID the kernel recorded when the process connected. A program the
	// process runs afterwards, even a setuid one, does not change it.
	UID uint32
	// Lineage is the process, then its parents, nearest first, as proctree.Ancestry gives them.
	Lineage []proctree.Proc
}

// Verdict says whether a request to pause or resume recording is accepted, and why.
type Verdict string

// The verdicts Decide gives. An accepted verdict names who asked, and a refused one the reason.
const (
	// AcceptedApp is a request that brings the user's approval of Right.
	AcceptedApp Verdict = "app"
	// AcceptedCLI is a process of the user dashcamd runs as: under launchd, dashcam run with sudo.
	AcceptedCLI Verdict = "cli"
	// RefusedAgentTree is a process inside an agent's tree, or below one.
	RefusedAgentTree Verdict = "agent_tree"
	// RefusedUntrusted is any other process, or one that could not be read.
	RefusedUntrusted Verdict = "untrusted"
	// RefusedNotAuthorized is RefusedUntrusted for a request that brought an authorization which
	// does not hold Right. Decide does not give it, since it only learns that there is no approval.
	RefusedNotAuthorized Verdict = "not_authorized"
)

// Decide says whether peer may pause or resume recording. approved says whether its request
// brought an authorization that holds Right, daemonUID is the user dashcamd runs as, and inTree
// reports whether the process pid, started at start, is in an agent's tree. A peer in or below an
// agent's tree is refused, even with the user's approval or as root. So is a peer with no lineage, or
// with one that ends before launchd, since nothing says it is outside every tree.
func Decide(peer Peer, approved bool, daemonUID uint32, inTree func(pid int, start time.Time) bool) Verdict {
	if len(peer.Lineage) == 0 {
		return RefusedUntrusted
	}
	for _, proc := range peer.Lineage {
		if inTree(proc.PID, proc.Start) {
			return RefusedAgentTree
		}
	}
	if top := peer.Lineage[len(peer.Lineage)-1]; top.PPID > 1 {
		return RefusedUntrusted
	}
	switch {
	case approved:
		return AcceptedApp
	case peer.UID == daemonUID:
		return AcceptedCLI
	}
	return RefusedUntrusted
}
