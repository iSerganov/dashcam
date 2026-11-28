package event

import "fmt"

// Level is the severity band of a score. It is stored as an integer so that
// filtering by a minimum level is a plain comparison, and written to JSON as its name.
type Level int

// The five severity levels, from least to most severe.
const (
	LevelInfo Level = iota
	LevelLow
	LevelMedium
	LevelHigh
	LevelCritical
)

// MinScore and MaxScore bound every event score.
const (
	MinScore = 0
	MaxScore = 100
)

var levelNames = [...]string{"INFO", "LOW", "MEDIUM", "HIGH", "CRITICAL"}

// levelFloors holds the lowest score of each level, indexed by Level.
var levelFloors = [...]int{0, 20, 40, 60, 80}

// LevelOf returns the level a score falls into. Scores outside MinScore..MaxScore
// are clamped first.
func LevelOf(score int) Level {
	score = ClampScore(score)
	for l := LevelCritical; l > LevelInfo; l-- {
		if score >= levelFloors[l] {
			return l
		}
	}
	return LevelInfo
}

// ClampScore limits a score to MinScore..MaxScore.
func ClampScore(score int) int {
	return min(max(score, MinScore), MaxScore)
}

// ParseLevel returns the level with the given name, such as "HIGH".
func ParseLevel(name string) (Level, error) {
	for i, n := range levelNames {
		if n == name {
			return Level(i), nil
		}
	}
	return 0, fmt.Errorf("unknown level %q", name)
}

// String returns the level's name, such as "HIGH".
func (l Level) String() string {
	if l < LevelInfo || l > LevelCritical {
		return fmt.Sprintf("Level(%d)", int(l))
	}
	return levelNames[l]
}

// MarshalText writes the level as its name, so JSON records read on their own.
func (l Level) MarshalText() ([]byte, error) {
	if l < LevelInfo || l > LevelCritical {
		return nil, fmt.Errorf("invalid level %d", int(l))
	}
	return []byte(levelNames[l]), nil
}

// UnmarshalText reads a level from its name.
func (l *Level) UnmarshalText(text []byte) error {
	parsed, err := ParseLevel(string(text))
	if err != nil {
		return err
	}
	*l = parsed
	return nil
}
