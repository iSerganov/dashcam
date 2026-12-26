//go:build !darwin || !cgo

package control

import (
	"errors"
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

func (s *NoCgoSuite) TestNoFormIsApproved() {
	s.ErrorIs(Approved(Form{}), errors.ErrUnsupported)
}

func (s *NoCgoSuite) TestTheRightCannotBeDefined() {
	written, err := DefineRight()

	s.False(written)
	s.ErrorIs(err, errors.ErrUnsupported)
}
