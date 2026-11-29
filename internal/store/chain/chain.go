// Package chain links stored records into a hash chain, so that editing, deleting or reordering
// a line of the segments is detected.
//
// Every chained record ends its JSON with the fields prev_hash and hash, in that order. A
// record's hash is "sha256:" and the hex SHA-256 of its line, newline excluded, with the 64 hex
// digits of the hash itself set to '0'. The line holds prev_hash, so each hash also covers the
// record before it. The first record of a store links to Genesis.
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
	"strings"
)

// Genesis is the prev_hash of the first record in a store.
const Genesis = "sha256:genesis"

const (
	hashPrefix = "sha256:"
	digestLen  = 2 * sha256.Size
)

var (
	hashField   = []byte(`"hash":"` + hashPrefix)
	objectEnd   = []byte(`"}`)
	tailLen     = len(hashField) + digestLen + len(objectEnd)
	placeholder = hashPrefix + strings.Repeat("0", digestLen)
)

// Errors that Seal and Verifier.Check wrap.
var (
	ErrHashNotLast = errors.New("hash is not the last field of the record")
	ErrBadHash     = errors.New("record hash does not match its content")
	ErrBrokenLink  = errors.New("prev_hash does not match the hash of the record before")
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
	start, err := digestStart(line)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(line)
	hex.Encode(line[start:], sum[:])

	hash := hashPrefix + string(line[start:start+digestLen])
	rec.SetChain(s.prev, hash)
	s.prev = hash
	return append(line, '\n'), nil
}

// Verifier checks the lines of a chain in the order they were written.
type Verifier struct {
	prev string
}

// NewVerifier returns a Verifier whose first line must link to anchor. An empty anchor accepts
// whatever the first line links to, as when retention has dropped the segments before it.
func NewVerifier(anchor string) *Verifier {
	return &Verifier{prev: anchor}
}

// Check verifies one line, with or without its newline, and moves the chain on to it.
func (v *Verifier) Check(line []byte) error {
	line = bytes.TrimSuffix(line, []byte{'\n'})
	start, err := digestStart(line)
	if err != nil {
		return err
	}
	var link struct {
		PrevHash string `json:"prev_hash"`
	}
	if err := json.Unmarshal(line, &link); err != nil {
		return fmt.Errorf("decode record: %w", err)
	}
	if v.prev != "" && link.PrevHash != v.prev {
		return fmt.Errorf("%w: links to %q, want %q", ErrBrokenLink, link.PrevHash, v.prev)
	}

	digest := line[start : start+digestLen]
	preimage := bytes.Clone(line)
	copy(preimage[start:], placeholder[len(hashPrefix):])
	sum := sha256.Sum256(preimage)
	if hex.EncodeToString(sum[:]) != string(digest) {
		return ErrBadHash
	}
	v.prev = hashPrefix + string(digest)
	return nil
}

func digestStart(line []byte) (int, error) {
	if len(line) < tailLen || !bytes.HasPrefix(line[len(line)-tailLen:], hashField) ||
		!bytes.HasSuffix(line, objectEnd) {
		return 0, ErrHashNotLast
	}
	return len(line) - len(objectEnd) - digestLen, nil
}
