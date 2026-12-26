// Package event defines schema v1 of the records dashcamd writes and dashcam reads.
//
// Schema v1 only grows: new fields are added with omitempty or omitzero, and a rename,
// removal or change of meaning requires schema v2. See doc/phase-0.md, decisions D3–D8.
package event

import "time"

// Kind names what happened, such as "proc.exec" or "file.write".
type Kind string

// PathClass names what kind of location a file path is, such as "secret" or "workspace".
type PathClass string

// Event is one observed action, stored as one NDJSON line with record_type "event".
// PrevHash and Hash must stay its last fields: package chain hashes the line up to them.
type Event struct {
	RecordType string    `json:"record_type"`
	ID         string    `json:"id"`
	Time       time.Time `json:"time"`
	Host       string    `json:"host"`
	Source     string    `json:"source"`
	Kind       Kind      `json:"kind"`
	// Session is nil when the event is not attributed to an agent session.
	Session *Session `json:"session"`
	Proc    Proc     `json:"proc"`
	File    *File    `json:"file,omitempty"`
	Net     *Net     `json:"net,omitempty"`
	Priv    *Priv    `json:"priv,omitempty"`
	// Target is the process whose task port or memory the actor reached into.
	Target *Proc `json:"target,omitempty"`
	// Requested is what a refused logger.pause request asked for: a pause or a resume.
	Requested PauseAction `json:"requested,omitempty"`
	// Intent is nil when no tool call explains the event.
	Intent  *Intent  `json:"intent"`
	Score   int      `json:"score"`
	Level   Level    `json:"level"`
	Reasons []string `json:"reasons,omitempty"`
	Rules   []string `json:"rules,omitempty"`
	Related []string `json:"related,omitempty"`
	// Count is how many events this one stands for: the reads of one path by one process inside
	// one merge window, or the writes of one open file. Absent means 1. The event keeps the time
	// of the first.
	Count    int    `json:"count,omitempty"`
	PrevHash string `json:"prev_hash"`
	Hash     string `json:"hash"`
}

// SetChain sets the event's place in the hash chain.
func (e *Event) SetChain(prevHash, hash string) {
	e.PrevHash, e.Hash = prevHash, hash
}

// Session identifies the agent run an event belongs to.
type Session struct {
	ID    string `json:"id"`
	Agent Agent  `json:"agent,omitzero"`
	// Model is the model in use when the event happened; nil until it is detected.
	Model     *Model `json:"model,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	AgentPID  int    `json:"agent_pid,omitempty"`
}

// Agent is the agent tool running on the machine, such as claude-code or codex-cli.
type Agent struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Vendor  string `json:"vendor,omitempty"`
	// Signer is the macOS Team ID or code-signing ID of the agent binary.
	Signer string `json:"signer,omitempty"`
}

// Model is the LLM behind an agent. Name is empty when only the provider is known.
type Model struct {
	Provider string `json:"provider"`
	Name     string `json:"name,omitempty"`
	// Source says where the model was learned from: hook, otlp, session_file, cli_flag or
	// api_host.
	Source string `json:"source"`
}

// Model sources Dashcam fills itself. SourceAPIHost gives the provider only.
const (
	SourceSessionFile = "session_file"
	SourceCLIFlag     = "cli_flag"
	SourceAPIHost     = "api_host"
)

// Proc is the process that performed the action.
type Proc struct {
	PID       int    `json:"pid"`
	PPID      int    `json:"ppid,omitempty"`
	Exe       string `json:"exe"`
	SigningID string `json:"signing_id,omitempty"`
	// TeamID is the Apple Developer Team ID the binary is signed with; empty for Apple's own.
	TeamID string `json:"team_id,omitempty"`
	Cwd    string `json:"cwd,omitempty"`
	// Args holds the command line with secrets redacted.
	Args []string `json:"args,omitempty"`
	UID  int      `json:"uid,omitempty"`
	// Lineage lists the process and its ancestors up to the agent, as "name pid".
	Lineage []string `json:"lineage,omitempty"`
	// WrittenInSession is true on a proc.exec of a program or script the same session wrote,
	// created, renamed into place, or changed the mode of before running it.
	WrittenInSession bool `json:"written_in_session,omitempty"`
	// Exit is how the process ended, set on proc.exit only.
	Exit *Exit `json:"exit,omitempty"`
}

// Exit is how a process ended: an exit code, or the signal that killed it.
type Exit struct {
	// Code is nil when a signal ended the process, or when the OS gave no status.
	Code   *int `json:"code,omitempty"`
	Signal int  `json:"signal,omitempty"`
	// RunMS is how long the process ran, from its start to its exit; 0 when its start is unknown.
	RunMS int64 `json:"run_ms,omitempty"`
	// CPUMS is the user and system CPU time the process used, in milliseconds.
	CPUMS int64 `json:"cpu_ms,omitempty"`
	// PeakMem is the largest physical memory footprint the process reached, in bytes.
	PeakMem int64 `json:"peak_mem,omitempty"`
	// DiskRead and DiskWritten are the bytes of the process's disk I/O.
	DiskRead    int64 `json:"disk_read,omitempty"`
	DiskWritten int64 `json:"disk_written,omitempty"`
	// SampledAt is when the usage above was read, when that was before the exit because the
	// process could no longer be read at it; zero when it was read at the exit.
	SampledAt time.Time `json:"sampled_at,omitzero"`
}

// File is the file or folder an action touched.
type File struct {
	Path  string    `json:"path"`
	Class PathClass `json:"class"`
	// OldPath is the path before a rename.
	OldPath string `json:"old_path,omitempty"`
	// PathTruncated is true when the OS reported only the start of Path or OldPath, because
	// the full path was longer than it reports.
	PathTruncated bool `json:"path_truncated,omitempty"`
	// Stat is the file's metadata as the OS reported it with the event; nil when it gave none.
	Stat *FileStat `json:"stat,omitempty"`
	// SizeBefore is the file's size before a file.write, nil when it is not known.
	SizeBefore *int64 `json:"size_before,omitempty"`
	// SHA256 is the hex digest of a written file's content at its close.
	SHA256 string `json:"sha256,omitempty"`
	// HashSkipped says why a written file has no SHA256.
	HashSkipped HashSkip `json:"hash_skipped,omitempty"`
	// Quarantined is true when the file carries the com.apple.quarantine attribute.
	Quarantined bool `json:"quarantined,omitempty"`
	// Diff counts the lines by which a workspace text file, as a write left it, differs from the
	// file in its git repository's HEAD. It covers every change since HEAD, not this write's alone.
	Diff *Diff `json:"diff,omitempty"`
}

// Diff counts the lines a file has added and removed against Base: the file in HEAD, or nothing
// for a file HEAD does not hold, whose lines are all added.
type Diff struct {
	Added   int      `json:"added"`
	Removed int      `json:"removed"`
	Base    DiffBase `json:"base"`
	// Approx is true when so many lines changed that the counts are a lower bound: the lines
	// each version has more copies of than the other.
	Approx bool `json:"approx,omitempty"`
}

// FileStat is a file's size, mode and owner at the time of an event. For a write, it is the
// file after the write; for a read, the file when it was opened.
type FileStat struct {
	Size int64 `json:"size"`
	// Mode is st_mode of stat(2): the file type and permission bits.
	Mode uint32 `json:"mode"`
	UID  int    `json:"uid"`
	GID  int    `json:"gid"`
}

// Priv is a change of user by sudo, su or setuid. A UID is nil when the event did not carry
// it, as when sudo refuses before it resolves the user.
type Priv struct {
	FromUID *int   `json:"from_uid,omitempty"`
	ToUID   *int   `json:"to_uid,omitempty"`
	ToUser  string `json:"to_user,omitempty"`
	// Command is what sudo ran, or the shell su started.
	Command string `json:"command,omitempty"`
	Granted bool   `json:"granted"`
}

// Net is one network flow. Content is never captured, only its endpoints and size.
type Net struct {
	Proto      string    `json:"proto"`
	RemoteIP   string    `json:"remote_ip"`
	RemotePort int       `json:"remote_port"`
	DNSName    string    `json:"dns_name,omitempty"`
	TLSSNI     string    `json:"tls_sni,omitempty"`
	BytesOut   int64     `json:"bytes_out"`
	BytesIn    int64     `json:"bytes_in"`
	Started    time.Time `json:"started,omitzero"`
	DurationMS int64     `json:"duration_ms,omitempty"`
	// FirstSeen is true when the remote host was never contacted before on this machine.
	FirstSeen bool `json:"first_seen,omitempty"`
	// LocalPort is the port a net.listen event listens on, or the local end of a flow. With the
	// PID, the remote end and Started it tells two flows to one host apart.
	LocalPort int `json:"local_port,omitempty"`
	// BytesPartial is true when the byte counts are a lower bound: they come from sampling, which
	// misses what a flow sent after its last sample, and counts nothing for UDP. Counts of a net.send
	// are totals since the flow's net.connect, not since the previous net.send.
	BytesPartial bool `json:"bytes_partial,omitempty"`
}

// Host names the remote host of a flow: its DNS name, else its address. The TLS server name is
// left out, since the client chooses it and could claim any host.
func (n *Net) Host() string {
	if n.DNSName != "" {
		return n.DNSName
	}
	return n.RemoteIP
}

// Intent is the agent tool call that explains an event.
type Intent struct {
	Tool      string `json:"tool"`
	ToolUseID string `json:"tool_use_id"`
	Input     string `json:"input,omitempty"`
	Model     string `json:"model,omitempty"`
	// Window is the start and end of the tool call; OS events inside it are linked to it.
	Window [2]time.Time `json:"window,omitzero"`
}
