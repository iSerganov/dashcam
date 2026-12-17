//go:build darwin && !cgo

package sockets

import (
	"os"
	"testing"

	"github.com/stretchr/testify/suite"
)

type NoCgoSuite struct {
	suite.Suite
}

func TestNoCgoSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(NoCgoSuite))
}

func (s *NoCgoSuite) TestNothingIsAvailableAndNothingIsReturned() {
	s.False(Available())
	s.Empty(Snapshot([]int{os.Getpid()}))
	_, read := UsageOf(os.Getpid())
	s.False(read)
}
