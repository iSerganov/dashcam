package service

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

const stagingPattern = ".staging-*"

// staging holds the new files until all are ready, and then the files they replaced until dashcamd
// runs. It is in programDir, where no other user can change them, on the volume of every target, so
// a rename moves each file into place.
type staging struct {
	dir   string
	files []*stagedFile
	// daemon is the dashcamd that will run: the staged one, or the installed one when the install
	// runs from the installed files.
	daemon string
	// kept says that dir holds the only copy of the earlier install, so discard must leave it.
	kept bool
}

type stagedFile struct {
	fresh, old, target string
	placed, saved      bool
}

// stage copies the files to install and writes the LaunchDaemon's plist, all in a new staging
// folder. The staging it returns with an error can be discarded.
func (i *Installer) stage(flags []string) (*staging, error) {
	st := &staging{daemon: i.at(daemonPath)}
	if err := i.makeProgramDirs(); err != nil {
		return st, err
	}
	var err error
	if st.dir, err = os.MkdirTemp(i.at(programDir), stagingPattern); err != nil {
		return st, err
	}
	for _, name := range []string{"dashcam", "dashcamd"} {
		if err := i.stageCopy(st, name, i.at(filepath.Join(binDir, name))); err != nil {
			return st, err
		}
	}
	err = i.stageCopy(st, filepath.Base(appPath), i.at(appPath))
	if errors.Is(err, ErrIncomplete) {
		i.say("no Dashcam.app next to dashcam: the menu bar app is left as it is")
		err = nil
	}
	return st, errors.Join(err,
		i.stageText(st, i.at(plistPath), launchdPlist(flags)),
		i.stageText(st, i.at(pathsPath), binDir+"\n"))
}

func (i *Installer) makeProgramDirs() error {
	for _, dir := range []string{i.at(programDir), i.at(binDir)} {
		if err := errors.Join(makeDir(dir, 0o755), i.Chown(dir, rootUID, wheelGID)); err != nil {
			return err
		}
	}
	return nil
}

// makeDir makes dir and its parents. It sets dir's mode apart, because the umask of the shell that
// runs the install must not decide who can open it.
func makeDir(dir string, mode fs.FileMode) error {
	if err := os.MkdirAll(dir, mode); err != nil {
		return err
	}
	return os.Chmod(dir, mode)
}

// stageCopy stages name of the source folder for target, unless it is the installed file itself.
func (i *Installer) stageCopy(st *staging, name, target string) error {
	src := filepath.Join(i.Source, name)
	info, err := os.Stat(src)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrIncomplete, src)
	}
	if err != nil {
		return err
	}
	if installed, err := os.Stat(target); err == nil && os.SameFile(info, installed) {
		return nil
	}
	f := st.add(target)
	if target == i.at(daemonPath) {
		st.daemon = f.fresh
	}
	return i.copyTree(src, f.fresh)
}

func (i *Installer) stageText(st *staging, target, text string) error {
	f := st.add(target)
	const mode = 0o644
	if err := os.WriteFile(f.fresh, []byte(text), mode); err != nil {
		return err
	}
	return errors.Join(os.Chmod(f.fresh, mode), i.Chown(f.fresh, rootUID, wheelGID))
}

// add gives target a place in the staging folder for its new file and for the one it replaces.
func (st *staging) add(target string) *stagedFile {
	base := filepath.Join(st.dir, strconv.Itoa(len(st.files))+"-"+filepath.Base(target))
	f := &stagedFile{fresh: base + ".new", old: base + ".old", target: target}
	st.files = append(st.files, f)
	return f
}

// swap moves each target's file into the staging folder and its new one into its place.
func (st *staging) swap() error {
	for _, f := range st.files {
		err := os.Rename(f.target, f.old)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		f.saved = err == nil
		if err := os.Rename(f.fresh, f.target); err != nil {
			return err
		}
		f.placed = true
	}
	return nil
}

// undo reverts what swap did, also when it stopped half way.
func (st *staging) undo() error {
	var errs []error
	for _, f := range st.files {
		if f.placed {
			errs = append(errs, os.Rename(f.target, f.fresh))
		}
		if f.saved {
			errs = append(errs, os.Rename(f.old, f.target))
		}
	}
	return errors.Join(errs...)
}

// keep makes discard leave the staging folder when it holds files that swap replaced, and returns an
// error that says where they are.
func (st *staging) keep() error {
	if !slices.ContainsFunc(st.files, func(f *stagedFile) bool { return f.saved }) {
		return nil
	}
	st.kept = true
	return fmt.Errorf("the earlier install could not be put back: its files are kept in %s, and end in .old", st.dir)
}

// discardLeftovers removes the staging folders of earlier installs that failed or were killed. Only
// a dashcamd that runs makes the files in them useless.
func (i *Installer) discardLeftovers() error {
	leftovers, err := filepath.Glob(filepath.Join(i.at(programDir), stagingPattern))
	for _, dir := range leftovers {
		err = errors.Join(err, os.RemoveAll(dir))
	}
	return err
}

// discard removes the staging folder, and the program folders when nothing is installed in them.
func (i *Installer) discard(st *staging) error {
	if st.dir == "" || st.kept {
		return nil
	}
	if err := os.RemoveAll(st.dir); err != nil {
		return err
	}
	for _, dir := range []string{i.at(binDir), i.at(programDir)} {
		if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
			if err := os.Remove(dir); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyTree copies the file or folder src to dst, owned by root and writable by no one else.
func (i *Installer) copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			err = makeDir(to, 0o755)
		case d.Type().IsRegular():
			err = copyFile(path, to)
		default:
			return fmt.Errorf("copy %s: it is neither a file nor a folder", path)
		}
		return errors.Join(err, i.Chown(to, rootUID, wheelGID))
	})
}

func copyFile(src, dst string) (err error) {
	in, err := os.Open(filepath.Clean(src))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if info.Mode()&0o111 != 0 {
		mode = 0o755
	}
	out, err := os.OpenFile(filepath.Clean(dst), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	// The umask of the shell that runs the install must not decide who can run dashcam.
	return errors.Join(err, out.Chmod(mode), out.Close())
}
