package event

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/suite"
)

type LevelSuite struct {
	suite.Suite
}

func TestLevelSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(LevelSuite))
}

func (s *LevelSuite) TestLevelOf() {
	cases := []struct {
		name  string
		score int
		want  Level
	}{
		{"negative score clamps to INFO", -5, LevelInfo},
		{"zero is INFO", 0, LevelInfo},
		{"19 is the top of INFO", 19, LevelInfo},
		{"20 is the bottom of LOW", 20, LevelLow},
		{"39 is the top of LOW", 39, LevelLow},
		{"40 is the bottom of MEDIUM", 40, LevelMedium},
		{"59 is the top of MEDIUM", 59, LevelMedium},
		{"60 is the bottom of HIGH", 60, LevelHigh},
		{"79 is the top of HIGH", 79, LevelHigh},
		{"80 is the bottom of CRITICAL", 80, LevelCritical},
		{"100 is CRITICAL", 100, LevelCritical},
		{"score above 100 clamps to CRITICAL", 250, LevelCritical},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, LevelOf(c.score))
		})
	}
}

func (s *LevelSuite) TestClampScore() {
	cases := []struct {
		name  string
		score int
		want  int
	}{
		{"negative becomes 0", -1, 0},
		{"in range is unchanged", 42, 42},
		{"above 100 becomes 100", 101, 100},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, ClampScore(c.score))
		})
	}
}

func (s *LevelSuite) TestJSONRoundTrip() {
	cases := []struct {
		name  string
		level Level
		json  string
	}{
		{"INFO", LevelInfo, `"INFO"`},
		{"LOW", LevelLow, `"LOW"`},
		{"MEDIUM", LevelMedium, `"MEDIUM"`},
		{"HIGH", LevelHigh, `"HIGH"`},
		{"CRITICAL", LevelCritical, `"CRITICAL"`},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			encoded, err := json.Marshal(c.level)
			s.Require().NoError(err)
			s.JSONEq(c.json, string(encoded))

			var decoded Level
			s.Require().NoError(json.Unmarshal(encoded, &decoded))
			s.Equal(c.level, decoded)
		})
	}
}

func (s *LevelSuite) TestInvalidLevels() {
	cases := []struct {
		name string
		run  func() error
	}{
		{"marshalling a level above CRITICAL fails", func() error {
			_, err := json.Marshal(Level(5))
			return err
		}},
		{"marshalling a negative level fails", func() error {
			_, err := json.Marshal(Level(-1))
			return err
		}},
		{"unmarshalling an unknown name fails", func() error {
			var l Level
			return json.Unmarshal([]byte(`"SEVERE"`), &l)
		}},
		{"unmarshalling a lowercase name fails", func() error {
			var l Level
			return json.Unmarshal([]byte(`"high"`), &l)
		}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Error(c.run())
		})
	}
}

func (s *LevelSuite) TestStringOfOutOfRangeLevel() {
	s.Equal("Level(7)", Level(7).String())
}
