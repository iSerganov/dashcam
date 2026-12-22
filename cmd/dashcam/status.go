package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/bytesize"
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
	Notices   []string               `json:"notices,omitempty"`
	// Settings and Warning come from the retention dashcamd applies, or the default.
	Settings  string        `json:"retention_settings"`
	Warning   string        `json:"warning,omitempty"`
	Recording recordingView `json:"recording"`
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
	latest, cuts, err := r.Retention(ctx)
	if err != nil {
		return err
	}
	disk, err := store.DiskSize(a.dataDir)
	if err != nil {
		return err
	}
	settings := a.storeRetention()
	v := statusView{
		DataDir: a.dataDir, Events: st.Events, Sessions: st.Sessions, Oldest: st.Oldest, Newest: st.Newest,
		DiskBytes: disk, ChainHead: st.Head, Retention: latest, Notices: a.sizeCapNotices(cuts),
		Settings: settings.String(), Warning: settings.Warning(), Recording: a.recording(),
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
			rec.Segments, segments, chainEvents(rec), bytesize.Format(rec.Bytes), cause, rec.HistoryFrom.In(a.loc).Format(fullTime))
	}
	fields := []field{
		{"Data folder", []string{v.DataDir}},
		{"Events", []string{events}},
		{"Sessions", []string{thousands(v.Sessions)}},
		{"Disk use", []string{bytesize.Format(v.DiskBytes)}},
		{"Chain head", []string{orDash(v.ChainHead)}},
		{"Retention", []string{v.Settings}},
		{"Last retention", []string{retention}},
	}
	if len(v.Notices) > 0 {
		fields = append(fields, field{"Notice", v.Notices})
	}
	if v.Warning != "" {
		fields = append(fields, field{"Warning", []string{v.Warning}})
	}
	return append(fields, a.recordingFields(v.Recording)...)
}

// sizeCapNotices says, for each chain in cuts, when the size cap removed history that the chain's
// retention period would have kept.
func (a *app) sizeCapNotices(cuts []event.RetentionRecord) []string {
	retention := a.storeRetention()
	var notices []string
	for i := range cuts {
		if period := retention.Period(cuts[i].Chain); cuts[i].HistoryFrom.After(a.now().Add(-period)) {
			notices = append(notices, a.sizeCapNotice(&cuts[i], period, retention.MaxBytes))
		}
	}
	return notices
}

// sizeCapNotice says that the size cap of maxBytes removed the history of bySize's chain from
// before its HistoryFrom, which the chain's period would have kept.
func (a *app) sizeCapNotice(bySize *event.RetentionRecord, period time.Duration, maxBytes int64) string {
	days := strconv.FormatFloat(period.Hours()/24, 'f', -1, 64)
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
		bySize.HistoryFrom.In(a.loc).Format(time.DateOnly), bytesize.Format(maxBytes), events, days, unit)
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
	_, cuts, err := r.Retention(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(a.stderr, "size-cap notice unavailable: %v\n", err)
		return
	}
	for _, notice := range a.sizeCapNotices(cuts) {
		_, _ = fmt.Fprintln(a.stderr, notice)
	}
}
