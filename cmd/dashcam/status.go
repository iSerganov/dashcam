package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
)

func newStatusCmd(a *app) *cobra.Command {
	format := outputTable
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Report whether dashcamd is recording, and the store: events, sessions, time span, disk use, chain head and the latest retention",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.status(cmd.Context(), format)
		},
	}
	cmd.Flags().Var(&format, "output", "table, json or ndjson")
	return cmd
}

// statusView is the store's state, as status prints it in JSON.
type statusView struct {
	DataDir   string                 `json:"data_dir"`
	Events    int                    `json:"events"`
	Observed  int                    `json:"observed,omitempty"`
	Sessions  int                    `json:"sessions"`
	Oldest    time.Time              `json:"oldest,omitzero"`
	Newest    time.Time              `json:"newest,omitzero"`
	DiskBytes int64                  `json:"disk_bytes"`
	ChainHead string                 `json:"chain_head,omitempty"`
	Retention *event.RetentionRecord `json:"latest_retention"`
	Notice    string                 `json:"notice,omitempty"`
	Recording recordingView          `json:"recording"`
}

func (a *app) status(ctx context.Context, format output) (err error) {
	r, err := a.openReader(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	st, err := r.Stats(ctx)
	if err != nil {
		return err
	}
	latest, bySize, err := r.Retention(ctx)
	if err != nil {
		return err
	}
	disk, err := store.DiskSize(a.dataDir)
	if err != nil {
		return err
	}
	v := statusView{
		DataDir: a.dataDir, Events: st.Events, Sessions: st.Sessions, Oldest: st.Oldest, Newest: st.Newest,
		DiskBytes: disk, ChainHead: st.Head, Retention: latest, Notice: a.sizeCapNotice(bySize),
		Recording: a.recording(),
	}
	if st.Observed != st.Events {
		v.Observed = st.Observed
	}
	if format != outputTable {
		return writeObject(a.stdout, format, v)
	}
	return writeFields(a.stdout, a.statusFields(v), a.color)
}

func (a *app) statusFields(v statusView) []field {
	events := thousands(v.Events)
	if v.Observed != 0 {
		events += " stored, " + thousands(v.Observed) + " observed"
	}
	if !v.Oldest.IsZero() {
		events += ", from " + v.Oldest.In(a.loc).Format(fullTime) + " to " + v.Newest.In(a.loc).Format(fullTime)
	}
	retention := "none yet"
	if rec := v.Retention; rec != nil {
		cause := "past the retention period"
		if rec.BySize {
			cause = "by the size cap"
		}
		segments := "segments"
		if rec.Segments == 1 {
			segments = "segment"
		}
		retention = fmt.Sprintf("%s: removed %d %s of %s (%s) %s, history from %s", rec.Time.In(a.loc).Format(fullTime),
			rec.Segments, segments, chainEvents(rec), byteSize(rec.Bytes), cause, rec.HistoryFrom.In(a.loc).Format(fullTime))
	}
	fields := []field{
		{"Data folder", []string{v.DataDir}},
		{"Events", []string{events}},
		{"Sessions", []string{thousands(v.Sessions)}},
		{"Disk use", []string{byteSize(v.DiskBytes)}},
		{"Chain head", []string{orDash(v.ChainHead)}},
		{"Last retention", []string{retention}},
	}
	if v.Notice != "" {
		fields = append(fields, field{"Notice", []string{v.Notice}})
	}
	return append(fields, a.recordingFields(v.Recording)...)
}

// sizeCapNotice says when the size cap removed history that the retention period would have
// kept, and is empty otherwise.
func (a *app) sizeCapNotice(bySize *event.RetentionRecord) string {
	retention := a.storeRetention()
	if bySize == nil || !bySize.HistoryFrom.After(a.now().Add(-retention.MaxAge)) {
		return ""
	}
	days := strconv.FormatFloat(retention.MaxAge.Hours()/24, 'f', -1, 64)
	unit := "days"
	if days == "1" {
		unit = "day"
	}
	history, events := "history", "events"
	if bySize.Chain != "" {
		level := strings.ToUpper(bySize.Chain)
		history, events = level+" history", level+" events"
	}
	return fmt.Sprintf("%s starts %s: the %s size cap removed older %s (retention is %s %s)", history,
		bySize.HistoryFrom.In(a.loc).Format(time.DateOnly), byteSize(retention.MaxBytes), events, days, unit)
}

// chainEvents names what the chain of rec holds.
func chainEvents(rec *event.RetentionRecord) string {
	if rec.Chain == "" {
		return "CRITICAL events and sessions"
	}
	return strings.ToUpper(rec.Chain) + " events"
}

// warnSizeCap writes the size-cap notice to stderr, so JSON on stdout stays whole. The notice is
// advice, so a failure to read the retention or to write it is not a failure of the command.
func (a *app) warnSizeCap(ctx context.Context, r *store.Reader) {
	_, bySize, err := r.Retention(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(a.stderr, "size-cap notice unavailable: %v\n", err)
		return
	}
	if notice := a.sizeCapNotice(bySize); notice != "" {
		_, _ = fmt.Fprintln(a.stderr, notice)
	}
}
