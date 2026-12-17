// Package gitobj reads the content a path has in a git repository's HEAD commit straight from
// the repository's files: loose objects, pack index v2 and packfiles with their deltas. It never
// runs git, since a repository's config can name commands that git would run (decision 7). Every
// read stays inside the repository's git folder, opens only regular files whose content is on a
// local disk, and is bounded in size, so a repository an agent crafted can make a read fail but
// cannot make it escape, block or exhaust memory. A git folder must belong to the owner of its
// work tree, so a work tree cannot name another user's repository.
package gitobj

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Errors that Blob returns.
var (
	// ErrNoRepo is returned for a path in no git work tree.
	ErrNoRepo = errors.New("gitobj: not in a git work tree")
	// ErrNotInHead is returned for a path HEAD's tree does not hold, such as an untracked file.
	ErrNotInHead = errors.New("gitobj: path not in HEAD")
	// ErrTooLarge is returned for an object, a delta chain or a ref file over its bound.
	ErrTooLarge = errors.New("gitobj: too large")
	// ErrCorrupt is returned for data that is not what git writes, and for a repository file
	// that is not a regular file.
	ErrCorrupt = errors.New("gitobj: corrupt repository data")
	// ErrNotLocal is returned for a repository on a network volume, and for a repository file
	// whose content is in cloud storage, not on disk.
	ErrNotLocal = errors.New("gitobj: repository not on a local disk")
	// ErrNotOwned is returned for a git folder that another user owns than the work tree's owner.
	ErrNotOwned = errors.New("gitobj: git folder owned by another user")
)

const (
	// maxDepth is how many folders Find climbs, and how many links of symbolic refs and deltas
	// it follows.
	maxDepth = 64
	// maxRefFile is the largest HEAD, ref, .git or packed-refs file read.
	maxRefFile = 4 << 20
	// hashLen is the length of a SHA-1 object name; SHA-256 repositories are not read.
	hashLen = 20
)

// Repo is a repository whose objects are read from its git folder.
type Repo struct {
	// git is the folder HEAD is in; common holds the objects and refs, and differs from git only
	// in a linked work tree.
	git, common *os.Root
	// workTree is the work tree's root folder.
	workTree string
	packs    []*pack
}

// Find returns the repository whose work tree holds path, and path relative to that work tree
// in git's form. It climbs from path's folder to the first one holding .git, a folder or a file
// that names the git folder, as a linked work tree or a submodule has.
func Find(path string) (*Repo, string, error) {
	dir := filepath.Dir(path)
	for range maxDepth {
		info, err := os.Lstat(filepath.Join(dir, ".git"))
		if err == nil {
			repo, err := open(dir, info)
			if err != nil {
				return nil, "", err
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return nil, "", errors.Join(err, repo.Close())
			}
			return repo, filepath.ToSlash(rel), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return nil, "", ErrNoRepo
}

func open(workTree string, dotGit fs.FileInfo) (*Repo, error) {
	gitDir := filepath.Join(workTree, ".git")
	switch {
	case dotGit.Mode().IsRegular():
		target, err := readDotGit(workTree)
		if err != nil {
			return nil, err
		}
		name, found := strings.CutPrefix(strings.TrimSpace(string(target)), "gitdir: ")
		if !found {
			return nil, ErrCorrupt
		}
		if !filepath.IsAbs(name) {
			name = filepath.Join(workTree, name)
		}
		gitDir = name
	case !dotGit.IsDir():
		return nil, ErrNoRepo
	}
	git, err := openRoot(workTree, gitDir)
	if err != nil {
		return nil, err
	}
	repo := &Repo{git: git, common: git, workTree: workTree}
	if common, err := readSmall(git, "commondir"); err == nil {
		name := strings.TrimSpace(string(common))
		if !filepath.IsAbs(name) {
			name = filepath.Join(gitDir, name)
		}
		if repo.common, err = openRoot(workTree, name); err != nil {
			return nil, errors.Join(err, git.Close())
		}
	}
	return repo, nil
}

// readDotGit reads the .git file of a linked work tree or a submodule, which names its git folder.
func readDotGit(workTree string) ([]byte, error) {
	root, err := os.OpenRoot(workTree)
	if err != nil {
		return nil, err
	}
	data, err := readSmall(root, ".git")
	return data, errors.Join(err, root.Close())
}

// openRoot opens the folder dir of the repository whose work tree is workTree, if dir is on a
// local volume and has the work tree's owner.
func openRoot(workTree, dir string) (*os.Root, error) {
	if !onLocalVolume(dir) {
		return nil, ErrNotLocal
	}
	tree, err := os.Lstat(workTree)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	want, known := ownerOf(tree)
	if got, _ := ownerOf(info); known && got != want {
		return nil, errors.Join(ErrNotOwned, root.Close())
	}
	return root, nil
}

// Close releases the repository's files.
func (r *Repo) Close() error {
	errs := []error{r.git.Close()}
	if r.common != r.git {
		errs = append(errs, r.common.Close())
	}
	for _, p := range r.packs {
		errs = append(errs, p.close())
	}
	return errors.Join(errs...)
}

// Blob returns the content of rel, a path relative to the work tree, in HEAD's commit, if it
// is at most maxSize bytes long. It returns ErrNotInHead when HEAD has no file at rel, and when
// the repository has no commit yet. It stops with ctx's error between object reads once ctx is
// done.
func (r *Repo) Blob(ctx context.Context, rel string, maxSize int64) ([]byte, error) {
	head, err := r.head()
	if err != nil {
		return nil, err
	}
	k, commit, err := r.object(ctx, head, maxRefFile)
	if err != nil {
		return nil, err
	}
	tree, err := treeOf(k, commit)
	if err != nil {
		return nil, err
	}
	return r.blobIn(ctx, tree, rel, maxSize)
}

// head returns the object name HEAD resolves to, following symbolic refs.
func (r *Repo) head() ([hashLen]byte, error) {
	data, err := readSmall(r.git, "HEAD")
	for range maxDepth {
		if err != nil {
			return [hashLen]byte{}, err
		}
		line := strings.TrimSpace(string(data))
		ref, symbolic := strings.CutPrefix(line, "ref: ")
		if !symbolic {
			return parseHash(line)
		}
		if !strings.HasPrefix(ref, "refs/") || !fs.ValidPath(ref) {
			return [hashLen]byte{}, ErrCorrupt
		}
		data, err = readSmall(r.common, ref)
		if errors.Is(err, fs.ErrNotExist) {
			data, err = r.packedRef(ref)
		}
	}
	return [hashLen]byte{}, ErrCorrupt
}

// packedRef returns the line of ref in packed-refs, or ErrNotInHead for a branch with no commit.
func (r *Repo) packedRef(ref string) ([]byte, error) {
	data, err := readSmall(r.common, "packed-refs")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotInHead
	}
	if err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		name, target, found := strings.Cut(sc.Text(), " ")
		if found && target == ref {
			return []byte(name), nil
		}
	}
	return nil, ErrNotInHead
}

// readSmall reads name in root, if it is at most maxRefFile bytes.
func readSmall(root *os.Root, name string) ([]byte, error) {
	f, err := openIn(root, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxRefFile+1))
	if err == nil && len(data) > maxRefFile {
		err = ErrTooLarge
	}
	return data, err
}

// openIn opens name in root, if it is a regular file whose content is on disk. A FIFO is opened
// without waiting for a writer, then refused.
func openIn(root *os.Root, name string) (*os.File, error) {
	f, err := root.OpenFile(name, openFlags, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil {
		err = checkFile(info)
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func parseHash(s string) ([hashLen]byte, error) {
	var h [hashLen]byte
	if len(s) != 2*hashLen {
		return h, fmt.Errorf("%w: object name %q", ErrCorrupt, s)
	}
	_, err := hex.Decode(h[:], []byte(s))
	if err != nil {
		return h, fmt.Errorf("%w: object name %q", ErrCorrupt, s)
	}
	return h, nil
}
