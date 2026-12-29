//go:build darwin

// Package bpfcap captures the packets that name hosts through /dev/bpf, and reads the names with
// package dnscap.
package bpfcap

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/iSerganov/dashcam/internal/collect/dnscap"
)

const (
	maxDevices = 256
	// bufferSize is the buffer asked of each device. The filter keeps only DNS responses and
	// ClientHellos, so a small one holds a burst; the kernel may grant less.
	bufferSize = 128 << 10
	// bpfAlign is the alignment of each packet in a read buffer (BPF_WORDALIGN).
	bpfAlign  = 4
	ifreqSize = 32
	pollMS    = 1000
)

// Config sets up a Capture.
type Config struct {
	Logger *slog.Logger
	// Interfaces lists the interfaces to capture; nil means every one that is up.
	Interfaces func() ([]net.Interface, error)
	// Rescan is how often new interfaces, such as a VPN's, are looked for; zero means 30 s.
	Rescan time.Duration
}

// Capture reads DNS responses and ClientHellos from every up interface through /dev/bpf. It needs
// root.
type Capture struct {
	logger     *slog.Logger
	interfaces func() ([]net.Interface, error)
	rescan     time.Duration

	mu    sync.Mutex
	stats dnscap.Stats
	open  map[string]bool
}

// New returns a Capture that has not started.
func New(cfg Config) *Capture {
	c := &Capture{
		logger: cfg.Logger, interfaces: cfg.Interfaces, rescan: cfg.Rescan,
		stats: dnscap.Stats{State: dnscap.StateStarting}, open: map[string]bool{},
	}
	if c.interfaces == nil {
		c.interfaces = net.Interfaces
	}
	if c.rescan == 0 {
		c.rescan = 30 * time.Second
	}
	return c
}

// Stats returns how the capture goes.
func (c *Capture) Stats() dnscap.Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

// Run sends the names it learns to out until ctx ends. A batch out cannot take at once is
// dropped, so a busy reader never holds up the capture. Run returns once every reader stopped.
func (c *Capture) Run(ctx context.Context, out chan<- []dnscap.Observation) {
	var wg sync.WaitGroup
	defer wg.Wait()
	tick := time.NewTicker(c.rescan)
	defer tick.Stop()
	for {
		c.scan(ctx, &wg, out)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// scan starts a reader for each up interface that has none.
func (c *Capture) scan(ctx context.Context, wg *sync.WaitGroup, out chan<- []dnscap.Observation) {
	ifaces, err := c.interfaces()
	if err != nil {
		c.fail("listing interfaces failed")
		return
	}
	var lastErr error
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || c.isOpen(ifc.Name) {
			continue
		}
		dev, err := openDevice(ifc.Name)
		if err != nil {
			lastErr = err
			continue
		}
		c.setOpen(ifc.Name)
		wg.Go(func() {
			err := c.read(ctx, dev, out)
			c.setClosed(ifc.Name, ctx.Err() == nil, err)
		})
	}
	if lastErr != nil && c.Stats().Interfaces == 0 {
		c.fail(reasonOf(lastErr))
	}
}

// read decodes what dev captures until ctx ends or a read fails, and returns the failure.
func (c *Capture) read(ctx context.Context, dev device, out chan<- []dnscap.Observation) error {
	defer func() { _ = unix.Close(dev.fd) }()
	// A read asks for the buffer size the device granted; another size can fail with EINVAL.
	buf := make([]byte, dev.size)
	for ctx.Err() == nil {
		// Poll with a timeout, so a quiet interface still notices that ctx ended.
		ready, err := unix.Poll([]unix.PollFd{{Fd: int32(dev.fd), Events: unix.POLLIN}}, pollMS) //nolint:gosec // a file descriptor fits in int32
		if ready == 0 || errors.Is(err, unix.EINTR) {
			continue
		}
		n, err := unix.Read(dev.fd, buf)
		if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
			continue
		}
		if err != nil {
			// Most often the interface went away; a later scan opens it again if it comes back.
			return err
		}
		packets, names := c.decode(buf[:n], dev.link)
		c.count(packets, names, out)
	}
	return nil
}

// Where bpf_hdr's fields sit, from x/sys's definition of it for this architecture.
var (
	hdrSize  = int(unsafe.Sizeof(unix.BpfHdr{}))
	caplenAt = int(unsafe.Offsetof(unix.BpfHdr{}.Caplen))
	hdrlenAt = int(unsafe.Offsetof(unix.BpfHdr{}.Hdrlen))
)

// decode walks the packets of one read: each is a bpf_hdr, the packet, and padding to bpfAlign.
func (c *Capture) decode(buf []byte, link int) (int64, []dnscap.Observation) {
	var (
		packets int64
		names   []dnscap.Observation
	)
	for off := 0; off+hdrSize <= len(buf); {
		caplen := int(binary.NativeEndian.Uint32(buf[off+caplenAt:]))
		hdrlen := int(binary.NativeEndian.Uint16(buf[off+hdrlenAt:]))
		start, end := off+hdrlen, off+hdrlen+caplen
		if hdrlen == 0 || end > len(buf) {
			break
		}
		packets++
		names = append(names, dnscap.Decode(link, buf[start:end])...)
		off += (hdrlen + caplen + bpfAlign - 1) &^ (bpfAlign - 1)
	}
	return packets, names
}

func (c *Capture) count(packets int64, names []dnscap.Observation, out chan<- []dnscap.Observation) {
	dropped := int64(0)
	if len(names) > 0 {
		select {
		case out <- names:
		default:
			dropped = 1
		}
	}
	c.mu.Lock()
	c.stats.Packets += packets
	c.stats.Names += int64(len(names))
	c.stats.Dropped += dropped
	c.mu.Unlock()
}

func (c *Capture) isOpen(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.open[name]
}

func (c *Capture) setOpen(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.open[name] = true
	c.stats.Interfaces = len(c.open)
	c.stats.State, c.stats.Reason = dnscap.StateRunning, ""
}

// setClosed forgets the reader of name. When it was the last one and stopped while the capture
// still runs, the capture is unavailable until a scan opens an interface again.
func (c *Capture) setClosed(name string, running bool, err error) {
	c.mu.Lock()
	delete(c.open, name)
	c.stats.Interfaces = len(c.open)
	last := running && c.stats.Interfaces == 0
	c.mu.Unlock()
	if last {
		c.fail(readReasonOf(err))
	}
}

func (c *Capture) fail(reason string) {
	c.mu.Lock()
	first := c.stats.State != dnscap.StateUnavailable
	c.stats.State, c.stats.Reason = dnscap.StateUnavailable, reason
	c.mu.Unlock()
	if first && c.logger != nil {
		c.logger.Warn("DNS capture is unavailable; hosts are named only by address", "reason", reason)
	}
}

// readReasonOf says why the last reader stopped, without the interface's name.
func readReasonOf(err error) string {
	if err == nil {
		return "every capture device stopped"
	}
	return "reading /dev/bpf failed: " + err.Error()
}

// reasonOf says why a device could not be opened, without the interface's name.
func reasonOf(err error) string {
	switch {
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return "no permission to open /dev/bpf: dashcamd must run as root"
	case errors.Is(err, errNoDevice):
		return "every /dev/bpf device is busy"
	case errors.Is(err, errLink):
		return "no interface has a link type this capture reads"
	}
	return "opening /dev/bpf failed"
}

var (
	errNoDevice = errors.New("no free /dev/bpf device")
	errLink     = errors.New("unsupported link type")
)

// device is an open /dev/bpf device.
type device struct {
	fd, link int
	// size is the buffer size the kernel granted, which every read must ask for.
	size int
}

// openDevice opens a free /dev/bpf device on ifname with the filter.
func openDevice(ifname string) (device, error) {
	var (
		fd  int
		err error
	)
	for i := range maxDevices {
		fd, err = unix.Open("/dev/bpf"+strconv.Itoa(i), unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if !errors.Is(err, unix.EBUSY) {
			break
		}
	}
	if errors.Is(err, unix.EBUSY) || errors.Is(err, unix.ENOENT) {
		return device{}, errNoDevice
	}
	if err != nil {
		return device{}, err
	}
	dev, err := setUp(fd, ifname)
	if err != nil {
		_ = unix.Close(fd)
		return device{}, err
	}
	return dev, nil
}

func setUp(fd int, ifname string) (device, error) {
	if len(ifname) >= ifreqSize/2 {
		return device{}, fmt.Errorf("interface name too long: %w", errLink)
	}
	// The buffer size must be set before the interface. The kernel caps it at the
	// debug.bpf_maxbufsize sysctl, so the size it granted is read back below.
	if err := unix.IoctlSetPointerInt(fd, unix.BIOCSBLEN, bufferSize); err != nil {
		return device{}, err
	}
	// BIOCSETIF reads a struct ifreq, which opens with the interface name; IoctlSetString adds
	// the last zero byte.
	ifreq := ifname + string(make([]byte, ifreqSize-1-len(ifname)))
	if err := unix.IoctlSetString(fd, unix.BIOCSETIF, ifreq); err != nil {
		return device{}, err
	}
	size, err := unix.IoctlGetInt(fd, unix.BIOCGBLEN)
	if err != nil {
		return device{}, err
	}
	link, err := unix.IoctlGetInt(fd, unix.BIOCGDLT)
	if err != nil {
		return device{}, err
	}
	header, ok := dnscap.LinkHeader(link)
	if !ok {
		return device{}, errLink
	}
	for _, req := range []uint{unix.BIOCIMMEDIATE, unix.BIOCSSEESENT} {
		if err := unix.IoctlSetPointerInt(fd, req, 1); err != nil {
			return device{}, err
		}
	}
	raw, err := dnscap.Filter(uint32(header)) //nolint:gosec // a link header is a few bytes
	if err != nil {
		return device{}, err
	}
	insns := make([]unix.BpfInsn, len(raw))
	for i, r := range raw {
		insns[i] = unix.BpfInsn{Code: r.Op, Jt: r.Jt, Jf: r.Jf, K: r.K}
	}
	prog := unix.BpfProgram{Len: uint32(len(insns)), Insns: &insns[0]} //nolint:gosec // the filter is a few dozen instructions
	return device{fd: fd, link: link, size: size}, setFilter(fd, &prog)
}

// setFilter installs prog with BIOCSETF. x/sys has no darwin wrapper for an ioctl that takes a
// pointer to a struct, so this one call is made directly.
func setFilter(fd int, prog *unix.BpfProgram) error {
	//nolint:gosec,staticcheck // G103 and SA1019: no x/sys wrapper takes a *BpfProgram on darwin
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.BIOCSETF), uintptr(unsafe.Pointer(prog)))
	if errno != 0 {
		return errno
	}
	return nil
}
