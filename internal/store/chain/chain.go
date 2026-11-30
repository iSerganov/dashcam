// Package chain links stored records into a hash chain.
//
// Every chained record ends its JSON with the fields prev_hash and hash, in that order. A
// record's hash is "sha256:" and the hex SHA-256 of its line, newline excluded, with the 64 hex
// digits of the hash itself set to '0'. The line holds prev_hash, so each hash also covers the
// record before it. The first record of a store links to Genesis.
//
// Verifier.Check catches a line that was edited, deleted or moved, as long as the lines after it
// were left alone. Lines deleted or rewritten at the end leave a shorter chain that still checks,
// so Verifier.End checks that the chain reaches a head kept outside the segments. The hashes
// are not keyed: whoever can write both the segments and the head can rewrite the history.
//
// Hashing works on the line's bytes, not on decoded fields, so a field added in a later schema
// version is covered too, and checking a line never needs to understand all of it.
package chain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
)

// Genesis is the prev_hash of the first record in a store.
const Genesis = "sha256:genesis"

const (
	hashPrefix = "sha256:"
	digestLen  = 2 * sha256.Size
)

var (
	prevField   = []byte(`"prev_hash":"`)
	hashField   = []byte(`","hash":"` + hashPrefix)
	objectEnd   = []byte(`"}`)
	tailLen     = len(hashField) + digestLen + len(objectEnd)
	zeroDigest  = bytes.Repeat([]byte{'0'}, digestLen)
	placeholder = hashPrefix + string(zeroDigest)
)

// Errors that Seal, Verifier.Check and Verifier.End wrap.
var (
	ErrNotLast      = errors.New("prev_hash and hash are not the last fields of the record")
	ErrBadHash      = errors.New("record hash does not match its content")
	ErrBrokenLink   = errors.New("prev_hash does not match the hash of the record before")
	ErrHeadMismatch = errors.New("chain does not end at the head: lines at the end were deleted or rewritten")
)

// Record is a stored record that carries its place in the chain.
type Record interface {
	SetChain(prevHash, hash string)
}

// Sealer hashes records into a chain, one after another.
type Sealer struct {
	prev string
}

// NewSealer returns a Sealer whose first record links to prev: Genesis for a new store, or the
// hash of the last record already stored.
func NewSealer(prev string) *Sealer {
	return &Sealer{prev: prev}
}

// Seal sets the prev_hash and hash of rec and returns its NDJSON line, newline included.
func (s *Sealer) Seal(rec Record) ([]byte, error) {
	rec.SetChain(s.prev, placeholder)
	line, err := json.Marshal(rec)
	if err != nil {
		return nil, fmt.Errorf("encode record: %w", err)
	}
	sl, err := split(line)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(line)
	hex.Encode(sl.digest(), sum[:])

	hash := sl.hash()
	rec.SetChain(s.prev, hash)
	s.prev = hash
	return append(line, '\n'), nil
}

// Last returns the hash of the last record sealed, or the prev the Sealer was created with.
func (s *Sealer) Last() string {
	return s.prev
}

// Verifier checks the lines of a chain in the order they were written.
type Verifier struct {
	prev      string
	anchor    string
	head      string
	afterHead int
	sha       hash.Hash
}

// NewVerifier returns a Verifier whose first line must link to anchor. An empty anchor accepts
// whatever the first line links to, as when retention has dropped the segments before it. head
// is the newest record's hash as kept outside the segments, which End checks the chain reaches.
func NewVerifier(anchor, head string) *Verifier {
	return &Verifier{prev: anchor, anchor: anchor, head: head, afterHead: -1, sha: sha256.New()}
}

// Anchor returns the hash the first line links to: Genesis for a store that still holds its
// first segment.
func (v *Verifier) Anchor() string {
	return v.anchor
}

// Check verifies one line, with or without its newline, and moves the chain on to it.
func (v *Verifier) Check(line []byte) error {
	sl, err := split(line)
	if err != nil {
		return err
	}
	if v.prev != "" && string(sl.prev) != v.prev {
		return fmt.Errorf("%w: links to %q, want %q", ErrBrokenLink, sl.prev, v.prev)
	}

	v.sha.Reset()
	v.sha.Write(sl.line[:sl.digestAt])
	v.sha.Write(zeroDigest)
	v.sha.Write(sl.line[sl.digestAt+digestLen:])
	var sum [sha256.Size]byte
	var want [digestLen]byte
	hex.Encode(want[:], v.sha.Sum(sum[:0]))
	if !bytes.Equal(want[:], sl.digest()) {
		return ErrBadHash
	}
	if v.anchor == "" {
		v.anchor = string(sl.prev)
	}
	v.prev = sl.hash()
	switch {
	case v.prev == v.head:
		v.afterHead = 0
	case v.afterHead >= 0:
		v.afterHead++
	}
	return nil
}

// End checks that the chain reached the head, and returns how many lines came after it. Those
// are records written to the segments whose head was not recorded yet, as when a crash came
// between the two writes. A chain that never reached the head lost lines at its end.
func (v *Verifier) End() (int, error) {
	if v.afterHead < 0 {
		return 0, fmt.Errorf("%w: ends at %q, never reached %q", ErrHeadMismatch, v.prev, v.head)
	}
	return v.afterHead, nil
}

// PrevOf returns the prev_hash of a sealed line, with or without its newline. It does not check
// that the line's hash matches the line.
func PrevOf(line []byte) (string, error) {
	sl, err := split(line)
	if err != nil {
		return "", err
	}
	return string(sl.prev), nil
}

// HashOf returns the hash at the end of a sealed line, with or without its newline. It does not
// check that the hash matches the line.
func HashOf(line []byte) (string, error) {
	sl, err := split(line)
	if err != nil {
		return "", err
	}
	return sl.hash(), nil
}

// sealedLine is a sealed line, newline excluded, cut at its chain fields.
type sealedLine struct {
	line     []byte
	prev     []byte
	digestAt int
}

func (sl sealedLine) digest() []byte {
	return sl.line[sl.digestAt : sl.digestAt+digestLen]
}

func (sl sealedLine) hash() string {
	return hashPrefix + string(sl.digest())
}

// split finds prev_hash and hash at the end of a line, with or without its newline. prev_hash
// must open the field right before hash, and its value must hold no quote, which also refuses a
// "prev_hash" that only appears inside an escaped key or another field's value.
func split(line []byte) (sealedLine, error) {
	line = bytes.TrimSuffix(line, []byte{'\n'})
	if len(line) < tailLen || !bytes.HasSuffix(line, objectEnd) {
		return sealedLine{}, ErrNotLast
	}
	hashAt := len(line) - tailLen
	if !bytes.HasPrefix(line[hashAt:], hashField) {
		return sealedLine{}, ErrNotLast
	}
	prevAt := bytes.LastIndex(line[:hashAt], prevField)
	if prevAt < 1 || (line[prevAt-1] != ',' && line[prevAt-1] != '{') {
		return sealedLine{}, ErrNotLast
	}
	prev := line[prevAt+len(prevField) : hashAt]
	if bytes.IndexByte(prev, '"') >= 0 {
		return sealedLine{}, ErrNotLast
	}
	return sealedLine{line: line, prev: prev, digestAt: hashAt + len(hashField)}, nil
}
