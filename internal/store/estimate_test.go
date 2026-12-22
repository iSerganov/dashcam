package store

import (
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

func (s *RetainSuite) TestWarningSaysWhenINFOOrLOWIsKeptLongerThanADay() {
	with := func(r Retention, periods map[event.Level]time.Duration) Retention {
		for level, period := range periods {
			r.LevelAge[level] = period
		}
		return r
	}
	big := DefaultRetention
	big.MaxBytes = 20 << 30
	short := DefaultRetention
	short.MaxAge = 3 * day
	small := DefaultRetention
	small.MaxBytes = 50 << 20
	cases := []struct {
		name string
		r    Retention
		want string
	}{
		{name: "the defaults need no warning", r: DefaultRetention},
		{name: "a longer MEDIUM period needs none", r: with(DefaultRetention, map[event.Level]time.Duration{event.LevelMedium: 14 * day})},
		{
			name: "INFO kept two weeks passes the cap",
			r:    with(DefaultRetention, map[event.Level]time.Duration{event.LevelInfo: 14 * day}),
			want: "keeping INFO events 14 days can take about 7.7 GB at 50 events a second for 8 hours a day; " +
				"the 2.5 GiB size cap removes the oldest INFO events first, so raise the size cap to keep them",
		},
		{
			name: "a cap under 1 GiB is named in MiB",
			r:    with(small, map[event.Level]time.Duration{event.LevelInfo: 14 * day}),
			want: "keeping INFO events 14 days can take about 7.7 GB at 50 events a second for 8 hours a day; " +
				"the 50 MiB size cap removes the oldest INFO events first, so raise the size cap to keep them",
		},
		{
			name: "LOW kept a week fits the cap",
			r:    with(DefaultRetention, map[event.Level]time.Duration{event.LevelLow: 7 * day}),
			want: "keeping LOW events 7 days can take about 0.8 GB at 50 events a second for 8 hours a day, " +
				"within the 2.5 GiB size cap",
		},
		{
			name: "INFO and LOW kept 36 hours fit a larger cap",
			r:    with(big, map[event.Level]time.Duration{event.LevelInfo: 36 * time.Hour, event.LevelLow: 36 * time.Hour}),
			want: "keeping INFO events 36 hours and LOW events 36 hours can take about 0.9 GB at 50 events a second " +
				"for 8 hours a day, within the 20 GiB size cap",
		},
		{
			name: "a period longer than the main retention counts as the main retention",
			r:    with(short, map[event.Level]time.Duration{event.LevelInfo: 14 * day}),
			want: "keeping INFO events 3 days can take about 1.7 GB at 50 events a second for 8 hours a day, " +
				"within the 2.5 GiB size cap",
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, c.r.Warning())
		})
	}
}

func (s *RetainSuite) TestTheDefaultsFitInLessThan3GB() {
	s.Less(DefaultRetention.Estimate(), int64(3e9))
	s.Less(DefaultRetention.MaxBytes, int64(3e9))
}

func (s *RetainSuite) TestStringNamesEachLevelsPeriodAndTheCap() {
	small := DefaultRetention
	small.MaxBytes = 500 << 20
	const periods = "INFO 24 hours, LOW 24 hours, MEDIUM 7 days, HIGH 14 days, CRITICAL and sessions 14 days"
	cases := []struct {
		name string
		r    Retention
		want string
	}{
		{name: "the defaults name a cap in GiB", r: DefaultRetention, want: periods + ", within 2.5 GiB"},
		{name: "a cap under 1 GiB is named in MiB", r: small, want: periods + ", within 500 MiB"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, c.r.String())
		})
	}
}
