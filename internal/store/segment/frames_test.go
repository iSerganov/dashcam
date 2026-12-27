package segment

import (
	"bytes"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
)

// fewFrames is how many records fill more than three frames.
const fewFrames = 4 * frameSize / 250

func (s *WriterSuite) TestReaderFindsRecordsInAnyCompressedSegment() {
	cases := []struct {
		name string
		// change rewrites the compressed segment, given its plain content.
		change     func(compressed, plain []byte) []byte
		wantFrames bool
	}{
		{"one with a seek table", func(compressed, _ []byte) []byte { return compressed }, true},
		{"one stream with no seek table, as v0.1.0 wrote", func(_, plain []byte) []byte { return s.encode(plain) }, false},
		{"one whose seek table does not fit the file", func(_, plain []byte) []byte {
			return append(s.encode(plain), seekTable(make([]byte, tableEntrySize))...)
		}, false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			path, locs := s.compressedSegment()
			compressed, err := os.ReadFile(path) //nolint:gosec // the test's own temp folder
			s.Require().NoError(err)
			s.Require().NoError(os.WriteFile(path, c.change(compressed, s.plain(compressed)), fileMode))
			s.Equal(c.wantFrames, len(s.framesOf(path)) > 3)
			scanned, want := s.scanStore()
			s.Require().Equal(locs, scanned)

			for _, page := range [][]Location{locs, {locs[0], locs[len(locs)/2]}, {locs[len(locs)-1]}} {
				for i, line := range s.read(page) {
					s.Require().Equal(want[page[i]], string(line), "location %v", page[i])
				}
			}
		})
	}
}

func (s *WriterSuite) TestReaderDecompressesOnlyTheFramesOfItsRecords() {
	path, locs := s.compressedSegment()
	_, want := s.scanStore()
	frames := s.framesOf(path)
	file, err := os.OpenFile(path, os.O_WRONLY, 0) //nolint:gosec // the test's own temp folder
	s.Require().NoError(err)
	_, err = file.WriteAt(make([]byte, 100), frames[1].compressed)
	s.Require().NoError(err)
	s.Require().NoError(file.Close())

	last := locs[len(locs)-1]
	s.Equal(want[last], string(s.read([]Location{locs[0], last})[1]), "the damaged frame is not read")
}

func (s *WriterSuite) TestReaderRefusesAnOffsetPastACompressedSegment() {
	_, locs := s.compressedSegment()
	r, err := NewReader(s.dir)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(r.Close()) }()

	past := locs[len(locs)-1]
	past.Offset += frameSize
	_, err = r.Read([]Location{past})
	s.ErrorIs(err, ErrNoRecord)
}

// compressedSegment writes a segment of several frames, closes it, and returns its path and its
// records' locations. The store's newest segment is removed, so it holds nothing else.
func (s *WriterSuite) compressedSegment() (string, []Location) {
	w := s.open()
	locs := s.append(w, fewFrames)
	s.clock = hm(11, 0)
	s.append(w, 1)
	s.Require().NoError(w.Close())
	s.Require().NoError(os.Remove(filepath.Join(s.dir, seg(secondAt11))))
	return filepath.Join(s.dir, seg(firstAt10)+zstExt), locs
}

func (s *WriterSuite) framesOf(path string) []frame {
	file, err := os.Open(path) //nolint:gosec // the test's own temp folder
	s.Require().NoError(err)
	defer func() { _ = file.Close() }()
	frames, err := readFrames(file)
	s.Require().NoError(err)
	return frames
}

func (s *WriterSuite) encode(plain []byte) []byte {
	var out bytes.Buffer
	enc, err := zstd.NewWriter(&out)
	s.Require().NoError(err)
	_, err = enc.Write(plain)
	s.Require().NoError(err)
	s.Require().NoError(enc.Close())
	return out.Bytes()
}

func (s *WriterSuite) plain(compressed []byte) []byte {
	dec, err := newDecoder(nil)
	s.Require().NoError(err)
	defer dec.Close()
	plain, err := dec.DecodeAll(compressed, nil)
	s.Require().NoError(err)
	return plain
}
