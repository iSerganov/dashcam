//go:build linux && ebpf

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/cilium/ebpf"
	"golang.org/x/sys/unix"
)

// Every trigger makes one kind of call, in a folder of its own. Network ones stay on this machine.

const (
	nobody  = 65534
	content = "content"

	loopback4  = "127.0.0.1:0"
	dnsServer4 = "127.0.0.1:53"
	dnsServer6 = "[::1]:53"
)

func spawn(ctx context.Context, _ string, count counted) error {
	return count(exec.CommandContext(ctx, "true").Run)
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

func newFile(dir string) (string, error) {
	path := filepath.Join(dir, "file")
	return path, os.WriteFile(path, []byte(content), 0o600)
}

func createFile(_ context.Context, dir string, count counted) error {
	return count(func() error {
		_, err := newFile(dir)
		return err
	})
}

// onPath creates a file and counts what do does with its path.
func onPath(do func(path string) error) trigger {
	return func(_ context.Context, dir string, count counted) error {
		path, err := newFile(dir)
		if err != nil {
			return err
		}
		return count(func() error { return do(path) })
	}
}

// onFile creates and opens a file, and counts what do does with it.
func onFile(do func(f *os.File) error) trigger {
	return func(_ context.Context, dir string, count counted) error {
		path, err := newFile(dir)
		if err != nil {
			return err
		}
		f, err := openFile(path, os.O_RDWR)
		if err != nil {
			return err
		}
		return errors.Join(count(func() error { return do(f) }), f.Close())
	}
}

// ontoCopy opens a file and an empty one next to it, and counts what do does with them.
func ontoCopy(do func(from, to int) error) trigger {
	return func(_ context.Context, dir string, count counted) error {
		path, err := newFile(dir)
		if err != nil {
			return err
		}
		from, err := openFile(path, os.O_RDONLY)
		if err != nil {
			return err
		}
		to, err := openFile(path+"-copy", os.O_CREATE|os.O_WRONLY)
		if err != nil {
			return errors.Join(err, from.Close())
		}
		err = count(func() error { return do(int(from.Fd()), int(to.Fd())) })
		return errors.Join(err, to.Close(), from.Close())
	}
}

// closeFile closes a file that nothing else has open.
func closeFile(_ context.Context, dir string, count counted) error {
	path, err := newFile(dir)
	if err != nil {
		return err
	}
	f, err := openFile(path, os.O_RDONLY)
	if err != nil {
		return err
	}
	return count(f.Close)
}

var (
	openForReading = onPath(openAndClose)
	removeFile     = onPath(os.Remove)
	renameFile     = onPath(func(path string) error { return os.Rename(path, path+"2") })
	linkFile       = onPath(func(path string) error { return os.Link(path, path+"2") })
	chmodFile      = onPath(func(path string) error { return os.Chmod(path, 0o400) })
	chownFile      = onPath(func(path string) error { return os.Chown(path, nobody, nobody) })
	truncateFile   = onPath(func(path string) error { return os.Truncate(path, 1) })

	readFile = onFile(func(f *os.File) error {
		_, err := f.Read(make([]byte, len(content)))
		return err
	})
	writeFile = onFile(func(f *os.File) error {
		_, err := f.WriteString(content)
		return err
	})
	readvFile = onFile(func(f *os.File) error {
		_, err := unix.Readv(int(f.Fd()), [][]byte{make([]byte, 2), make([]byte, 2)})
		return err
	})
	writevFile = onFile(func(f *os.File) error {
		_, err := unix.Writev(int(f.Fd()), [][]byte{[]byte("a"), []byte("b")})
		return err
	})
	ringRead = onFile(func(f *os.File) error {
		_, err := ringCall(readOp(f, make([]byte, len(content))))
		return err
	})
	ringWrite = onFile(func(f *os.File) error {
		_, err := ringCall(writeOp(f, []byte(content)))
		return err
	})
	mapFile = onFile(func(f *os.File) error {
		mapped, err := unix.Mmap(int(f.Fd()), 0, len(content), unix.PROT_WRITE, unix.MAP_SHARED)
		if err != nil {
			return err
		}
		return unix.Munmap(mapped)
	})

	copyRange = ontoCopy(func(from, to int) error {
		_, err := unix.CopyFileRange(from, nil, to, nil, len(content), 0)
		return err
	})
	sendFile = ontoCopy(func(from, to int) error {
		_, err := unix.Sendfile(to, from, nil, len(content))
		return err
	})
)

func makeDir(_ context.Context, dir string, count counted) error {
	return count(func() error { return os.Mkdir(filepath.Join(dir, "folder"), 0o700) })
}

func removeDir(_ context.Context, dir string, count counted) error {
	path := filepath.Join(dir, "folder")
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	return count(func() error { return unix.Rmdir(path) })
}

func symlinkFile(_ context.Context, dir string, count counted) error {
	return count(func() error { return os.Symlink("nowhere", filepath.Join(dir, "link")) })
}

func listenTCP(ctx context.Context, _ string, count counted) error {
	return count(func() error {
		listener, err := new(net.ListenConfig).Listen(ctx, "tcp4", loopback4)
		if err != nil {
			return err
		}
		return listener.Close()
	})
}

// connectTCP counts the connect alone: the kernel completes it before anyone accepts.
func connectTCP(ctx context.Context, _ string, count counted) error {
	return withListener(ctx, func(listener net.Listener) error {
		var conn net.Conn
		err := count(func() (err error) {
			conn, err = dialTCP(ctx, listener)
			return err
		})
		if err != nil {
			return err
		}
		return conn.Close()
	})
}

func acceptTCP(ctx context.Context, _ string, count counted) error {
	return withListener(ctx, func(listener net.Listener) error {
		client, err := dialTCP(ctx, listener)
		if err != nil {
			return err
		}
		var server net.Conn
		err = count(func() (err error) {
			server, err = listener.Accept()
			return err
		})
		if err == nil {
			err = server.Close()
		}
		return errors.Join(err, client.Close())
	})
}

func closeTCP(ctx context.Context, _ string, count counted) error {
	return withListener(ctx, func(listener net.Listener) error {
		conn, err := dialTCP(ctx, listener)
		if err != nil {
			return err
		}
		return count(conn.Close)
	})
}

func sendTCP(ctx context.Context, _ string, count counted) error {
	return withListener(ctx, func(listener net.Listener) error {
		conn, err := dialTCP(ctx, listener)
		if err != nil {
			return err
		}
		return errors.Join(count(func() error { return send(conn) }), conn.Close())
	})
}

func receiveTCP(ctx context.Context, _ string, count counted) error {
	return withListener(ctx, func(listener net.Listener) error {
		client, err := dialTCP(ctx, listener)
		if err != nil {
			return err
		}
		server, err := listener.Accept()
		if err != nil {
			return errors.Join(err, client.Close())
		}
		err = send(client)
		if err == nil {
			err = count(func() error {
				_, err := server.Read(make([]byte, len(content)))
				return err
			})
		}
		return errors.Join(err, server.Close(), client.Close())
	})
}

func withListener(ctx context.Context, do func(listener net.Listener) error) error {
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp4", loopback4)
	if err != nil {
		return err
	}
	return errors.Join(do(listener), listener.Close())
}

func dialTCP(ctx context.Context, listener net.Listener) (net.Conn, error) {
	return new(net.Dialer).DialContext(ctx, "tcp4", listener.Addr().String())
}

func send(conn net.Conn) error {
	_, err := conn.Write([]byte(content))
	return err
}

func receiveUDP(ctx context.Context, _ string, count counted) error {
	server, err := new(net.ListenConfig).ListenPacket(ctx, "udp4", loopback4)
	if err != nil {
		return err
	}
	err = sendUDP(ctx, "udp4", server.LocalAddr().String())
	if err == nil {
		err = count(func() error {
			_, _, err := server.ReadFrom(make([]byte, len(content)))
			return err
		})
	}
	return errors.Join(err, server.Close())
}

func askDNS4(ctx context.Context, _ string, count counted) error {
	return count(func() error { return sendUDP(ctx, "udp4", dnsServer4) })
}

func askDNS6(ctx context.Context, _ string, count counted) error {
	return count(func() error { return sendUDP(ctx, "udp6", dnsServer6) })
}

func sendUDP(ctx context.Context, network, address string) error {
	conn, err := new(net.Dialer).DialContext(ctx, network, address)
	if err != nil {
		return err
	}
	return errors.Join(send(conn), conn.Close())
}

// changeUser changes the user of one thread. Go ends a thread whose goroutine returns while locked to
// it, so nothing else runs as that user. Starting a program as the user would not do: every exec
// calls commit_creds.
func changeUser(_ context.Context, _ string, count counted) error {
	return count(func() error {
		done := make(chan error)
		go func() {
			runtime.LockOSThread()
			_, _, errno := unix.RawSyscall(unix.SYS_SETRESUID, nobody, nobody, nobody)
			if errno != 0 {
				done <- fmt.Errorf("setresuid: %w", errno)
				return
			}
			done <- nil
		}()
		return <-done
	})
}

// setCapabilities gives this thread the capabilities it already has.
func setCapabilities(_ context.Context, _ string, count counted) error {
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&header, &data[0]); err != nil {
		return err
	}
	return count(func() error { return unix.Capset(&header, &data[0]) })
}

// readChildMemory reads from an address that a child has not mapped: the kernel asks for permission first.
func readChildMemory(ctx context.Context, _ string, count counted) error {
	cmd := exec.CommandContext(ctx, "sleep", "10")
	if err := cmd.Start(); err != nil {
		return err
	}
	err := count(func() error {
		local := []unix.Iovec{{Base: new(byte), Len: 1}}
		_, err := unix.ProcessVMReadv(cmd.Process.Pid, local, []unix.RemoteIovec{{Base: 1, Len: 1}}, 0)
		if errors.Is(err, unix.EFAULT) {
			return nil
		}
		return err
	})
	err = errors.Join(err, cmd.Process.Kill())
	_ = cmd.Wait() // It was killed, which Wait reports as an error.
	return err
}

// loadBadModuleFile offers the kernel a file that is no module. It reads the file, then refuses it.
// The file is open for reading only, as the kernel wants it.
func loadBadModuleFile(_ context.Context, dir string, count counted) error {
	path, err := newFile(dir)
	if err != nil {
		return err
	}
	f, err := openFile(path, os.O_RDONLY)
	if err != nil {
		return err
	}
	err = count(func() error { return refused(unix.FinitModule(int(f.Fd()), "", 0)) })
	return errors.Join(err, f.Close())
}

// loadBadModule offers zeros. Fewer than an ELF header's 64 bytes are refused before the hook.
func loadBadModule(_ context.Context, _ string, count counted) error {
	return count(func() error { return refused(unix.InitModule(make([]byte, 4096), "")) })
}

// refused accepts the errors for a file that is no module, and for one that a locked down kernel
// refuses because it is not signed.
func refused(err error) error {
	if errors.Is(err, unix.ENOEXEC) || errors.Is(err, unix.EPERM) {
		return nil
	}
	return fmt.Errorf("the kernel did not refuse a bad module as expected: %w", err)
}

func createMap(_ context.Context, _ string, count counted) error {
	return count(func() error {
		m, err := ebpf.NewMap(&ebpf.MapSpec{Type: ebpf.Array, KeySize: 4, ValueSize: 4, MaxEntries: 1})
		if err != nil {
			return err
		}
		return m.Close()
	})
}
