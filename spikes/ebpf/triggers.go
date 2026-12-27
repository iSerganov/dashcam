//go:build linux && ebpf

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/cilium/ebpf"
	"golang.org/x/sys/unix"
)

// Every trigger makes one kind of call, in a folder of its own. Network ones stay on this machine.

const (
	nobody  = 65534
	content = "content"
)

func spawn(ctx context.Context, _ string) error {
	return exec.CommandContext(ctx, "true").Run()
}

func openFile(path string, flags int) (*os.File, error) {
	return os.OpenFile(path, flags, 0o600) //nolint:gosec // The triggers open only files that they made.
}

func openAndClose(path string) error {
	f, err := openFile(path, os.O_RDONLY)
	if err != nil {
		return err
	}
	return f.Close()
}

func createFile(_ context.Context, dir string) error {
	_, err := newFile(dir)
	return err
}

func newFile(dir string) (string, error) {
	path := filepath.Join(dir, "file")
	return path, os.WriteFile(path, []byte(content), 0o600)
}

func readFile(_ context.Context, dir string) error {
	path, err := newFile(dir)
	if err != nil {
		return err
	}
	f, err := openFile(path, os.O_RDONLY)
	if err != nil {
		return err
	}
	_, err = io.ReadAll(f)
	return errors.Join(err, f.Close())
}

func writeFile(ctx context.Context, dir string) error { return createFile(ctx, dir) }

// onFile creates a file and does something with it while it is open.
func onFile(dir string, do func(f *os.File) error) error {
	path, err := newFile(dir)
	if err != nil {
		return err
	}
	f, err := openFile(path, os.O_RDWR)
	if err != nil {
		return err
	}
	return errors.Join(do(f), f.Close())
}

func readvFile(_ context.Context, dir string) error {
	return onFile(dir, func(f *os.File) error {
		_, err := unix.Readv(int(f.Fd()), [][]byte{make([]byte, 2), make([]byte, 2)})
		return err
	})
}

func writevFile(_ context.Context, dir string) error {
	return onFile(dir, func(f *os.File) error {
		_, err := unix.Writev(int(f.Fd()), [][]byte{[]byte("a"), []byte("b")})
		return err
	})
}

func ringRead(_ context.Context, dir string) error {
	return onFile(dir, func(f *os.File) error {
		_, err := ringCall(readOp(f, make([]byte, len(content))))
		return err
	})
}

func ringWrite(_ context.Context, dir string) error {
	return onFile(dir, func(f *os.File) error {
		_, err := ringCall(writeOp(f, []byte(content)))
		return err
	})
}

// ontoCopy opens a file and an empty one next to it.
func ontoCopy(dir string, do func(from, to int) error) error {
	return onFile(dir, func(from *os.File) error {
		to, err := openFile(filepath.Join(dir, "copy"), os.O_CREATE|os.O_WRONLY)
		if err != nil {
			return err
		}
		return errors.Join(do(int(from.Fd()), int(to.Fd())), to.Close())
	})
}

func copyRange(_ context.Context, dir string) error {
	return ontoCopy(dir, func(from, to int) error {
		_, err := unix.CopyFileRange(from, nil, to, nil, len(content), 0)
		return err
	})
}

func sendFile(_ context.Context, dir string) error {
	return ontoCopy(dir, func(from, to int) error {
		_, err := unix.Sendfile(to, from, nil, len(content))
		return err
	})
}

func makeDir(_ context.Context, dir string) error {
	path := filepath.Join(dir, "folder")
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	return unix.Rmdir(path)
}

// onPath creates a file and does something with its path.
func onPath(dir string, do func(path string) error) error {
	path, err := newFile(dir)
	if err != nil {
		return err
	}
	return do(path)
}

func removeFile(_ context.Context, dir string) error { return onPath(dir, os.Remove) }

func renameFile(_ context.Context, dir string) error {
	return onPath(dir, func(path string) error { return os.Rename(path, path+"2") })
}

func linkFile(_ context.Context, dir string) error {
	return onPath(dir, func(path string) error { return os.Link(path, path+"2") })
}

func symlinkFile(_ context.Context, dir string) error {
	return os.Symlink("nowhere", filepath.Join(dir, "link"))
}

func chmodFile(_ context.Context, dir string) error {
	return onPath(dir, func(path string) error { return os.Chmod(path, 0o400) })
}

func chownFile(_ context.Context, dir string) error {
	return onPath(dir, func(path string) error { return os.Chown(path, nobody, nobody) })
}

func truncateFile(_ context.Context, dir string) error {
	return onPath(dir, func(path string) error { return os.Truncate(path, 1) })
}

func mapFile(_ context.Context, dir string) error {
	return onFile(dir, func(f *os.File) error {
		mapped, err := unix.Mmap(int(f.Fd()), 0, len(content), unix.PROT_WRITE, unix.MAP_SHARED)
		if err != nil {
			return err
		}
		return unix.Munmap(mapped)
	})
}

// exchangeTCP connects to itself, sends a few bytes and reads them.
func exchangeTCP(ctx context.Context, _ string) error {
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	received := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			received <- err
			return
		}
		// Not io.Discard, which would let the kernel move the bytes without a receive call.
		_, err = io.ReadAll(conn)
		received <- errors.Join(err, conn.Close())
	}()
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", listener.Addr().String())
	if err != nil {
		return errors.Join(err, listener.Close())
	}
	_, err = conn.Write([]byte(content))
	return errors.Join(err, conn.Close(), <-received, listener.Close())
}

func exchangeUDP(ctx context.Context, _ string) error {
	server, err := new(net.ListenConfig).ListenPacket(ctx, "udp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	err = sendUDP(ctx, "udp4", server.LocalAddr().String())
	if err == nil {
		_, _, err = server.ReadFrom(make([]byte, len(content)))
	}
	return errors.Join(err, server.Close())
}

func askDNS4(ctx context.Context, _ string) error { return sendUDP(ctx, "udp4", "127.0.0.1:53") }

func askDNS6(ctx context.Context, _ string) error { return sendUDP(ctx, "udp6", "[::1]:53") }

func sendUDP(ctx context.Context, network, address string) error {
	conn, err := new(net.Dialer).DialContext(ctx, network, address)
	if err != nil {
		return err
	}
	_, err = conn.Write([]byte(content))
	return errors.Join(err, conn.Close())
}

func changeUser(ctx context.Context, _ string) error {
	cmd := exec.CommandContext(ctx, "true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: nobody, Gid: nobody}}
	return cmd.Run()
}

// setCapabilities gives this thread the capabilities it already has.
func setCapabilities(_ context.Context, _ string) error {
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&header, &data[0]); err != nil {
		return err
	}
	return unix.Capset(&header, &data[0])
}

// readChildMemory reads from an address that a child has not mapped: the kernel asks for permission first.
func readChildMemory(ctx context.Context, _ string) error {
	cmd := exec.CommandContext(ctx, "sleep", "10")
	if err := cmd.Start(); err != nil {
		return err
	}
	local := []unix.Iovec{{Base: new(byte), Len: 1}}
	_, err := unix.ProcessVMReadv(cmd.Process.Pid, local, []unix.RemoteIovec{{Base: 1, Len: 1}}, 0)
	if errors.Is(err, unix.EFAULT) {
		err = nil
	}
	err = errors.Join(err, cmd.Process.Kill())
	_ = cmd.Wait() // It was killed, which Wait reports as an error.
	return err
}

// loadBadModuleFile offers the kernel a file that is no module. It reads the file, then refuses it.
// The file is open for reading only, as the kernel wants it.
func loadBadModuleFile(_ context.Context, dir string) error {
	return onPath(dir, func(path string) error {
		f, err := openFile(path, os.O_RDONLY)
		if err != nil {
			return err
		}
		return errors.Join(refused(unix.FinitModule(int(f.Fd()), "", 0)), f.Close())
	})
}

// loadBadModule offers zeros. Fewer than an ELF header's 64 bytes are refused before the hook.
func loadBadModule(_ context.Context, _ string) error {
	return refused(unix.InitModule(make([]byte, 4096), ""))
}

// refused accepts the errors for a file that is no module, and for one that a locked down kernel
// refuses because it is not signed.
func refused(err error) error {
	if errors.Is(err, unix.ENOEXEC) || errors.Is(err, unix.EPERM) {
		return nil
	}
	return fmt.Errorf("the kernel did not refuse a bad module as expected: %w", err)
}

func createMap(_ context.Context, _ string) error {
	m, err := ebpf.NewMap(&ebpf.MapSpec{Type: ebpf.Array, KeySize: 4, ValueSize: 4, MaxEntries: 1})
	if err != nil {
		return err
	}
	return m.Close()
}
