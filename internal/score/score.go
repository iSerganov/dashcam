// Package score gives each event a score, a level and the reasons for them, from the rules it
// matches and where it happened. An event's score is the highest base of its rules, times the
// multipliers of its context, rounded down and at most 100.
package score

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/iSerganov/dashcam/internal/event"
)

// Config is what the rules need to know about dashcamd.
type Config struct {
	// DataDir is the folder that holds dashcamd's store.
	DataDir string
	// PID is dashcamd's process ID, or 0 when it is not known.
	PID int
}

// Engine scores events. It is not safe for concurrent use.
type Engine struct {
	dataDir string
	pid     string
}

// New returns an Engine for the dashcamd that cfg describes.
func New(cfg Config) *Engine {
	e := &Engine{dataDir: path.Clean(cfg.DataDir)}
	if cfg.DataDir == "" {
		e.dataDir = ""
	}
	if cfg.PID > 0 {
		e.pid = strconv.Itoa(cfg.PID)
	}
	return e
}

// Score sets ev's Score, Level, Rules and Reasons from the rules it matches. The reasons hold one
// line per rule, then one per multiplier, then how the score adds up. An event no rule matches
// is left as it is: INFO, 0, with no reasons.
func (e *Engine) Score(ev *event.Event) {
	var matched []*rule
	for i := range rules {
		if rules[i].match(e, ev) {
			matched = append(matched, &rules[i])
		}
	}
	if len(matched) == 0 {
		return
	}
	did := describe(ev)
	for _, r := range matched {
		ev.Rules = append(ev.Rules, r.id)
		ev.Reasons = append(ev.Reasons, fmt.Sprintf("%s: %s (base %d)", r.id, did, r.base))
	}
	best := slices.MaxFunc(matched, func(a, b *rule) int { return a.base - b.base })
	num, den, sum := best.base, 1, strconv.Itoa(best.base)
	for _, m := range multipliers(ev) {
		ev.Reasons = append(ev.Reasons, m.reason+" ×"+m.text())
		num, den, sum = num*m.tenths, den*10, sum+" × "+m.text()
	}
	ev.Score = event.ClampScore(num / den)
	if num/den > event.MaxScore {
		sum += ", capped at " + strconv.Itoa(event.MaxScore)
	}
	ev.Reasons = append(ev.Reasons, fmt.Sprintf("score %d = %s", ev.Score, sum))
	ev.Level = event.LevelOf(ev.Score)
}

// multiplier scales a score by tenths/10, so that 65 × 1.4 is 91 exactly, not 90.99… rounded
// down.
type multiplier struct {
	tenths int
	reason string
}

func (m multiplier) text() string {
	return strconv.Itoa(m.tenths/10) + "." + strconv.Itoa(m.tenths%10)
}

// multipliers returns the multipliers of ev's context. In Phase 1 that is the class of the file
// an event touched: no tool call is ever linked yet, so the multiplier for a missing one would
// scale every score alike.
func multipliers(ev *event.Event) []multiplier {
	if ev.File == nil {
		return nil
	}
	switch ev.File.Class {
	case event.PathSecret:
		return []multiplier{{15, "secret path"}}
	case event.PathAgentConfig:
		return []multiplier{{14, "agent config path"}}
	case event.PathWorkspace:
		return []multiplier{{5, "inside the workspace"}}
	case event.PathOtherProject, event.PathSystem, event.PathPersistence:
		return []multiplier{{13, "outside the workspace"}}
	case event.PathOther:
		// With no workspace known, inside and outside cannot be told apart.
		if hasWorkspace(ev) {
			return []multiplier{{13, "outside the workspace"}}
		}
	case event.PathTemp:
		// A temporary file is neither the project's nor someone else's.
	}
	return nil
}

func hasWorkspace(ev *event.Event) bool {
	return ev.Session != nil && ev.Session.Workspace != ""
}

// maxQuoted is the most of a command line a reason quotes.
const maxQuoted = 200

var verbs = map[event.Kind]string{
	event.KindFileOpen: "opened", event.KindFileRead: "read", event.KindFileWrite: "wrote",
	event.KindFileCreate: "created", event.KindFileDelete: "deleted", event.KindFileChmod: "changed the mode of",
	event.KindFileChown: "changed the owner of", event.KindFileReaddir: "listed",
}

// describe says what ev did, quoting only what it stores: its path or its redacted command line.
func describe(ev *event.Event) string {
	switch {
	case ev.Kind == event.KindFileRename && ev.File != nil:
		return "renamed " + ev.File.OldPath + " to " + ev.File.Path
	case ev.File != nil:
		return verbs[ev.Kind] + " " + ev.File.Path
	case ev.Kind == event.KindPrivSudo && ev.Priv != nil:
		return "ran " + quote(ev.Priv.Command) + " with sudo"
	}
	return "ran " + quote(strings.Join(ev.Proc.Args, " "))
}

func quote(line string) string {
	if len(line) > maxQuoted {
		line = line[:maxQuoted] + "…"
	}
	return line
}
