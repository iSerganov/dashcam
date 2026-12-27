// Package health holds the file dashcamd rewrites every few seconds to say how recording goes.
// dashcam reads it for its status, and for the retention dashcamd uses.
package health

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
)

// FileName is the health file's name in the data folder.
const FileName = "dashcamd.json"

// ErrNoFile is returned by Read when dashcamd has never written the file.
var ErrNoFile = errors.New("health: dashcamd has not written its health file")

// File is what dashcamd last reported.
type File struct {
	PID int `json:"pid"`
	// Version is dashcamd's version.
	Version string    `json:"version,omitempty"`
	Started time.Time `json:"started"`
	Written time.Time `json:"written"`
	// Stopped is when dashcamd stopped cleanly; zero while it runs, or after it was killed.
	Stopped time.Time `json:"stopped,omitzero"`
	// Paused is nil unless recording is paused.
	Paused *Paused `json:"paused,omitempty"`
	// Refused counts the requests to pause or resume that were refused, by reason, such as
	// "agent_tree".
	Refused   map[string]int64 `json:"refused_requests,omitempty"`
	Collector Collector        `json:"collector"`
	// Network is nil when dashcamd ran before network recording existed.
	Network *Network `json:"network,omitempty"`
	// Hashes is nil when dashcamd does not hash written files.
	Hashes *Hashes `json:"hashes,omitempty"`
	// Models is nil when dashcamd does not read session files.
	Models    *Models   `json:"models,omitempty"`
	Filter    Filter    `json:"filter"`
	Retention Retention `json:"retention"`
	// LastBatch is when events were last written to the store.
	LastBatch time.Time `json:"last_batch,omitzero"`
}

// Paused says who paused recording, when, and until when, zero for until resumed.
type Paused struct {
	By    event.PausedBy `json:"by"`
	UID   uint32         `json:"uid"`
	Since time.Time      `json:"since"`
	Until time.Time      `json:"until,omitzero"`
}

// Collector is the state and the counts of the process that reads the OS events, eslogger on
// macOS.
type Collector struct {
	State string `json:"state"`
	// EventsPerSec is the rate of decoded events since the file was last written.
	EventsPerSec float64 `json:"events_per_sec"`
	Lines        int64   `json:"lines"`
	Events       int64   `json:"events"`
	Skipped      int64   `json:"skipped"`
	DecodeErrors int64   `json:"decode_errors"`
	// Dropped counts the events the OS dropped before the collector read them, the latest at
	// LastDropped.
	Dropped     int64     `json:"dropped"`
	LastDropped time.Time `json:"last_dropped,omitzero"`
	Restarts    int64     `json:"restarts"`
	LastLine    time.Time `json:"last_line,omitzero"`
	// Missing lists the wanted events this macOS does not offer.
	Missing []string `json:"missing,omitempty"`
}

// Network states.
const (
	NetworkRecording = "recording"
	NetworkDegraded  = "degraded"
	// NetworkOff means dashcamd was started with --no-network, or cannot record the network on
	// this system.
	NetworkOff = "off"
)

// Network is the state and the counts of network recording. Nothing in it names a host, an
// address or a port.
type Network struct {
	State string `json:"state"`
	// Problems says what is missing when the state is degraded.
	Problems []string `json:"problems,omitempty"`
	// Flows is how many flows are followed now.
	Flows    int   `json:"flows"`
	Connects int64 `json:"connects"`
	// Dropped counts the net.connect events left out over the per-process cap.
	Dropped int64 `json:"dropped"`
	// Untracked counts the sockets seen while the flow table was full.
	Untracked      int64 `json:"untracked"`
	NettopRestarts int64 `json:"nettop_restarts"`
	DNSInterfaces  int   `json:"dns_interfaces"`
	// Names is how many addresses have a name now.
	Names int `json:"names"`
}

// Hashes counts the written files hashed, and those left unhashed by reason, such as "busy".
type Hashes struct {
	Hashed  int64            `json:"hashed"`
	Skipped map[string]int64 `json:"skipped,omitempty"`
	// Diffed counts the written workspace files whose lines were counted, and DiffSkipped those
	// left without a count, by reason, such as "no_repo".
	Diffed      int64            `json:"diffed,omitempty"`
	DiffSkipped map[string]int64 `json:"diff_skipped,omitempty"`
}

// Models counts the session files followed for their model, the models they named, the reads
// skipped by reason, such as "not_owned" or "busy", and the lines too long to read. Nothing in it
// names a file or a model.
type Models struct {
	Files     int              `json:"files"`
	Detected  int64            `json:"detected"`
	Skipped   map[string]int64 `json:"skipped,omitempty"`
	LongLines int64            `json:"long_lines,omitempty"`
}

// Filter counts the events the agent process-tree filter kept and dropped.
type Filter struct {
	Kept    int64 `json:"kept"`
	Dropped int64 `json:"dropped"`
	Tracked int   `json:"tracked"`
}

// Retention is the retention dashcamd applies. LevelAgeSeconds holds the period of each level
// below CRITICAL that has one of its own, by the level's name.
type Retention struct {
	MaxAgeSeconds   int64            `json:"max_age_seconds"`
	LevelAgeSeconds map[string]int64 `json:"level_age_seconds,omitempty"`
	MaxBytes        int64            `json:"max_bytes"`
}

// RetentionOf returns r as the health file stores it.
func RetentionOf(r store.Retention) Retention {
	out := Retention{MaxAgeSeconds: int64(r.MaxAge / time.Second), MaxBytes: r.MaxBytes}
	for level, age := range r.LevelAge {
		if age > 0 {
			if out.LevelAgeSeconds == nil {
				out.LevelAgeSeconds = map[string]int64{}
			}
			out.LevelAgeSeconds[event.Level(level).String()] = int64(age / time.Second)
		}
	}
	return out
}

// Store returns r as the store takes it. A level the file gives no period keeps its events as long
// as the main chain, as dashcamd did before the levels had periods of their own.
func (r Retention) Store() store.Retention {
	out := store.Retention{MaxAge: time.Duration(r.MaxAgeSeconds) * time.Second, MaxBytes: r.MaxBytes}
	for level := range out.LevelAge {
		out.LevelAge[level] = time.Duration(r.LevelAgeSeconds[event.Level(level).String()]) * time.Second
	}
	return out
}

// Write replaces the health file in dataDir. It writes a temp file and renames it, so a reader
// never sees half a file.
func Write(dataDir string, f *File) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dataDir, FileName+".*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(append(data, '\n'))
	err = errors.Join(err, tmp.Chmod(0o640), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dataDir, FileName))
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return nil
}

// Read returns the health file in dataDir, or ErrNoFile.
func Read(dataDir string) (File, error) {
	data, err := os.ReadFile(filepath.Clean(filepath.Join(dataDir, FileName)))
	if errors.Is(err, os.ErrNotExist) {
		return File{}, ErrNoFile
	}
	if err != nil {
		return File{}, err
	}
	var f File
	err = json.Unmarshal(data, &f)
	return f, err
}
