//go:build darwin

package dnscap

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
)

const (
	maxDevices = 256
	bufferSize = 1 << 20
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
	stats Stats
	open  map[string]bool
}

// New returns a Capture that has not started.
func New(cfg Config) *Capture {
	c := &Capture{
		logger: cfg.Logger, interfaces: cfg.Interfaces, rescan: cfg.Rescan,
		stats: Stats{State: StateStarting}, open: map[string]bool{},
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
func (c *Capture) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

// Run sends the names it learns to out until ctx ends. A batch out cannot take at once is
// dropped, so a busy reader never holds up the capture. Run returns once every reader stopped.
func (c *Capture) Run(ctx context.Context, out chan<- []Observation) {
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
func (c *Capture) scan(ctx context.Context, wg *sync.WaitGroup, out chan<- []Observation) {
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
		fd, link, err := openDevice(ifc.Name)
		if err != nil {
			lastErr = err
			continue
		}
		c.setOpen(ifc.Name, true)
		wg.Go(func() {
			defer c.setOpen(ifc.Name, false)
			c.read(ctx, fd, link, out)
		})
	}
	if lastErr != nil && c.Stats().Interfaces == 0 {
		c.fail(reasonOf(lastErr))
	}
}

func (c *Capture) read(ctx context.Context, fd, link int, out chan<- []Observation) {
	defer func() { _ = unix.Close(fd) }()
	buf := make([]byte, bufferSize)
	for ctx.Err() == nil {
		// Poll with a timeout, so a quiet interface still notices that ctx ended.
		ready, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, pollMS) //nolint:gosec // a file descriptor fits in int32
		if ready == 0 || errors.Is(err, unix.EINTR) {
			continue
		}
		n, err := unix.Read(fd, buf)
		if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
			continue
		}
		if err != nil {
			// The interface went away; a later scan opens it again if it comes back.
			return
		}
		packets, names := c.decode(buf[:n], link)
		c.count(packets, names, out)
	}
}

// Where bpf_hdr's fields sit, from x/sys's definition of it for this architecture.
var (
	hdrSize  = int(unsafe.Sizeof(unix.BpfHdr{}))
	caplenAt = int(unsafe.Offsetof(unix.BpfHdr{}.Caplen))
	hdrlenAt = int(unsafe.Offsetof(unix.BpfHdr{}.Hdrlen))
)

// decode walks the packets of one read: each is a bpf_hdr, the packet, and padding to bpfAlign.
func (c *Capture) decode(buf []byte, link int) (int64, []Observation) {
	var (
		packets int64
		names   []Observation
	)
	for off := 0; off+hdrSize <= len(buf); {
		caplen := int(binary.NativeEndian.Uint32(buf[off+caplenAt:]))
		hdrlen := int(binary.NativeEndian.Uint16(buf[off+hdrlenAt:]))
		start, end := off+hdrlen, off+hdrlen+caplen
		if hdrlen == 0 || end > len(buf) {
			break
		}
		packets++
		names = append(names, Decode(link, buf[start:end])...)
		off += (hdrlen + caplen + bpfAlign - 1) &^ (bpfAlign - 1)
	}
	return packets, names
}

func (c *Capture) count(packets int64, names []Observation, out chan<- []Observation) {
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

func (c *Capture) setOpen(name string, open bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if open {
		c.open[name] = true
	} else {
		delete(c.open, name)
	}
	c.stats.Interfaces = len(c.open)
	if c.stats.Interfaces > 0 {
		c.stats.State, c.stats.Reason = StateRunning, ""
	}
}

func (c *Capture) fail(reason string) {
	c.mu.Lock()
	first := c.stats.State != StateUnavailable
	c.stats.State, c.stats.Reason = StateUnavailable, reason
	c.mu.Unlock()
	if first && c.logger != nil {
		c.logger.Warn("DNS capture is unavailable; hosts are named only by address", "reason", reason)
	}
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

// openDevice opens a free /dev/bpf device on ifname with the filter, and returns it with the
// interface's link type.
func openDevice(ifname string) (fd, link int, err error) {
	fd = -1
	for i := range maxDevices {
		fd, err = unix.Open("/dev/bpf"+strconv.Itoa(i), unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if !errors.Is(err, unix.EBUSY) {
			break
		}
	}
	if errors.Is(err, unix.EBUSY) || errors.Is(err, unix.ENOENT) {
		return -1, 0, errNoDevice
	}
	if err != nil {
		return -1, 0, err
	}
	if link, err = setUp(fd, ifname); err != nil {
		_ = unix.Close(fd)
		return -1, 0, err
	}
	return fd, link, nil
}

func setUp(fd int, ifname string) (int, error) {
	if len(ifname) >= ifreqSize/2 {
		return 0, fmt.Errorf("interface name too long: %w", errLink)
	}
	// The buffer size must be set before the interface.
	if err := unix.IoctlSetPointerInt(fd, unix.BIOCSBLEN, bufferSize); err != nil {
		return 0, err
	}
	// BIOCSETIF reads a struct ifreq, which opens with the interface name; IoctlSetString adds
	// the last zero byte.
	ifreq := ifname + string(make([]byte, ifreqSize-1-len(ifname)))
	if err := unix.IoctlSetString(fd, unix.BIOCSETIF, ifreq); err != nil {
		return 0, err
	}
	link, err := unix.IoctlGetInt(fd, unix.BIOCGDLT)
	if err != nil {
		return 0, err
	}
	header, ok := LinkHeader(link)
	if !ok {
		return 0, errLink
	}
	for _, req := range []uint{unix.BIOCIMMEDIATE, unix.BIOCSSEESENT} {
		if err := unix.IoctlSetPointerInt(fd, req, 1); err != nil {
			return 0, err
		}
	}
	raw, err := Filter(uint32(header)) //nolint:gosec // a link header is a few bytes
	if err != nil {
		return 0, err
	}
	insns := make([]unix.BpfInsn, len(raw))
	for i, r := range raw {
		insns[i] = unix.BpfInsn{Code: r.Op, Jt: r.Jt, Jf: r.Jf, K: r.K}
	}
	prog := unix.BpfProgram{Len: uint32(len(insns)), Insns: &insns[0]} //nolint:gosec // the filter is a few dozen instructions
	return link, setFilter(fd, &prog)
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
