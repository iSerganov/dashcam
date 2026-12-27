package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
)

const (
	sizeFlag = "--retention-size"
	daysFlag = "--retention-days"
	infoFlag = "--retention-info"
)

type FlagsSuite struct {
	suite.Suite
}

func TestFlagsSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(FlagsSuite))
}

func (s *FlagsSuite) TestFlagsSetTheConfig() {
	cases := []struct {
		name string
		args []string
		want config
	}{
		{"no flags give the defaults", nil, config{
			dataDir: store.DefaultDataDir, agents: defaultAgents,
			retention: store.DefaultRetention, timing: defaultTiming, socket: control.Path,
		}},
		{"every flag is read, and agent names are trimmed", []string{
			"--data-dir", "/tmp/dc", "--eslogger", "/tmp/fake", "--agents", "claude, codex,,",
			daysFlag, "3", sizeFlag, "500MiB", "--socket", "/tmp/dc.sock",
		}, config{
			dataDir: "/tmp/dc", eslogger: "/tmp/fake", agents: []string{claude, "codex"}, socket: "/tmp/dc.sock",
			retention: store.Retention{MaxAge: 3 * 24 * time.Hour, LevelAge: store.DefaultRetention.LevelAge, MaxBytes: 500 << 20},
			timing:    defaultTiming,
		}},
		{"each level's period is read in hours or days, and the size in a decimal unit", []string{
			infoFlag, "36h", "--retention-low", "2d", "--retention-medium", "10d", "--retention-high", "14d",
			sizeFlag, "2.5GiB",
		}, config{
			dataDir: store.DefaultDataDir, agents: defaultAgents, timing: defaultTiming, socket: control.Path,
			retention: store.Retention{
				MaxAge:   14 * 24 * time.Hour,
				LevelAge: [event.LevelCritical]time.Duration{36 * time.Hour, 48 * time.Hour, 10 * 24 * time.Hour, 14 * 24 * time.Hour},
				MaxBytes: 5 << 29,
			},
		}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			cfg, err := parseFlags(c.args)
			s.Require().NoError(err)
			s.Equal(c.want, cfg)
		})
	}
}

func (s *FlagsSuite) TestBadFlagsAreRefused() {
	cases := []struct {
		name string
		args []string
	}{
		{"zero retention days", []string{daysFlag, "0"}},
		{"a decimal size unit", []string{sizeFlag, "20GB"}},
		{"a size in exponent form", []string{sizeFlag, "1e3MiB"}},
		{"a size below one byte", []string{sizeFlag, "0.5"}},
		{"a level kept longer than the sessions", []string{daysFlag, "7", "--retention-high", "8d"}},
		{"a period without a unit", []string{infoFlag, "24"}},
		{"a period in weeks", []string{"--retention-medium", "2w"}},
		{"a period of zero", []string{"--retention-low", "0h"}},
		{"a period in part of an hour", []string{infoFlag, "1.5h"}},
		{"a size of zero", []string{sizeFlag, "0GiB"}},
		{"a size too large for int64", []string{sizeFlag, "9000000TiB"}},
		{"a word that is not a flag, as when a flag's dashes are forgotten", []string{"retention-size", "5GiB"}},
		{"an agent list with no names", []string{"--agents", " , "}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			_, err := parseFlags(c.args)
			s.Error(err)
		})
	}
}

func (s *FlagsSuite) TestCheckReportsWhetherTheFlagsAreRightWithoutRecording() {
	s.Equal(0, start([]string{"--check", daysFlag, "3"}))
	s.Equal(2, start([]string{"--check", daysFlag, "0"}))
}
