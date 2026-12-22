package event

import "time"

// PauseAction says whether a pause record starts a pause or ends one.
type PauseAction string

// The actions of a pause record.
const (
	PauseStart PauseAction = "pause"
	PauseEnd   PauseAction = "resume"
)

// PausedBy says what started or ended a pause.
type PausedBy string

// What starts a pause: the app or the CLI. What ends one: either of them, the timer the pause was
// set for, or dashcamd starting again with a pause still open.
const (
	ByApp     PausedBy = "app"
	ByCLI     PausedBy = "cli"
	ByTimer   PausedBy = "timer"
	ByRestart PausedBy = "restart"
)

// PauseRecord marks where recording stopped at the user's request, or started again. It is
// written with record_type "pause" into the main chain, so a gap in the log is on the record and
// verify covers it. While a pause lasts, dashcamd stores only pause records and R10 events.
type PauseRecord struct {
	RecordType string      `json:"record_type"`
	Time       time.Time   `json:"time"`
	Action     PauseAction `json:"action"`
	// Until is when a pause ends on its own, zero for a pause that lasts until resumed.
	Until time.Time `json:"until,omitzero"`
	By    PausedBy  `json:"by"`
	// Requester is the process that asked for the pause or the resume, nil when the timer or a
	// restart ended it.
	Requester *Requester `json:"requester,omitempty"`
	// Paused is the hash of the record that started the pause a resume ends, and Since that
	// record's time; both are empty on a pause start. The index ends the pause the resume names,
	// whatever the clock says, and still knows the pause once retention removed its start.
	Paused string    `json:"paused,omitempty"`
	Since  time.Time `json:"since,omitzero"`
	// PrevHash and Hash must stay the last fields: package chain hashes the line up to them.
	PrevHash string `json:"prev_hash"`
	Hash     string `json:"hash"`
}

// Requester is the process that asked dashcamd to pause or resume: its user, its process ID and
// its executable. UID is written even when 0, since root asking through sudo is what it records.
type Requester struct {
	UID uint32 `json:"uid"`
	PID int    `json:"pid"`
	Exe string `json:"exe"`
}

// SetChain sets the pause record's place in the hash chain.
func (r *PauseRecord) SetChain(prevHash, hash string) {
	r.PrevHash, r.Hash = prevHash, hash
}
