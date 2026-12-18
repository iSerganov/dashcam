// Package sessionfile reads the model names agents write to their session files. It reads only
// what was appended since its last read, and decodes only the fields that name the model, so no
// message content is kept. The reading runs on macOS only; Job, Result and the reasons a read is
// skipped build everywhere, so code that hands out jobs does too.
package sessionfile

import "github.com/iSerganov/dashcam/internal/pipeline/modelid"

// Job asks for the new lines of the session file at Path, which a process of Session running as
// UID wrote. Agent names the session's agent, and comes back in the Result.
type Job struct {
	Session string
	Agent   string
	Path    string
	UID     int
	Kind    modelid.Kind
}

// Result reports what one read of a session file found. Models lists, in order, the models the
// new lines named that differ from the one before; Subagent is set when the file is a subagent's.
// LongLines counts lines skipped for their length.
type Result struct {
	Session   string
	Agent     string
	Models    []string
	Subagent  bool
	LongLines int
	Skipped   string
}

// Reasons a read is skipped, as Result.Skipped gives them.
const (
	SkipNotOwned   = "not_owned"
	SkipNotRegular = "not_regular"
	SkipNotLocal   = "not_local"
	SkipUnreadable = "unreadable"
)
