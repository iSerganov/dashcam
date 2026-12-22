package health

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/store"
)

type HealthSuite struct {
	suite.Suite
}

func TestHealthSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(HealthSuite))
}

func (s *HealthSuite) TestAWrittenFileReadsBackAndLeavesNoTempFile() {
	dir := s.T().TempDir()
	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	want := File{
		PID: 4242, Started: at, Written: at.Add(10 * time.Second),
		Collector: Collector{State: "running", EventsPerSec: 12.5, Lines: 40, Events: 30, Missing: []string{"kextload"}},
		Hashes:    &Hashes{Hashed: 5, Skipped: map[string]int64{"busy": 1}},
		Filter:    Filter{Kept: 10, Dropped: 20, Tracked: 3},
		Retention: RetentionOf(store.DefaultRetention),
	}

	s.Require().NoError(Write(dir, &want))
	s.Require().NoError(Write(dir, &want))

	got, err := Read(dir)
	s.Require().NoError(err)
	s.Equal(want, got)
	s.Equal(store.DefaultRetention, got.Retention.Store())
	entries, err := os.ReadDir(dir)
	s.Require().NoError(err)
	s.Len(entries, 1)
	info, err := os.Stat(filepath.Join(dir, FileName))
	s.Require().NoError(err)
	s.Equal(os.FileMode(0o640), info.Mode().Perm())
}

func (s *HealthSuite) TestReadReportsAMissingFile() {
	_, err := Read(s.T().TempDir())
	s.Require().ErrorIs(err, ErrNoFile)
}

func (s *HealthSuite) TestAFileWithoutLevelPeriodsKeepsEveryLevelAsLongAsTheMainChain() {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, FileName),
		[]byte(`{"pid":1,"retention":{"max_age_seconds":86400,"max_bytes":1073741824}}`), 0o600))

	got, err := Read(dir)

	s.Require().NoError(err)
	s.Equal(store.Retention{MaxAge: 24 * time.Hour, MaxBytes: 1 << 30}, got.Retention.Store())
}
