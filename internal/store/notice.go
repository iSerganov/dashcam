package store

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/bytesize"
	"github.com/iSerganov/dashcam/internal/event"
)

// SizeCapNotices says, for each chain in cuts, when the size cap of r removed history that the
// chain's retention period would still keep at now. Dates are in loc.
func SizeCapNotices(cuts []event.RetentionRecord, r Retention, now time.Time, loc *time.Location) []string {
	var notices []string
	for i := range cuts {
		if period := r.Period(cuts[i].Chain); cuts[i].HistoryFrom.After(now.Add(-period)) {
			notices = append(notices, sizeCapNotice(&cuts[i], period, r.MaxBytes, loc))
		}
	}
	return notices
}

// sizeCapNotice says that the size cap of maxBytes removed the history of bySize's chain from
// before its HistoryFrom, which the chain's period would have kept.
func sizeCapNotice(bySize *event.RetentionRecord, period time.Duration, maxBytes int64, loc *time.Location) string {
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
		bySize.HistoryFrom.In(loc).Format(time.DateOnly), bytesize.Format(maxBytes), events, days, unit)
}
