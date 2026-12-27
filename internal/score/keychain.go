package score

import (
	"slices"
	"strings"

	"github.com/iSerganov/dashcam/internal/event"
)

// maxLookups is how many processes the engine keeps as keychain item lookups. A lookup ends
// within a second, so the oldest is long gone when it is dropped.
const maxLookups = 64

// itemLookups are the security subcommands that read or save one keychain item. A save opens the
// keychain for reading too, and prints nothing from it.
var itemLookups = []string{"find-generic-password", "find-internet-password", "add-generic-password"}

// noteLookup keeps the process of an exec of security that reads or saves one keychain item it
// names with -s, as Claude Code, gh and other tools do with their own token. Any other exec in
// that process ends what the engine kept for it.
func (e *Engine) noteLookup(ev *event.Event, c command) {
	if ev.Kind != event.KindProcExec {
		return
	}
	e.lookups = slices.DeleteFunc(e.lookups, func(pid int) bool { return pid == ev.Proc.PID })
	if c.name != "security" || len(c.args) == 0 || !slices.Contains(itemLookups, c.args[0]) || !c.has("-s") {
		return
	}
	if len(e.lookups) == maxLookups {
		e.lookups = slices.Delete(e.lookups, 0, 1)
	}
	e.lookups = append(e.lookups, ev.Proc.PID)
}

// itemLookup reports whether ev is a keychain read by a security process that looks up or
// saves one named item. Dumping or exporting a keychain, a lookup that names no item, security -i,
// whose commands come from its input, and any other process reading a keychain file are still R01.
func (e *Engine) itemLookup(ev *event.Event) bool {
	return strings.Contains(ev.File.Path, "/Library/Keychains/") && slices.Contains(e.lookups, ev.Proc.PID)
}
