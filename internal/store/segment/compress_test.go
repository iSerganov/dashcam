package segment

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"

	"github.com/iSerganov/dashcam/internal/store/chain"
)

const thirdAt12 = "00000003-2026112712"

func (s *WriterSuite) TestRotationCompressesClosedSegmentsAndKeepsTheNewestPlain() {
	w := s.open()
	for _, at := range []int{10, 11, 12} {
		s.clock = hm(at, 0)
		s.append(w, 3)
	}
	head := w.Head()
	s.Require().NoError(w.Close())

	s.Equal([]string{seg(firstAt10) + zstExt, seg(secondAt11) + zstExt, seg(thirdAt12)}, s.storeFiles())
	s.Equal(9, s.verifyStore())
	s.Equal(head, s.lastStoredHash())
}

func (s *WriterSuite) TestOpenFinishesAnInterruptedCompression() {
	cases := []struct {
		name  string
		crash func(compressed, plain string)
	}{
		{
			name: "plain segment left before compression began is compressed",
			crash: func(compressed, plain string) {
				s.decompress(compressed, plain)
				s.Require().NoError(os.Remove(filepath.Join(s.dir, compressed)))
			},
		},
		{
			name:  "plain segment left after its compressed copy was complete is removed",
			crash: func(compressed, plain string) { s.decompress(compressed, plain) },
		},
		{
			name: "unfinished compressed copy is replaced by compressing the segment again",
			crash: func(compressed, plain string) {
				s.decompress(compressed, plain)
				s.Require().NoError(os.Rename(filepath.Join(s.dir, compressed), filepath.Join(s.dir, compressed+tmpExt)))
			},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			w := s.open()
			s.append(w, 3)
			s.clock = hm(11, 0)
			s.append(w, 3)
			s.Require().NoError(w.Close())
			c.crash(seg(firstAt10)+zstExt, seg(firstAt10))

			s.Require().NoError(s.open().Close())

			s.Equal([]string{seg(firstAt10) + zstExt, seg(secondAt11)}, s.storeFiles())
			s.Equal(6, s.verifyStore())
		})
	}
}

func (s *WriterSuite) TestReopenedStoreLinksToACompressedSegmentWhenTheNewestIsEmpty() {
	w := s.open()
	s.append(w, 3)
	s.clock = hm(11, 0)
	s.Require().NoError(w.useSegment("2026112711"))
	s.Require().NoError(w.Close())

	s.clock = hm(11, 30)
	w = s.open()
	s.append(w, 3)
	s.Require().NoError(w.Close())

	s.Equal([]string{seg(firstAt10) + zstExt, seg(secondAt11)}, s.storeFiles())
	s.Equal(6, s.verifyStore())
}

func (s *WriterSuite) decompress(compressed, plain string) {
	root, err := os.OpenRoot(s.dir)
	s.Require().NoError(err)
	defer func() { _ = root.Close() }()
	in, err := root.Open(compressed)
	s.Require().NoError(err)
	defer func() { _ = in.Close() }()
	dec, err := zstd.NewReader(in)
	s.Require().NoError(err)
	defer dec.Close()
	out, err := root.Create(plain)
	s.Require().NoError(err)
	_, err = dec.WriteTo(out)
	s.Require().NoError(errors.Join(err, out.Close()))
}

func (s *WriterSuite) lastStoredHash() string {
	var last string
	s.Require().NoError(Scan(s.dir, func(_ Location, line []byte) error {
		var err error
		last, err = chain.HashOf(line)
		return err
	}))
	return last
}
