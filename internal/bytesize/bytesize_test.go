package bytesize

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type BytesizeSuite struct {
	suite.Suite
}

func TestBytesizeSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(BytesizeSuite))
}

func (s *BytesizeSuite) TestFormatPicksTheLargestUnitBelow1024() {
	cases := []struct {
		name string
		n    int64
		want string
	}{
		{name: "under a KiB stays in bytes", n: 1023, want: "1023 B"},
		{name: "a fraction of a KiB keeps one decimal", n: 1331, want: "1.3 KiB"},
		{name: "a whole MiB drops the .0", n: 50 << 20, want: "50 MiB"},
		{name: "just under a GiB rounds up to the next unit", n: 1<<30 - 1, want: "1 GiB"},
		{name: "a fraction of a GiB keeps one decimal", n: 5 << 29, want: "2.5 GiB"},
		{name: "past the largest unit stays in TiB", n: 2048 << 40, want: "2048 TiB"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.want, Format(c.n))
		})
	}
}
