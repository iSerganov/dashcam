package event

import "time"

// Record types tag every NDJSON line, so one segment can hold events, session summaries,
// retention records and pause records.
const (
	RecordTypeEvent     = "event"
	RecordTypeSession   = "session"
	RecordTypeSummary   = "summary"
	RecordTypeRetention = "retention"
	RecordTypePause     = "pause"
)

// SessionRecord summarizes one agent session. It is written with record_type "session",
// updated while the agent runs, and written a final time when the agent exits.
type SessionRecord struct {
	RecordType string    `json:"record_type"`
	ID         string    `json:"id"`
	Agent      Agent     `json:"agent"`
	Models     []Model   `json:"models,omitempty"`
	Workspace  string    `json:"workspace"`
	Started    time.Time `json:"started"`
	// Ended is zero while the agent is still running.
	Ended     time.Time   `json:"ended,omitzero"`
	DurationS int64       `json:"duration_s"`
	ActiveS   int64       `json:"active_s"`
	ToolCalls int         `json:"tool_calls"`
	Processes int         `json:"processes"`
	Files     FileCounts  `json:"files"`
	Net       NetTotals   `json:"net"`
	CPUS      float64     `json:"cpu_s"`
	Events    LevelCounts `json:"events"`
	// WorstScore is the highest score of any event in the session.
	WorstScore int `json:"worst_score"`
	// PrevHash and Hash must stay the last fields: package chain hashes the line up to them.
	PrevHash string `json:"prev_hash,omitempty"`
	Hash     string `json:"hash,omitempty"`
}

// SetChain sets the session record's place in the hash chain.
func (r *SessionRecord) SetChain(prevHash, hash string) {
	r.PrevHash, r.Hash = prevHash, hash
}

// FileCounts counts the distinct files a session touched.
type FileCounts struct {
	Read             int `json:"read"`
	Written          int `json:"written"`
	Deleted          int `json:"deleted"`
	OutsideWorkspace int `json:"outside_workspace"`
}

// NetTotals sums a session's network traffic.
type NetTotals struct {
	Hosts    int   `json:"hosts"`
	BytesOut int64 `json:"bytes_out"`
	BytesIn  int64 `json:"bytes_in"`
}

// LevelCounts counts a session's events in total and per level. The JSON keys are the level names.
type LevelCounts struct {
	Total    int `json:"total"`
	Critical int `json:"CRITICAL"`
	High     int `json:"HIGH"`
	Medium   int `json:"MEDIUM"`
	Low      int `json:"LOW"`
	Info     int `json:"INFO"`
}

// Add counts n more events at level l, in the total and in that level's count.
func (c *LevelCounts) Add(l Level, n int) {
	c.Total += n
	switch l {
	case LevelCritical:
		c.Critical += n
	case LevelHigh:
		c.High += n
	case LevelMedium:
		c.Medium += n
	case LevelLow:
		c.Low += n
	case LevelInfo:
		c.Info += n
	}
}

// WindowMinute is the window of a summary record that covers one process for one minute.
const WindowMinute = "minute"

// SummaryRecord counts what one process did in one minute that the log leaves out: the repeats
// of quiet file reads merged into a stored event's count, the folder opens, folder listings, noise
// reads and build files that were not stored, and the events and connections past their caps. It is
// written only for a minute in which something was left out, so a process that reads 40,000 files in a minute shows how many were dropped. When an event
// reaches dashcamd after its minute was written, a second record covers the same minute, so a
// reader adds the records of a minute.
type SummaryRecord struct {
	RecordType string `json:"record_type"`
	Window     string `json:"window"`
	// Start is the start of the minute the record covers.
	Start     time.Time `json:"start"`
	SessionID string    `json:"session_id"`
	PID       int       `json:"pid"`
	// Process is the base name of the process's executable.
	Process string `json:"process"`
	// Reads counts every file read seen, stored or not, folder opens not included.
	Reads int `json:"reads"`
	// Merged counts the reads that were folded into the count of an earlier stored event.
	Merged int `json:"merged"`
	// Directories counts the opens of folders, which are not stored as reads.
	Directories int `json:"directories"`
	// NetDropped counts the net.connect events left out because the process opened more flows
	// in the minute than the cap allows.
	NetDropped int `json:"net_dropped,omitempty"`
	// Noise counts the reads of libraries, locales and runtimes that were not stored.
	Noise int `json:"noise,omitempty"`
	// Capped counts the INFO events left out because the process stored more in the minute than
	// a cap allows. The writes of one open file count once.
	Capped int `json:"capped,omitempty"`
	// Listings counts the folder listings that were not stored.
	Listings int `json:"listings,omitempty"`
	// BuildFiles counts the events in a build's caches and temporary folders that were not
	// stored. The writes of one open file count once, when it is closed.
	BuildFiles int `json:"build_files,omitempty"`
	// PrevHash and Hash must stay the last fields: package chain hashes the line up to them.
	PrevHash string `json:"prev_hash,omitempty"`
	Hash     string `json:"hash,omitempty"`
}

// SetChain sets the summary record's place in the hash chain.
func (r *SummaryRecord) SetChain(prevHash, hash string) {
	r.PrevHash, r.Hash = prevHash, hash
}
