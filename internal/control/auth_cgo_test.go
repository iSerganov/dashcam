//go:build darwin && cgo

package control

import (
	"crypto/rand"
	"testing"

	"github.com/stretchr/testify/suite"
)

type ApprovedSuite struct {
	suite.Suite
}

func TestApprovedSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ApprovedSuite))
}

func (s *ApprovedSuite) TestAFormNoUserApprovedIsRefused() {
	var random Form
	_, err := rand.Read(random[:])
	s.Require().NoError(err)
	cases := []struct {
		name string
		form Form
	}{
		{name: "an empty form", form: Form{}},
		{name: "32 random bytes", form: random},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Error(Approved(c.form))
		})
	}
}

func (s *ApprovedSuite) TestARightWithAnotherRuleIsNotOurs() {
	cases := []struct {
		name  string
		right string
	}{
		{name: "right the database does not hold", right: Right + ".missing"},
		{name: "right of macOS that lets root in without asking", right: "system.preferences"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.False(rightDefined(c.right))
		})
	}
}
