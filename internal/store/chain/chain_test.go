package chain

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
)

type ChainSuite struct {
	suite.Suite
}

func TestChainSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ChainSuite))
}

var ts = time.Date(2026, 11, 27, 10, 9, 41, 0, time.UTC)

func records() []Record {
	return []Record{
		&event.Event{RecordType: event.RecordTypeEvent, ID: "01JDX7Q8T2B3C4D5E6F7G8H9J0", Time: ts, Kind: event.KindProcExec},
		&event.Event{RecordType: event.RecordTypeEvent, ID: "01JDX7Q8T2B3C4D5E6F7G8H9J1", Time: ts, Kind: event.KindFileRead},
		&event.SessionRecord{RecordType: event.RecordTypeSession, ID: "s_01JDX7F2A0V2W4X6Y8Z0A2B4C6", Started: ts},
		&event.Event{RecordType: event.RecordTypeEvent, ID: "01JDX7Q8T2B3C4D5E6F7G8H9J2", Time: ts, Kind: event.KindNetSend},
	}
}

func (s *ChainSuite) TestSealedRecordEncodesToTheLineSealWrote() {
	recs := records()
	lines := s.seal(recs)

	for i, rec := range recs {
		got, err := json.Marshal(rec)
		s.Require().NoError(err)
		s.Equal(string(bytes.TrimSuffix(lines[i], []byte("\n"))), string(got), "record %d", i)
	}
}

type misplacedHash struct {
	PrevHash string `json:"prev_hash"`
	Hash     string `json:"hash"`
	Extra    int    `json:"extra"`
}

func (m *misplacedHash) SetChain(prevHash, hash string) {
	m.PrevHash, m.Hash = prevHash, hash
}

type separatedLink struct {
	PrevHash string `json:"prev_hash"`
	Extra    int    `json:"extra"`
	Hash     string `json:"hash"`
}

func (m *separatedLink) SetChain(prevHash, hash string) {
	m.PrevHash, m.Hash = prevHash, hash
}

func (s *ChainSuite) TestSealRefusesARecordWhoseChainFieldsAreNotLast() {
	cases := []struct {
		name string
		rec  Record
	}{
		{"field after hash", &misplacedHash{}},
		{"field between prev_hash and hash", &separatedLink{}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			_, err := NewSealer(Genesis).Seal(c.rec)
			s.ErrorIs(err, ErrNotLast)
		})
	}
}

func (s *ChainSuite) TestEndChecksThatTheChainReachesTheHead() {
	cases := []struct {
		name      string
		tamper    func(lines [][]byte) [][]byte
		wantErr   error
		wantAfter int
	}{
		{
			name:   "untouched chain ends at the head",
			tamper: func(lines [][]byte) [][]byte { return lines },
		},
		{
			name:      "lines written after the head was recorded are counted, not refused",
			tamper:    func(lines [][]byte) [][]byte { return append(lines, s.sealAfter(lines)...) },
			wantAfter: 2,
		},
		{
			name:    "deleted last line ends before the head",
			tamper:  func(lines [][]byte) [][]byte { return lines[:len(lines)-1] },
			wantErr: ErrHeadMismatch,
		},
		{
			name: "last line replaced by a resealed record ends elsewhere",
			tamper: func(lines [][]byte) [][]byte {
				return append(lines[:len(lines)-1], s.sealAfter(lines[:len(lines)-1])...)
			},
			wantErr: ErrHeadMismatch,
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			lines := s.seal(records())
			v := NewVerifier(Genesis, s.hashOf(lines[len(lines)-1]))
			_, err := checkAll(v, c.tamper(lines))
			s.Require().NoError(err)
			after, err := v.End()
			s.Require().ErrorIs(err, c.wantErr)
			s.Equal(c.wantAfter, after)
		})
	}
}

type verifierCase struct {
	name    string
	anchor  string
	tamper  func(lines [][]byte) [][]byte
	wantErr error
	// wantAt is the index of the line that must fail; ignored when wantErr is nil.
	wantAt int
}

// retentionAnchor stands for the hash of the first sealed line, which TestVerifier puts in its place.
const retentionAnchor = "hash of the first line"

func linkCases() []verifierCase {
	return []verifierCase{
		{
			name:   "untouched chain verifies from genesis",
			anchor: Genesis,
			tamper: func(lines [][]byte) [][]byte { return lines },
		},
		{
			name:   "chain whose start a retention removed verifies from the retention's anchor",
			anchor: retentionAnchor,
			tamper: func(lines [][]byte) [][]byte { return lines[1:] },
		},
		{
			name:    "chain that starts elsewhere than the anchor is a broken link",
			anchor:  "sha256:other",
			tamper:  func(lines [][]byte) [][]byte { return lines },
			wantErr: ErrBrokenLink,
			wantAt:  0,
		},
		{
			name:    "deleted line breaks the link of the line after it",
			anchor:  Genesis,
			tamper:  func(lines [][]byte) [][]byte { return slices.Delete(lines, 1, 2) },
			wantErr: ErrBrokenLink,
			wantAt:  1,
		},
		{
			name:   "swapped lines break the link",
			anchor: Genesis,
			tamper: func(lines [][]byte) [][]byte {
				lines[1], lines[2] = lines[2], lines[1]
				return lines
			},
			wantErr: ErrBrokenLink,
			wantAt:  1,
		},
	}
}

func contentCases() []verifierCase {
	return []verifierCase{
		{
			name:   "edited field no longer matches its hash",
			anchor: Genesis,
			tamper: func(lines [][]byte) [][]byte {
				lines[1] = bytes.Replace(lines[1], []byte(event.KindFileRead), []byte(event.KindFileWrite), 1)
				return lines
			},
			wantErr: ErrBadHash,
			wantAt:  1,
		},
		{
			name:   "field appended after the hash is refused",
			anchor: Genesis,
			tamper: func(lines [][]byte) [][]byte {
				lines[2] = append(bytes.TrimSuffix(lines[2], []byte("}\n")), []byte(`,"extra":1}`)...)
				return lines
			},
			wantErr: ErrNotLast,
			wantAt:  2,
		},
		{
			name:   "field inserted between prev_hash and hash is refused",
			anchor: Genesis,
			tamper: func(lines [][]byte) [][]byte {
				lines[3] = bytes.Replace(lines[3], []byte(`","hash":`), []byte(`","extra":"x","hash":`), 1)
				return lines
			},
			wantErr: ErrNotLast,
			wantAt:  3,
		},
	}
}

func (s *ChainSuite) TestVerifier() {
	for _, c := range append(linkCases(), contentCases()...) {
		s.Run(c.name, func() {
			lines := s.seal(records())
			anchor := c.anchor
			if anchor == retentionAnchor {
				anchor = s.hashOf(lines[0])
			}
			at, err := checkAll(NewVerifier(anchor, ""), c.tamper(lines))
			if c.wantErr == nil {
				s.NoError(err)
				return
			}
			s.Require().ErrorIs(err, c.wantErr)
			s.Equal(c.wantAt, at, "failing line")
		})
	}
}

func (s *ChainSuite) seal(recs []Record) [][]byte {
	sealer := NewSealer(Genesis)
	lines := make([][]byte, 0, len(recs))
	for _, rec := range recs {
		line, err := sealer.Seal(rec)
		s.Require().NoError(err)
		lines = append(lines, line)
	}
	return lines
}

func (s *ChainSuite) hashOf(line []byte) string {
	sl, err := split(line)
	s.Require().NoError(err)
	return sl.hash()
}

func checkAll(v *Verifier, lines [][]byte) (int, error) {
	for i, line := range lines {
		if err := v.Check(line); err != nil {
			return i, err
		}
	}
	return -1, nil
}

func (s *ChainSuite) sealAfter(lines [][]byte) [][]byte {
	sealer := NewSealer(s.hashOf(lines[len(lines)-1]))
	ids := []string{"forged-1", "forged-2"}
	sealed := make([][]byte, 0, len(ids))
	for _, id := range ids {
		line, err := sealer.Seal(&event.Event{RecordType: event.RecordTypeEvent, ID: id, Time: ts})
		s.Require().NoError(err)
		sealed = append(sealed, line)
	}
	return sealed
}
