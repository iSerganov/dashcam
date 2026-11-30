package segment

import "github.com/iSerganov/dashcam/internal/store/chain"

func (s *WriterSuite) TestSegmentsListsEveryFileNewestLast() {
	w := s.open()
	for _, hour := range []int{10, 11, 12} {
		s.clock = hm(hour, 0)
		s.append(w, 3)
	}
	infos, err := w.Segments()
	s.Require().NoError(err)
	s.Require().NoError(w.Close())

	names := make([]string, len(infos))
	for i, info := range infos {
		names[i] = info.Name
		s.Positive(info.Size)
	}
	s.Equal(segs(firstAt10, secondAt11, "00000003-2026112712"), names)
}

func (s *WriterSuite) TestLastHashIsWhatTheNextSegmentLinksTo() {
	w := s.open()
	s.append(w, 3)
	s.clock = hm(11, 0)
	s.append(w, 1)
	hash, err := w.LastHash(seg(firstAt10))
	s.Require().NoError(err)
	s.Require().NoError(w.Close())

	_, lines := s.scanStore()
	var prev string
	for loc, line := range lines {
		if loc.Segment == seg(secondAt11) && loc.Offset == 0 {
			prev, err = chain.PrevOf([]byte(line))
			s.Require().NoError(err)
		}
	}
	s.Equal(prev, hash)
}

func (s *WriterSuite) TestRemoveDeletesAClosedSegmentAndRefusesTheNewest() {
	w := s.open()
	s.append(w, 3)
	s.clock = hm(11, 0)
	s.append(w, 1)

	s.Require().ErrorIs(w.Remove(seg(secondAt11)), ErrNewestSegment)
	s.Require().NoError(w.Remove(seg(firstAt10)))
	s.Require().NoError(w.Close())
	s.Equal([]string{seg(secondAt11)}, s.storeFiles())

	_, lines := s.scanStore()
	for loc := range lines {
		s.Equal(seg(secondAt11), loc.Segment)
	}
}
