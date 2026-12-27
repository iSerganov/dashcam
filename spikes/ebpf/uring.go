//go:build linux && ebpf

//nolint:gosec // An io_uring is memory shared with the kernel, so it takes unsafe pointers and fixed-size numbers.
package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The part of <linux/io_uring.h> that one call at a time needs.
const (
	opOpenat = 18
	opRead   = 22
	opWrite  = 23

	offsetSQ   = 0
	offsetCQ   = 0x8000000
	offsetSQEs = 0x10000000

	enterGetEvents = 1
)

type ringParams struct {
	sqEntries, cqEntries, flags, sqThreadCPU, sqThreadIdle, features, wqFD uint32
	_                                                                      [3]uint32

	sq struct {
		head, tail, mask, entries, flags, dropped, array, _ uint32
		_                                                   uint64
	}
	cq struct {
		head, tail, mask, entries, overflow, cqes, flags, _ uint32
		_                                                   uint64
	}
}

type ringOp struct {
	opcode, _ uint8
	_         uint16
	fd        int32
	offset    uint64
	address   unsafe.Pointer
	length    uint32
	opFlags   uint32
	_         [4]uint64
}

func readOp(f *os.File, buf []byte) ringOp {
	return ringOp{opcode: opRead, fd: fileFD(f), address: unsafe.Pointer(&buf[0]), length: uint32(len(buf))}
}

func writeOp(f *os.File, buf []byte) ringOp {
	op := readOp(f, buf)
	op.opcode = opWrite
	return op
}

func openOp(path string) (ringOp, error) {
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return ringOp{}, err
	}
	return ringOp{opcode: opOpenat, fd: unix.AT_FDCWD, address: unsafe.Pointer(name), opFlags: unix.O_RDONLY | unix.O_CLOEXEC}, nil
}

func fileFD(f *os.File) int32 { return int32(f.Fd()) }

// ringCall makes one call through a new io_uring, waits for it and returns its result.
func ringCall(op ringOp) (_ int, err error) {
	var params ringParams
	fd, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, 1, uintptr(unsafe.Pointer(&params)), 0)
	if errno != 0 {
		return 0, fmt.Errorf("io_uring_setup: %w", errno)
	}
	defer func() { err = errors.Join(err, unix.Close(int(fd))) }()

	page := os.Getpagesize()
	maps := make([][]byte, 0, 3)
	defer func() {
		for _, m := range maps {
			err = errors.Join(err, unix.Munmap(m))
		}
	}()
	for _, offset := range []int64{offsetSQ, offsetCQ, offsetSQEs} {
		m, err := unix.Mmap(int(fd), offset, page, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED|unix.MAP_POPULATE)
		if err != nil {
			return 0, fmt.Errorf("map the io_uring: %w", err)
		}
		maps = append(maps, m)
	}
	sq, cq, sqes := maps[0], maps[1], maps[2]

	*(*ringOp)(unsafe.Pointer(&sqes[0])) = op
	*(*uint32)(unsafe.Pointer(&sq[params.sq.array])) = 0
	atomic.AddUint32((*uint32)(unsafe.Pointer(&sq[params.sq.tail])), 1)
	_, _, errno = unix.Syscall6(unix.SYS_IO_URING_ENTER, fd, 1, 1, enterGetEvents, 0, 0)
	runtime.KeepAlive(op)
	if errno != 0 {
		return 0, fmt.Errorf("io_uring_enter: %w", errno)
	}
	// A completion is the caller's 8 byte tag, then the result.
	result := *(*int32)(unsafe.Pointer(&cq[params.cq.cqes+8]))
	if result < 0 {
		return 0, fmt.Errorf("io_uring: %w", unix.Errno(-result))
	}
	return int(result), nil
}
