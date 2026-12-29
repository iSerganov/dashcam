package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/merge"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/pipeline/summary"
)

// chainBytes is what a stored line adds beyond the event: the prev_hash and hash fields, each a
// "sha256:" and 64 hex digits.
const chainBytes = len(`,"prev_hash":"sha256:","hash":"sha256:"`) + 2*64

// stage is how much one trimming step leaves: the events to store and their size as NDJSON,
// before compression.
type stage struct {
	name          string
	events, bytes int64
}

// trim measures what the trimming steps leave of an agent session, with the recorder's own tree, merger and summary tracker, so the numbers are
// dashcamd's. The steps that need the path classifier (the noise prefixes and the per-process
// cap) belong to M8 and are not measured.
type trim struct {
	tree      *proctree.Tree
	merger    *merge.Merger
	summaries *summary.Tracker

	trees, folders, merged stage
	summaryRecords         int
	lastSecond             int64
}

func newTrim(agents []string) *trim {
	return &trim{
		tree: proctree.New(agents), merger: merge.New(merge.DefaultWindow), summaries: summary.New(),
		trees:   stage{name: "events of agent trees (unmodified closes already skipped)"},
		folders: stage{name: "and folder opens not stored"},
		merged:  stage{name: "and repeated reads merged"},
	}
}

// seed tracks the agents already running, from `ps -axo pid=,ppid=,comm=` output.
func (t *trim) seed(ps io.Reader) {
	var running []proctree.Proc
	for line := range strings.Lines(string(mustRead(ps))) {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, errPID := strconv.Atoi(fields[0])
		ppid, errPPID := strconv.Atoi(fields[1])
		if errPID != nil || errPPID != nil {
			continue
		}
		running = append(running, proctree.Proc{PID: pid, PPID: ppid, Name: filepath.Base(strings.Join(fields[2:], " "))})
	}
	t.tree.Seed(running)
}

func mustRead(r io.Reader) []byte {
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	return buf.Bytes()
}

// add decodes one eslogger line and counts it through each step.
func (t *trim) add(line []byte) {
	rec, stored, err := eslogger.Decode(line)
	if err != nil || !stored {
		return
	}
	t.addRecord(&rec)
}

func (t *trim) addRecord(rec *collect.Record) {
	att, keep := t.tree.Keep(rec)
	t.tree.Changes()
	if !keep {
		return
	}
	ev := &rec.Event
	ev.Session = &event.Session{ID: att.SessionID, Agent: att.Agent, AgentPID: att.AgentPID}
	ev.Proc.Lineage = att.Lineage
	t.trees.add(sizeOf(ev))
	if sec := ev.Time.Unix(); sec != t.lastSecond {
		t.lastSecond = sec
		t.release(t.merger.Due(ev.Time))
	}
	isRead := ev.Kind == event.KindFileRead
	if isRead && rec.Directory {
		t.summaries.Directory(ev)
		return
	}
	t.folders.add(sizeOf(ev))
	ready, merged := t.merger.Add(ev)
	if isRead {
		t.summaries.Read(ev)
	}
	if merged {
		t.summaries.Merged(ev)
	}
	t.release(ready)
}

// release counts the events the merger lets go: each is stored once, with its final count.
func (t *trim) release(events []*event.Event) {
	for _, ev := range events {
		t.merged.add(sizeOf(ev))
	}
}

func (s *stage) add(size int64) {
	s.events++
	s.bytes += size
}

// finish releases what the merger still holds and counts the summary records.
func (t *trim) finish() {
	t.release(t.merger.Flush())
	t.summaryRecords = len(t.summaries.Flush())
}

func sizeOf(ev *event.Event) int64 {
	data, err := json.Marshal(ev)
	if err != nil {
		return 0
	}
	return int64(len(data) + chainBytes + 1)
}

// report prints, for each step, the events stored per second and the megabytes stored per hour
// before compression. It holds counts only.
func (t *trim) report(w io.Writer, elapsed time.Duration) {
	secs := elapsed.Seconds()
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	_, _ = fmt.Fprintln(tw, "TRIMMING STEP\tEVENTS\tPER SEC\tMB PER HOUR\t")
	for _, s := range []stage{t.trees, t.folders, t.merged} {
		_, _ = fmt.Fprintf(tw, "%s\t%d\t%.1f\t%.1f\t\n", s.name, s.events, float64(s.events)/secs, float64(s.bytes)/secs*3600/1e6)
	}
	_ = tw.Flush()
	_, _ = fmt.Fprintf(w, "plus %d summary records for the minutes that left reads out\n", t.summaryRecords)
	_, _ = fmt.Fprintln(w, "not measured: the noise-prefix list and the per-process cap (M8, they need the path classifier)")
}
