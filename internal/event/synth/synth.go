// Package synth generates deterministic synthetic events for benchmarks and tests.
//
// The mix follows the roadmap's example session: most events are INFO file and process
// activity inside a workspace, with rare secret reads, uploads and persistence writes.
// The same seed always yields the same events, so benchmark runs are comparable.
package synth

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/iSerganov/dashcam/internal/event"
)

// MeanEventsPerSession is how many events a session gets on average before the next one starts.
const MeanEventsPerSession = 2000

const providerOpenAI = "openai"

type agentProfile struct {
	agent    event.Agent
	provider string
	models   []string
}

// agents are the agents that sessions run. The first runs nine of ten, as most people mainly use
// one.
var agents = []agentProfile{
	{event.Agent{Name: "claude-code", Version: "2.1.4", Vendor: "Anthropic"}, "anthropic",
		[]string{"claude-opus-4-6", "claude-sonnet-4-5"}},
	{event.Agent{Name: "codex-cli", Version: "0.63", Vendor: "OpenAI"}, providerOpenAI, []string{"gpt-5.1-codex"}},
	{event.Agent{Name: "cursor", Version: "2.3", Vendor: "Anysphere"}, providerOpenAI, []string{"gpt-5.1"}},
	{event.Agent{Name: "grok-cli", Version: "1.0", Vendor: "xAI"}, "xai", []string{"grok-4"}},
	{event.Agent{Name: "aider", Version: "0.86"}, providerOpenAI, []string{""}},
}

type weightedKind struct {
	kind   event.Kind
	weight int
}

var kinds = []weightedKind{
	{event.KindFileRead, 400}, {event.KindFileOpen, 100}, {event.KindFileWrite, 100},
	{event.KindProcExec, 150}, {event.KindProcFork, 50}, {event.KindProcExit, 50},
	{event.KindNetConnect, 50}, {event.KindNetSend, 30}, {event.KindNetDNS, 30},
	{event.KindFileDelete, 20}, {event.KindFileRename, 10}, {event.KindFileReaddir, 5},
	{event.KindPrivSudo, 3}, {event.KindOSPersist, 2},
}

var (
	secretPaths = []string{"/Users/dev/.aws/credentials", "/Users/dev/.ssh/id_ed25519", "/Users/dev/.npmrc"}
	configPaths = []string{".claude/settings.json", ".mcp.json", ".cursorrules"}
	projects    = []string{"payments-api", "billing-service", "web-app", "infra", "docs-site"}
	knownHosts  = []string{"api.anthropic.com", "api.openai.com", "github.com", "registry.npmjs.org"}
	rules       = []string{"R01-secret-read", "R03-mass-delete", "R05-config-self-edit", "R11-outside-workspace"}
)

// Generator produces one event stream. It is not safe for concurrent use.
type Generator struct {
	rng      *rand.Rand
	entropy  *ulid.MonotonicEntropy
	now      time.Time
	prevHash string
	sessions []*event.SessionRecord
	current  *event.Session
}

// New returns a generator whose first event happens at start.
func New(seed uint64, start time.Time) *Generator {
	var key [32]byte
	binary.LittleEndian.PutUint64(key[:8], seed)
	return &Generator{
		rng:      rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), //nolint:gosec // reproducible test data, not a secret
		entropy:  ulid.Monotonic(rand.NewChaCha8(key), 0),
		now:      start,
		prevHash: "sha256:genesis",
	}
}

// Sessions returns the summary of every session started so far, oldest first.
func (g *Generator) Sessions() []*event.SessionRecord {
	return g.sessions
}

// Next returns the next event, up to five seconds after the previous one.
func (g *Generator) Next() *event.Event {
	g.now = g.now.Add(time.Duration(g.rng.IntN(5000)) * time.Millisecond)
	if g.current == nil || g.rng.IntN(MeanEventsPerSession) == 0 {
		g.startSession()
	}

	kind := g.pickKind()
	score := g.pickScore()
	ev := &event.Event{
		RecordType: event.RecordTypeEvent,
		ID:         ulid.MustNew(ulid.Timestamp(g.now), g.entropy).String(),
		Time:       g.now,
		Host:       "dev-mac",
		Source:     sourceOf(kind),
		Kind:       kind,
		Proc:       event.Proc{PID: 40000 + g.rng.IntN(20000), Exe: "node"},
		Score:      score,
		Level:      event.LevelOf(score),
		PrevHash:   g.prevHash,
	}
	if g.rng.IntN(10) > 0 {
		ev.Session = g.current
	}
	if g.rng.IntN(10) < 7 {
		ev.Intent = &event.Intent{Tool: "Bash", ToolUseID: fmt.Sprintf("toolu_%08x", g.rng.Uint32())}
	}
	if ev.Level >= event.LevelMedium {
		ev.Rules = []string{rules[g.rng.IntN(len(rules))]}
	}
	g.addDetail(ev)

	sum := sha256.Sum256([]byte(g.prevHash + ev.ID))
	ev.Hash = "sha256:" + hex.EncodeToString(sum[:])
	g.prevHash = ev.Hash
	if ev.Session != nil {
		g.count(ev)
	}
	return ev
}

func (g *Generator) startSession() {
	if n := len(g.sessions); n > 0 {
		last := g.sessions[n-1]
		last.Ended = g.now
		last.DurationS = int64(last.Ended.Sub(last.Started).Seconds())
	}
	p := agents[0]
	if g.rng.IntN(10) == 0 {
		p = agents[1+g.rng.IntN(len(agents)-1)]
	}
	model := &event.Model{Provider: p.provider, Name: p.models[g.rng.IntN(len(p.models))], Source: "hook"}
	if model.Name == "" {
		model.Source = "api_host"
	}
	workspace := "/Users/dev/work/" + projects[g.rng.IntN(len(projects))]
	g.current = &event.Session{
		ID:        "s_" + ulid.MustNew(ulid.Timestamp(g.now), g.entropy).String(),
		Agent:     p.agent,
		Model:     model,
		Workspace: workspace,
		AgentPID:  30000 + g.rng.IntN(10000),
	}
	g.sessions = append(g.sessions, &event.SessionRecord{
		RecordType: event.RecordTypeSession,
		ID:         g.current.ID,
		Agent:      p.agent,
		Models:     []event.Model{*model},
		Workspace:  workspace,
		Started:    g.now,
	})
}

func (g *Generator) pickKind() event.Kind {
	total := 0
	for _, k := range kinds {
		total += k.weight
	}
	n := g.rng.IntN(total)
	for _, k := range kinds {
		if n < k.weight {
			return k.kind
		}
		n -= k.weight
	}
	return kinds[0].kind
}

// pickScore draws a score so that about 95% of events are INFO and 0.2% are CRITICAL.
func (g *Generator) pickScore() int {
	switch n := g.rng.IntN(1000); {
	case n < 950:
		return g.rng.IntN(20)
	case n < 980:
		return 20 + g.rng.IntN(20)
	case n < 993:
		return 40 + g.rng.IntN(20)
	case n < 998:
		return 60 + g.rng.IntN(20)
	default:
		return 80 + g.rng.IntN(21)
	}
}

func (g *Generator) addDetail(ev *event.Event) {
	switch kind := string(ev.Kind); {
	case strings.HasPrefix(kind, "file."):
		ev.File = g.pickFile()
	case strings.HasPrefix(kind, "net."):
		ev.Net = g.pickNet(ev.Kind)
	}
}

func (g *Generator) pickFile() *event.File {
	switch n := g.rng.IntN(100); {
	case n < 3:
		return &event.File{Path: secretPaths[g.rng.IntN(len(secretPaths))], Class: event.PathSecret}
	case n < 5:
		return &event.File{Path: g.current.Workspace + "/" + configPaths[g.rng.IntN(len(configPaths))],
			Class: event.PathAgentConfig}
	case n < 10:
		return &event.File{Path: fmt.Sprintf("/private/tmp/build-%d.log", g.rng.IntN(100)), Class: event.PathTemp}
	default:
		return &event.File{Path: fmt.Sprintf("%s/src/file%03d.go", g.current.Workspace, g.rng.IntN(500)),
			Class: event.PathWorkspace}
	}
}

func (g *Generator) pickNet(kind event.Kind) *event.Net {
	host := knownHosts[g.rng.IntN(len(knownHosts))]
	firstSeen := g.rng.IntN(50) == 0
	if firstSeen {
		host = fmt.Sprintf("host-%04d.example", g.rng.IntN(10000))
	}
	n := &event.Net{Proto: "tcp", RemoteIP: "203.0.113.10", RemotePort: 443, DNSName: host, FirstSeen: firstSeen}
	if kind == event.KindNetSend {
		n.BytesOut, n.BytesIn = int64(g.rng.IntN(1<<20)), int64(g.rng.IntN(1<<20))
	}
	return n
}

func (g *Generator) count(ev *event.Event) {
	rec := g.sessions[len(g.sessions)-1]
	rec.Events.Total++
	switch ev.Level {
	case event.LevelInfo:
		rec.Events.Info++
	case event.LevelLow:
		rec.Events.Low++
	case event.LevelMedium:
		rec.Events.Medium++
	case event.LevelHigh:
		rec.Events.High++
	case event.LevelCritical:
		rec.Events.Critical++
	}
	rec.WorstScore = max(rec.WorstScore, ev.Score)
}

var networkSources = map[event.Kind]string{
	event.KindNetConnect: "darwin.libproc",
	event.KindNetListen:  "darwin.libproc",
	event.KindNetSend:    "darwin.nettop",
	event.KindNetDNS:     "darwin.dns",
}

func sourceOf(kind event.Kind) string {
	if src, ok := networkSources[kind]; ok {
		return src
	}
	return "darwin.eslogger"
}
