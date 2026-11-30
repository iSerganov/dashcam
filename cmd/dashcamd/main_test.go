//go:build darwin

package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/store"
)

const sizeFlag = "--retention-size"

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
			dataDir: store.DefaultDataDir, eslogger: "/usr/bin/eslogger", agents: defaultAgents,
			retention: store.DefaultRetention, timing: defaultTiming,
		}},
		{"every flag is read, and agent names are trimmed", []string{
			"--data-dir", "/tmp/dc", "--eslogger", "/tmp/fake", "--agents", "claude, codex,,",
			"--retention-days", "3", sizeFlag, "500MiB",
		}, config{
			dataDir: "/tmp/dc", eslogger: "/tmp/fake", agents: []string{claude, "codex"},
			retention: store.Retention{MaxAge: 3 * 24 * time.Hour, MaxBytes: 500 << 20}, timing: defaultTiming,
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
		{"zero retention days", []string{"--retention-days", "0"}},
		{"a decimal size unit", []string{sizeFlag, "20GB"}},
		{"a size of zero", []string{sizeFlag, "0GiB"}},
		{"a size too large for int64", []string{sizeFlag, "9000000TiB"}},
		{"an agent list with no names", []string{"--agents", " , "}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			_, err := parseFlags(c.args)
			s.Error(err)
		})
	}
}
