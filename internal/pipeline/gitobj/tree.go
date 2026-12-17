package gitobj

import (
	"bytes"
	"context"
	"strings"
)

// treeOf returns the tree a commit names on its first line.
func treeOf(k kind, commit []byte) ([hashLen]byte, error) {
	line, _, _ := bytes.Cut(commit, []byte("\n"))
	name, found := bytes.CutPrefix(line, []byte("tree "))
	if k != kindCommit || !found {
		return [hashLen]byte{}, ErrCorrupt
	}
	return parseHash(string(name))
}

// blobIn walks rel down from the tree root and returns its blob, if at most maxSize bytes.
func (r *Repo) blobIn(ctx context.Context, root [hashLen]byte, rel string, maxSize int64) ([]byte, error) {
	parts := strings.Split(rel, "/")
	if len(parts) > maxDepth {
		return nil, ErrNotInHead
	}
	h := root
	for i, part := range parts {
		k, tree, err := r.object(ctx, h, maxRefFile)
		if err != nil {
			return nil, err
		}
		if k != kindTree {
			return nil, ErrNotInHead
		}
		mode, entry, found, err := lookup(tree, part)
		if err != nil || !found {
			return nil, errorOr(err, ErrNotInHead)
		}
		isDir := mode == "40000"
		if last := i == len(parts)-1; last == isDir {
			return nil, ErrNotInHead
		}
		h = entry
	}
	k, data, err := r.object(ctx, h, maxSize)
	if err == nil && k != kindBlob {
		return nil, ErrNotInHead
	}
	return data, err
}

// lookup finds name in a tree's entries, each "<mode> <name>\x00<20-byte object name>".
func lookup(tree []byte, name string) (mode string, h [hashLen]byte, found bool, err error) {
	for len(tree) > 0 {
		head, rest, ok := bytes.Cut(tree, []byte{0})
		if !ok || len(rest) < hashLen {
			return "", h, false, ErrCorrupt
		}
		m, entryName, ok := bytes.Cut(head, []byte(" "))
		if !ok {
			return "", h, false, ErrCorrupt
		}
		if string(entryName) == name {
			copy(h[:], rest[:hashLen])
			return string(m), h, true, nil
		}
		tree = rest[hashLen:]
	}
	return "", h, false, nil
}

func errorOr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}
