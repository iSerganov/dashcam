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
