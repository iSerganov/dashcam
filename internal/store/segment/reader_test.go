package segment

import (
	"io/fs"
	"slices"
)

func (s *WriterSuite) TestReaderReturnsTheLineAtEachLocation() {
	cases := []struct {
		name  string
		order func(locs []Location) []Location
	}{
		{"locations in write order", func(locs []Location) []Location { return locs }},
		{"locations in reverse order across compressed and plain segments", func(locs []Location) []Location {
			slices.Reverse(locs)
			return locs
		}},
		{"same location asked twice", func(locs []Location) []Location { return append(locs, locs[4], locs[4]) }},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			w := s.open()
			hours := []int{10, 11, 12}
			appended := make([]Location, 0, 3*len(hours))
			for _, hour := range hours {
				s.clock = hm(hour, 0)
				appended = append(appended, s.append(w, 3)...)
			}
			s.Require().NoError(w.Close())
			locs, want := s.scanStore()
			s.Require().Equal(appended, locs, "Scan reports the locations Append returned")
			locs = c.order(locs)
			got := s.read(locs)

			s.Require().Len(got, len(locs))
			for i, loc := range locs {
				s.Equal(want[loc], string(got[i]), "location %v", loc)
			}
		})
	}
}

func (s *WriterSuite) TestReaderFindsARecordAfterItsSegmentWasCompressed() {
	w := s.open()
	s.append(w, 3)
	_, want := s.scanStore()
	s.clock = hm(11, 0)
	s.append(w, 1)
	s.Require().NoError(w.Close())
	s.Equal([]string{seg(firstAt10) + zstExt, seg(secondAt11)}, s.storeFiles())

	for loc, line := range want {
		s.Equal(line, string(s.read([]Location{loc})[0]))
	}
}

func (s *WriterSuite) TestReaderRefusesALocationWithNoRecord() {
	cases := []struct {
		name    string
		loc     Location
		wantErr error
	}{
		{"offset past the end of the segment", Location{Segment: seg(firstAt10), Offset: 1 << 20}, ErrNoRecord},
		{"segment that does not exist", Location{Segment: seg(secondAt11)}, fs.ErrNotExist},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			w := s.open()
			s.append(w, 2)
			s.Require().NoError(w.Close())
			r, err := NewReader(s.dir)
			s.Require().NoError(err)
			defer func() { s.Require().NoError(r.Close()) }()
			_, err = r.Read([]Location{c.loc})
			s.Require().ErrorIs(err, c.wantErr)
		})
	}
}

func (s *WriterSuite) scanStore() ([]Location, map[Location]string) {
	var locs []Location
	lines := map[Location]string{}
	s.Require().NoError(Scan(s.dir, func(loc Location, line []byte) error {
		locs = append(locs, loc)
		lines[loc] = string(line)
		return nil
	}))
	return locs, lines
}

func (s *WriterSuite) read(locs []Location) [][]byte {
	r, err := NewReader(s.dir)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(r.Close()) }()
	lines, err := r.Read(locs)
	s.Require().NoError(err)
	return lines
}

func (s *WriterSuite) TestScanFromStartsAtALocationAndContinuesIntoLaterSegments() {
	cases := []struct {
		name string
		from func(all []Location) Location
		skip int
	}{
		{"zero location starts at the first record", func([]Location) Location { return Location{} }, 0},
		{"location inside a compressed segment", func(all []Location) Location { return all[1] }, 1},
		{"first record of a later segment", func(all []Location) Location { return all[6] }, 6},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			w := s.open()
			for _, hour := range []int{10, 11, 12} {
				s.clock = hm(hour, 0)
				s.append(w, 3)
			}
			s.Require().NoError(w.Close())
			all, _ := s.scanStore()

			var got []Location
			s.Require().NoError(ScanFrom(s.dir, c.from(all), func(loc Location, _ []byte) error {
				got = append(got, loc)
				return nil
			}))
			s.Equal(all[c.skip:], got)
		})
	}
}
