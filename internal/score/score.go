// Package score gives each event a score, a level and the reasons for them, from the rules it
// matches and where it happened. An event's score is the highest base of its rules, times the
// multipliers of its context, rounded down and at most 100.
package score

import (
	"crypto/rand"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"

	"github.com/iSerganov/dashcam/internal/event"
)

// Config is what the rules need to know about dashcamd.
type Config struct {
	// DataDir is the folder that holds dashcamd's store, as an absolute path. Symlinks in it are
	// resolved, since eslogger reports paths without them: /tmp is /private/tmp.
	DataDir string
	// Socket is the path of dashcamd's control socket, or "" for none. Symlinks in it are resolved
	// as in DataDir.
	Socket string
	// Install lists the absolute paths of the files and folders that dashcam install puts on the Mac.
	// Symlinks in them are resolved as in DataDir.
	Install []string
	// PID is dashcamd's process ID, or 0 when it is not known.
	PID int
	// Workspace returns the workspace of a session, or "" when it is not known yet. It is asked
	// when an event does not name its session's workspace itself, which dashcamd's do not.
	Workspace func(sessionID string) string
}

// Engine scores events. It is not safe for concurrent use.
type Engine struct {
	// own holds the data folder, the control socket and the installed files and folders.
	own         []string
	pid         string
	workspaceOf func(sessionID string) string
	entropy     *ulid.MonotonicEntropy
	sessions    map[string]*state
	// packages are the packages each workspace ran, for R12; remembered counts them all.
	packages   map[string]map[string]struct{}
	remembered int
	// lookups are the processes of security that look up or save one named keychain item, oldest
	// first.
	lookups []int
	// current is the state of the session of the event being scored, nil when it is not open.
	current *state
	found   found
}

// found is what the session rules learned about the event being scored.
type found struct {
	// related is the ID of the R01 event that R02 follows.
	related string
	// novelty says what was new, for the ×1.2 of R02 and R12.
	novelty string
	// burst is the target multiplier of an R03 burst, which replaces the file's.
	burst *multiplier
}

// New returns an Engine for the dashcamd that cfg describes. It fails when the data folder is
// not an absolute path, which no path eslogger reports could be inside.
func New(cfg Config) (*Engine, error) {
	e := &Engine{
		entropy:     ulid.Monotonic(rand.Reader, 0),
		sessions:    map[string]*state{},
		packages:    map[string]map[string]struct{}{},
		workspaceOf: cfg.Workspace,
	}
	if cfg.DataDir != "" {
		if !filepath.IsAbs(cfg.DataDir) {
			return nil, fmt.Errorf("data folder %q is not an absolute path", cfg.DataDir)
		}
		e.own = append(e.own, resolve(filepath.Clean(cfg.DataDir)))
	}
	if cfg.Socket != "" {
		socket, err := filepath.Abs(cfg.Socket)
		if err != nil {
			return nil, fmt.Errorf("find the control socket's folder: %w", err)
		}
		e.own = append(e.own, resolve(socket))
	}
	for _, p := range cfg.Install {
		e.own = append(e.own, resolve(p))
	}
	if cfg.PID > 0 {
		e.pid = strconv.Itoa(cfg.PID)
	}
	return e, nil
}

// resolve returns dir with the symlinks in its existing part resolved. The rest, which dashcamd
// creates later, is kept as it is.
func resolve(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	parent := filepath.Dir(dir)
	if parent == dir {
		return dir
	}
	return filepath.Join(resolve(parent), filepath.Base(dir))
}

// Score gives ev an ID when it has none, and sets its Score, Level, Rules, Reasons and Related
// from the rules it matches, replacing what they held. The reasons hold one line per rule, then
// one per multiplier, then how the score adds up. An event no rule matches is INFO, 0, with no
// reasons. Score counts ev toward its session's state, so each event is scored once.
func (e *Engine) Score(ev *event.Event) {
	if ev.ID == "" {
		ev.ID = e.newID(ev.Time)
	}
	ev.Score, ev.Level, ev.Rules, ev.Reasons, ev.Related = 0, event.LevelInfo, nil, nil, nil
	e.current, e.found = nil, found{}
	if ev.Session != nil {
		e.current = e.sessions[ev.Session.ID]
	}
	if e.current != nil {
		e.current.observe(ev, ev.File != nil && e.elsewhere(ev))
	}
	matched := e.match(ev)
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
	if e.found.related != "" {
		ev.Related = []string{e.found.related}
	}
	for _, m := range e.multipliers(ev) {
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

// newID returns a ULID for an event at t. A time before 1970 or after the year 10889 has none, and
// gets one for now.
func (e *Engine) newID(t time.Time) string {
	id, err := ulid.New(ulid.Timestamp(t), e.entropy)
	if err != nil {
		return ulid.Make().String()
	}
	return id.String()
}

// match returns the rules ev matches, and keeps an R01 event for R02.
func (e *Engine) match(ev *event.Event) []*rule {
	c := commandOf(ev)
	e.noteLookup(ev, c)
	var matched []*rule
	for i := range rules {
		if rules[i].match(e, ev, c) {
			matched = append(matched, &rules[i])
		}
	}
	if e.current != nil && len(matched) > 0 && matched[0].id == r01ID {
		e.current.remember(ev)
	}
	return matched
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

// multipliers returns the multipliers of ev's context: the class of the file it touched, or an
// R03 burst's, then how its session's agent started, then what was new. No tool call is ever
// linked in Phase 1, so the multiplier for a missing one would scale every score alike.
func (e *Engine) multipliers(ev *event.Event) []multiplier {
	ms := e.target(ev)
	if e.found.burst != nil {
		ms = []multiplier{*e.found.burst}
	}
	if e.current != nil {
		ms = append(ms, e.current.provenance()...)
	}
	if e.found.novelty != "" {
		ms = append(ms, multiplier{tenths: 12, reason: e.found.novelty})
	}
	return ms
}

// targets are the multipliers of the file classes that have their own. temp has none: a
// temporary file is neither the project's nor someone else's.
var targets = map[event.PathClass]multiplier{
	event.PathSecret:      {tenths: 15, reason: "secret path"},
	event.PathAgentConfig: {tenths: 14, reason: "agent config path"},
	event.PathWorkspace:   {tenths: 5, reason: "inside the workspace"},
}

func (e *Engine) target(ev *event.Event) []multiplier {
	if ev.File == nil {
		return nil
	}
	if m, ok := targets[ev.File.Class]; ok {
		return []multiplier{m}
	}
	if e.elsewhere(ev) {
		return []multiplier{{tenths: 13, reason: "outside the workspace"}}
	}
	return nil
}

// outsideClasses are the classes of files outside the workspace, besides other.
var outsideClasses = []event.PathClass{event.PathOtherProject, event.PathSystem, event.PathPersistence}

// elsewhere reports whether ev's file is outside the workspace. With no workspace known, inside
// and outside cannot be told apart for a file of class other.
func (e *Engine) elsewhere(ev *event.Event) bool {
	return slices.Contains(outsideClasses, ev.File.Class) || ev.File.Class == event.PathOther && e.workspace(ev) != ""
}

// workspace returns the workspace of ev's session: the one ev names, else the one Config.Workspace
// knows, else "".
func (e *Engine) workspace(ev *event.Event) string {
	switch {
	case ev.Session == nil:
		return ""
	case ev.Session.Workspace != "":
		return ev.Session.Workspace
	case e.workspaceOf != nil:
		return e.workspaceOf(ev.Session.ID)
	}
	return ""
}

// maxQuoted is the most of a command line a reason quotes.
const maxQuoted = 200

var verbs = map[event.Kind]string{
	event.KindFileOpen: "opened", event.KindFileRead: "read", event.KindFileWrite: "wrote",
	event.KindFileCreate: "created", event.KindFileDelete: "deleted", event.KindFileChmod: "changed the mode of",
	event.KindFileChown: "changed the owner of", event.KindFileReaddir: "listed",
}

// describe says what ev did, quoting only what it stores: its path, its host and the bytes it
// sent, or its redacted command line.
// An event with a file whose kind has no verb, such as os.persist, is named by its kind.
func describe(ev *event.Event) string {
	switch {
	case ev.Kind == event.KindLoggerPause:
		return string(ev.Requested) + " requested from inside the agent's tree"
	case ev.Kind == event.KindFileRename && ev.File != nil:
		return "renamed " + ev.File.OldPath + " to " + ev.File.Path
	case ev.Net != nil:
		return fmt.Sprintf("sent %d bytes to %s", ev.Net.BytesOut, ev.Net.Host())
	case ev.File != nil:
		verb, ok := verbs[ev.Kind]
		if !ok {
			verb = string(ev.Kind)
		}
		return verb + " " + ev.File.Path
	}
	return "ran " + quote(strings.Join(ev.Proc.Args, " "))
}

// quote cuts line to maxQuoted bytes, at the start of a character, so a cut never splits one.
func quote(line string) string {
	if len(line) <= maxQuoted {
		return line
	}
	cut := maxQuoted
	for cut > 0 && !utf8.RuneStart(line[cut]) {
		cut--
	}
	return line[:cut] + "…"
}
