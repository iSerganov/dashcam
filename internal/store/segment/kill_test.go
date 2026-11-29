package segment

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

const (
	killHelperEnv = "DASHCAM_SEGMENT_KILL_HELPER"
	ackPrefix     = "acked "
	killBatch     = 10
)

func TestMain(m *testing.M) {
	if os.Getenv(killHelperEnv) != "" {
		err := appendUntilKilled()
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func appendUntilKilled() error {
	w, err := Open(".", time.Now)
	if err != nil {
		return err
	}
	for acked := 0; ; {
		recs := make([]chain.Record, killBatch)
		for i := range recs {
			recs[i] = &event.Event{RecordType: event.RecordTypeEvent, ID: eventID(acked + i), Time: time.Now(), Kind: event.KindFileWrite}
		}
		if _, err := w.Append(recs...); err != nil {
			return err
		}
		acked += killBatch
		_, _ = fmt.Printf("%s%d\n", ackPrefix, acked)
	}
}

func (s *WriterSuite) TestSIGKILLMidStreamLosesNoAcknowledgedRecord() {
	stored := 0
	for round, killAfter := range []int{50, 130, 270, 410, 990} {
		acked := s.killHelperAfter(killAfter)

		w := s.open()
		s.Require().NoError(w.Close())
		total := s.verifyStore()
		s.GreaterOrEqual(total, stored+acked, "round %d: acknowledged records lost", round)
		s.LessOrEqual(total, stored+acked+killBatch, "round %d: more than the batch in flight", round)
		stored = total
	}
}

func (s *WriterSuite) killHelperAfter(n int) int {
	ctx, cancel := context.WithTimeout(s.T().Context(), time.Minute)
	defer cancel()
	self, err := os.Executable()
	s.Require().NoError(err)
	cmd := exec.CommandContext(ctx, self, "-test.run=^$") //nolint:gosec // re-runs this test binary as the kill helper
	cmd.Dir = s.dir
	cmd.Env = append(os.Environ(), killHelperEnv+"=1")
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	s.Require().NoError(err)
	s.Require().NoError(cmd.Start())

	acked, killed := 0, false
	lines := bufio.NewScanner(out)
	for lines.Scan() {
		count, err := strconv.Atoi(strings.TrimPrefix(lines.Text(), ackPrefix))
		s.Require().NoError(err)
		acked = count
		if acked >= n && !killed {
			s.Require().NoError(cmd.Process.Kill())
			killed = true
		}
	}
	s.Require().Error(cmd.Wait(), "helper must die from SIGKILL")
	s.Require().GreaterOrEqual(acked, n)
	return acked
}
