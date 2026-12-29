// Package localfile opens the files agents write for reading, in a way that an agent cannot use to
// hang the reader or to point it at another file.
package localfile

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// File is an open file.
type File struct {
	*os.File

	// fd is kept because os.File.Fd can change how the file is read.
	fd int
}

// Info is what a File says about itself.
type Info struct {
	Size  int64
	Dev   int64
	Ino   uint64
	Mtime time.Time
	UID   int
	// Regular is false for a folder, a FIFO, a socket or a device.
	Regular bool
	// Local is false for a file on a network or user-space volume, and for one whose content is
	// still in the cloud: a read of it can wait without end.
	Local bool
}

// Open opens path for reading, without waiting on a FIFO. When any part of path is a symlink it
// fails with unix.ELOOP.
func Open(path string) (*File, error) {
	fd, err := open(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return &File{File: os.NewFile(uintptr(fd), path), fd: fd}, nil
}

// Info describes f as it is now.
func (f *File) Info() (Info, error) {
	var st unix.Stat_t
	if err := unix.Fstat(f.fd, &st); err != nil {
		return Info{}, os.NewSyscallError("fstat", err)
	}
	var fs unix.Statfs_t
	if err := unix.Fstatfs(f.fd, &fs); err != nil {
		return Info{}, os.NewSyscallError("fstatfs", err)
	}
	return Info{
		Size: st.Size, Dev: int64(st.Dev), Ino: st.Ino, Mtime: time.Unix(st.Mtim.Unix()), UID: int(st.Uid),
		Regular: st.Mode&unix.S_IFMT == unix.S_IFREG, Local: local(&st, &fs),
	}, nil
}
