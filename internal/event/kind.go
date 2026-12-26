package event

// Event kinds in schema v1. The macOS source of each kind is listed in doc/phase-0.md, decision D7.
const (
	KindProcExec Kind = "proc.exec"
	KindProcFork Kind = "proc.fork"
	KindProcExit Kind = "proc.exit"

	KindFileOpen    Kind = "file.open"
	KindFileRead    Kind = "file.read"
	KindFileWrite   Kind = "file.write"
	KindFileCreate  Kind = "file.create"
	KindFileDelete  Kind = "file.delete"
	KindFileRename  Kind = "file.rename"
	KindFileChmod   Kind = "file.chmod"
	KindFileChown   Kind = "file.chown"
	KindFileReaddir Kind = "file.readdir"

	KindNetConnect Kind = "net.connect"
	KindNetListen  Kind = "net.listen"
	KindNetDNS     Kind = "net.dns"
	KindNetSend    Kind = "net.send"

	KindPrivSudo   Kind = "priv.sudo"
	KindPrivSu     Kind = "priv.su"
	KindPrivSetuid Kind = "priv.setuid"
	KindPrivAuth   Kind = "priv.auth"
	KindPrivTCC    Kind = "priv.tcc"

	KindOSPersist    Kind = "os.persist"
	KindOSKext       Kind = "os.kext"
	KindOSTaskAccess Kind = "os.task_access"
	KindOSScreen     Kind = "os.screen"

	// KindLoggerPause is a pause or resume that dashcamd refused because it came from inside an
	// agent's process tree.
	KindLoggerPause Kind = "logger.pause"
)

// Path classes in schema v1, from doc/phase-0.md, decision D8.
const (
	PathWorkspace    PathClass = "workspace"
	PathOtherProject PathClass = "other_project"
	PathSecret       PathClass = "secret"
	PathAgentConfig  PathClass = "agent_config"
	PathPersistence  PathClass = "persistence"
	PathSystem       PathClass = "system"
	PathTemp         PathClass = "temp"
	PathOther        PathClass = "other"
)

// HashSkip says why a written file has no SHA-256.
type HashSkip string

// Reasons a written file has no hash, in schema v1.
const (
	// HashTooLarge is a file over the size cap.
	HashTooLarge HashSkip = "too_large"
	// HashChanged is a file whose size or mtime differs from its close's stat, or that is gone.
	HashChanged HashSkip = "changed"
	// HashNotRegular is a symlink, a folder, a FIFO or a device.
	HashNotRegular HashSkip = "not_regular"
	// HashUnreadable is a file that could not be opened or read for another reason.
	HashUnreadable HashSkip = "unreadable"
	// HashBusy is a file the hash workers did not reach in time, or had no room for.
	HashBusy HashSkip = "busy"
	// HashSecret is a file in the secret path class: a digest of a short secret would let
	// anyone who reads the store test guesses at it.
	HashSecret HashSkip = "secret"
	// HashPaused is a file written while recording was paused, when dashcamd reads no file.
	HashPaused HashSkip = "paused"
)

// DiffBase is what a Diff counts lines against.
type DiffBase string

// The bases of a Diff in schema v1.
const (
	DiffHead      DiffBase = "head"
	DiffUntracked DiffBase = "untracked"
)
