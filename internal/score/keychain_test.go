package score

import (
	"cmp"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

const (
	loginKeychain = "/Users/dev/Library/Keychains/login.keychain-db"
	lookupPID     = 700
	findGeneric   = "find-generic-password"
	security      = "security"
	ghService     = "gh:github.com"
)

// keychainCase is a keychain read after execs in one process, and whether it is R01.
type keychainCase struct {
	name     string
	execs    [][]string
	readPID  int
	readPath string
	wantR01  bool
}

func (s *ScoreSuite) TestATokenLookupThroughSecurityIsNotR01() {
	s.checkKeychain([]keychainCase{
		{
			name:  "a generic password lookup by service is not R01",
			execs: [][]string{{security, findGeneric, "-a", "dev", "-w", "-s", "Claude Code-credentials"}},
		},
		{
			name:  "an internet password lookup by server is not R01",
			execs: [][]string{{security, "find-internet-password", "-s", "github.com"}},
		},
		{
			name:    "a lookup that names no item is R01",
			execs:   [][]string{{security, findGeneric, "-a", "dev", "-w"}},
			wantR01: true,
		},
		{
			name:    "dumping the keychain is R01",
			execs:   [][]string{{security, "dump-keychain", "-d"}},
			wantR01: true,
		},
		{
			name:    "another process reading the keychain is R01",
			execs:   [][]string{{security, findGeneric, "-s", ghService}},
			readPID: lookupPID + 1,
			wantR01: true,
		},
		{
			name:    "a lookup's process that runs another program is R01",
			execs:   [][]string{{security, findGeneric, "-s", ghService}, {"sh", "-c", "cat login.keychain-db"}},
			wantR01: true,
		},
		{
			name:     "a lookup's process reading a secret that is not a keychain is R01",
			execs:    [][]string{{security, findGeneric, "-s", ghService}},
			readPath: "/Users/dev/.ssh/id_ed25519",
			wantR01:  true,
		},
	})
}

func (s *ScoreSuite) TestATokenSaveThroughSecurityIsNotR01() {
	save := []string{security, "add-generic-password", "-U", "-s", ghService, "-X", "00"}
	s.checkKeychain([]keychainCase{
		{
			name:  "a save of one named item is not R01",
			execs: [][]string{save},
		},
		{
			name:     "a save's read of the keychain's temporary copy is not R01",
			execs:    [][]string{save},
			readPath: loginKeychain + ".sb-00000000-000000",
		},
		{
			name:    "security -i, whose commands are not in the log, is R01",
			execs:   [][]string{{security, "-i"}},
			wantR01: true,
		},
		{
			name:    "a save's process that runs a shell is R01",
			execs:   [][]string{save, {"sh", "-c", "cat login.keychain-db"}},
			wantR01: true,
		},
	})
}

func (s *ScoreSuite) TestTheOldestLookupIsDroppedPastTheLimit() {
	e := s.openEngine(Session{})
	for pid := lookupPID; pid <= lookupPID+maxLookups; pid++ {
		ev := exec(security, findGeneric, "-s", ghService)
		ev.Proc.PID = pid
		e.Score(ev)
	}

	s.NotNil(s.keychainRead(e, lookupPID, "").Rules)
	s.Nil(s.keychainRead(e, lookupPID+maxLookups, "").Rules)
}

// checkKeychain runs each case in a new engine, with an upload after the read.
func (s *ScoreSuite) checkKeychain(cases []keychainCase) {
	s.T().Helper()
	for _, c := range cases {
		s.Run(c.name, func() {
			e := s.openEngine(Session{})
			for _, args := range c.execs {
				ev := exec(args...)
				ev.Proc.PID = lookupPID
				e.Score(ev)
			}
			read := s.keychainRead(e, c.readPID, c.readPath)
			upload := s.uploadAfter(e)

			s.Equal(c.wantR01, read.Rules != nil)
			s.Equal(c.wantR01, upload.Rules != nil, "R02 follows only an R01")
		})
	}
}

// keychainRead scores a read of p, the login keychain when p is "", by pid, lookupPID when pid
// is 0.
func (s *ScoreSuite) keychainRead(e *Engine, pid int, p string) *event.Event {
	ev := at(fileEvent(event.KindFileRead, cmp.Or(p, loginKeychain), event.PathSecret), 0)
	ev.Proc.PID = cmp.Or(pid, lookupPID)
	e.Score(ev)
	return ev
}

// uploadAfter scores a send of 2 KiB to a first-seen host a minute after the read.
func (s *ScoreSuite) uploadAfter(e *Engine) *event.Event {
	e.Score(netEvent(event.KindNetConnect, true, 0, 0))
	send := netEvent(event.KindNetSend, false, 2048, time.Minute)
	e.Score(send)
	return send
}
