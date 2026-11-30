package segment

import (
	"os"
	"path/filepath"
	"time"

	"github.com/iSerganov/dashcam/internal/store/chain"
)

func (s *WriterSuite) TestSegmentsListsEveryFileNewestLastWithWhenItEnded() {
	cases := []struct {
		name          string
		modified      time.Time
		wantEndedAt11 time.Time
	}{
		{name: "closed segment ends with the hour in its name", wantEndedAt11: hm(12, 0)},
		{name: "modified time before the end of that hour is when the segment ended", modified: hm(11, 20), wantEndedAt11: hm(11, 20)},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			w := s.threeSegments()
			if !c.modified.IsZero() {
				s.Require().NoError(os.Chtimes(filepath.Join(s.dir, seg(secondAt11)+zstExt), c.modified, c.modified))
			}
			infos, err := w.Segments()
			s.Require().NoError(err)
			s.Require().NoError(w.Close())

			names := make([]string, len(infos))
			for i, info := range infos {
				names[i] = info.Name
				s.Positive(info.Size)
			}
			s.Equal(segs(firstAt10, secondAt11, thirdAt12), names)
			s.WithinDuration(hm(11, 0), infos[0].Ended, 0)
			s.WithinDuration(c.wantEndedAt11, infos[1].Ended, 0)
		})
	}
}

func (s *WriterSuite) TestAnchorAfterIsTheHashTheNextRecordLinksTo() {
	cases := []struct {
		name  string
		build func() *Writer
	}{
		{
			name: "first record of the next segment",
			build: func() *Writer {
				w := s.open()
				s.append(w, 3)
				s.clock = hm(11, 0)
				s.append(w, 1)
				return w
			},
		},
		{
			name: "empty segment in between is skipped",
			build: func() *Writer {
				s.closeAndAddEmptySegmentAt11()
				s.clock = hm(12, 0)
				w := s.open()
				s.append(w, 1)
				return w
			},
		},
		{
			name: "no later record gives the head",
			build: func() *Writer {
				s.closeAndAddEmptySegmentAt11()
				return s.open()
			},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			w := c.build()
			anchor, err := w.AnchorAfter(seg(firstAt10))
			s.Require().NoError(err)
			s.Require().NoError(w.Close())

			s.Equal(s.lastHashIn(seg(firstAt10)), anchor)
		})
	}
}

func (s *WriterSuite) TestRemoveDeletesTheClosedSegmentsUpToThroughAndRefusesTheNewest() {
	cases := []struct {
		name    string
		through string
		wantErr error
		want    []string
	}{
		{name: "closed segments up to through go", through: seg(secondAt11), want: segs(thirdAt12)},
		{name: "through before every segment removes nothing", through: seg("00000000-2026112709"), want: segs(firstAt10, secondAt11, thirdAt12)},
		{name: "through at the newest is refused", through: seg(thirdAt12), wantErr: ErrNewestSegment, want: segs(firstAt10, secondAt11, thirdAt12)},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			w := s.threeSegments()
			s.Require().ErrorIs(w.Remove(c.through), c.wantErr)
			s.Require().NoError(w.Close())

			s.Equal(c.want, s.segmentFiles())
			locs, _ := s.scanStore()
			for _, loc := range locs {
				s.Contains(c.want, loc.Segment)
			}
		})
	}
}

func (s *WriterSuite) threeSegments() *Writer {
	w := s.open()
	for _, hour := range []int{10, 11, 12} {
		s.clock = hm(hour, 0)
		s.append(w, 3)
	}
	return w
}

// closeAndAddEmptySegmentAt11 leaves a segment at 10 with three records, then an empty segment
// at 11, as a write that failed and was cut back leaves.
func (s *WriterSuite) closeAndAddEmptySegmentAt11() {
	w := s.open()
	s.append(w, 3)
	s.Require().NoError(w.Close())
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, seg(secondAt11)), nil, fileMode))
}

func (s *WriterSuite) lastHashIn(segment string) string {
	locs, lines := s.scanStore()
	var last string
	for _, loc := range locs {
		if loc.Segment == segment {
			last = lines[loc]
		}
	}
	hash, err := chain.HashOf([]byte(last))
	s.Require().NoError(err)
	return hash
}
