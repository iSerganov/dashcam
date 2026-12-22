package store

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

// The workload Estimate assumes: 50 stored events a second, the target, for 8 hours a day, at
// 393 bytes each in the index and the compressed segments, as make bench.size measures.
const (
	EstimateRate  = 50
	EstimateHours = 8
	eventBytes    = 393
)

// levelShares is the part of the events at each level, indexed by level: the synthetic mix make
// bench.size writes, with about 1 in 100 events above LOW.
var levelShares = [...]float64{0.95, 0.03, 0.013, 0.005, 0.002}

// Estimate returns the bytes the store reaches once every level holds its full period, at
// EstimateRate events a second for EstimateHours hours a day, before the size cap.
func (r Retention) Estimate() int64 {
	perDay := float64(EstimateRate*EstimateHours*3600) * eventBytes
	var days float64
	for level, share := range levelShares {
		days += share * r.Period(chains[level]).Hours() / 24
	}
	return int64(perDay * days)
}

// Warning returns what to tell the user when r keeps INFO or LOW events longer than 24 hours,
// which takes most of the disk the store uses, and "" otherwise.
func (r Retention) Warning() string {
	var long []string
	for _, level := range []event.Level{event.LevelInfo, event.LevelLow} {
		if period := r.Period(chains[level]); period > 24*time.Hour {
			long = append(long, level.String()+" events "+periodText(period))
		}
	}
	if len(long) == 0 {
		return ""
	}
	estimate := r.Estimate()
	msg := fmt.Sprintf("keeping %s can take about %s GB at %d events a second for %d hours a day",
		strings.Join(long, " and "), oneDecimal(float64(estimate)/1e9), EstimateRate, EstimateHours)
	if estimate <= r.MaxBytes {
		return msg + ", within the " + gibText(r.MaxBytes) + " size cap"
	}
	return msg + "; the " + gibText(r.MaxBytes) + " size cap removes the oldest INFO events first, so raise " +
		"the size cap to keep them"
}

// String names the period of each level and the size cap, as in "INFO 24 hours, ..., within 2.5 GiB".
func (r Retention) String() string {
	parts := make([]string, 0, len(chains))
	for level := range levelShares {
		name := event.Level(level).String()
		if chains[level] == mainChain {
			name += " and sessions"
		}
		parts = append(parts, name+" "+periodText(r.Period(chains[level])))
	}
	return strings.Join(parts, ", ") + ", within " + gibText(r.MaxBytes)
}

// periodText says d in whole days when it is more than one, else in hours.
func periodText(d time.Duration) string {
	n, unit := int64(d/time.Hour), "hour"
	if d%(24*time.Hour) == 0 && d > 24*time.Hour {
		n, unit = n/24, "day"
	}
	if n != 1 {
		unit += "s"
	}
	return strconv.FormatInt(n, 10) + " " + unit
}

func gibText(n int64) string {
	return oneDecimal(float64(n)/(1<<30)) + " GiB"
}

// oneDecimal writes x rounded to one decimal, without a trailing ".0".
func oneDecimal(x float64) string {
	return strconv.FormatFloat(math.Round(x*10)/10, 'f', -1, 64)
}
