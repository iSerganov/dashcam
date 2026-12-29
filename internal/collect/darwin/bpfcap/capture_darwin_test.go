//go:build darwin

package bpfcap

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"golang.org/x/sys/unix"

	"github.com/iSerganov/dashcam/internal/collect/dnscap"
)

type CaptureSuite struct {
	suite.Suite
}

func TestCaptureSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(CaptureSuite))
}

func (s *CaptureSuite) TestUnavailableWhenNoInterfaceCanBeCaptured() {
	tests := []struct {
		name       string
		interfaces func() ([]net.Interface, error)
		want       string
	}{
		{
			"an interface that does not exist",
			func() ([]net.Interface, error) { return []net.Interface{{Name: "dcnone0", Flags: net.FlagUp}}, nil },
			dnscap.StateUnavailable,
		},
		{"interfaces that cannot be listed", func() ([]net.Interface, error) { return nil, errors.New("boom") }, dnscap.StateUnavailable},
		{
			"an interface that is down is not tried",
			func() ([]net.Interface, error) { return []net.Interface{{Name: "dcnone0"}}, nil },
			dnscap.StateStarting,
		},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			c := New(Config{Interfaces: tc.interfaces, Rescan: time.Hour})
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				c.Run(ctx, make(chan []dnscap.Observation, 1))
				close(done)
			}()
			s.Eventually(func() bool { return c.Stats().State == tc.want }, 5*time.Second, 5*time.Millisecond)
			cancel()
			<-done
			st := c.Stats()
			s.Equal(tc.want, st.State)
			s.Zero(st.Interfaces)
			s.NotContains(st.Reason, "dcnone0", "the reason names no interface")
		})
	}
}

func (s *CaptureSuite) TestStateFollowsTheReaders() {
	tests := []struct {
		name       string
		closes     []string
		running    bool
		want       string
		wantReason string
	}{
		{"one reader of two stops", []string{"a"}, true, dnscap.StateRunning, ""},
		{"the last reader fails", []string{"a", "b"}, true, dnscap.StateUnavailable, "reading /dev/bpf failed: invalid argument"},
		{"every reader stops as the capture ends", []string{"a", "b"}, false, dnscap.StateRunning, ""},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			c := New(Config{})
			c.setOpen("a")
			c.setOpen("b")
			for _, name := range tc.closes {
				c.setClosed(name, tc.running, unix.EINVAL)
			}
			st := c.Stats()
			s.Equal(tc.want, st.State)
			s.Equal(tc.wantReason, st.Reason)
			s.Equal(2-len(tc.closes), st.Interfaces)
		})
	}
}

func (s *CaptureSuite) TestReasonsNameTheCause() {
	tests := []struct {
		err  error
		want string
	}{
		{unix.EACCES, "no permission to open /dev/bpf: dashcamd must run as root"},
		{unix.EPERM, "no permission to open /dev/bpf: dashcamd must run as root"},
		{errNoDevice, "every /dev/bpf device is busy"},
		{errLink, "no interface has a link type this capture reads"},
		{unix.ENXIO, "opening /dev/bpf failed"},
	}
	for _, tc := range tests {
		s.Equal(tc.want, reasonOf(tc.err), tc.err.Error())
	}
}

func (s *CaptureSuite) TestDecodeWalksEveryPacketOfARead() {
	answer := []byte{
		0x45, 0, 0, 0, 0, 0, 0, 0, 64, 17, 0, 0, 192, 0, 2, 53, 192, 0, 2, 10, // IPv4
		0, 53, 0xc3, 0x50, 0, 0, 0, 0, // UDP
		0x12, 0x34, 0x81, 0x80, 0, 1, 0, 1, 0, 0, 0, 0, // DNS header
		1, 'a', 4, 't', 'e', 's', 't', 0, 0, 1, 0, 1, // question a.test
		0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 198, 51, 100, 7, // answer
	}
	binary.BigEndian.PutUint16(answer[2:], uint16(len(answer)))     //nolint:gosec // a short test packet
	binary.BigEndian.PutUint16(answer[24:], uint16(len(answer)-20)) //nolint:gosec // a short test packet
	noise := []byte{0x45, 0, 0, 20}
	packets := [][]byte{answer, noise, answer}
	buf := make([]byte, 0, 3*(hdrSize+len(answer)+bpfAlign))
	for _, pkt := range packets {
		buf = append(buf, bpfRecord(pkt)...)
	}

	c := New(Config{})
	read, names := c.decode(buf, dnscap.LinkRaw)

	s.Equal(int64(len(packets)), read)
	s.Require().Len(names, 2)
	s.Equal(dnscap.Observation{Addr: netip.MustParseAddr("198.51.100.7"), Name: "a.test", TTL: time.Minute}, names[0])

	read, _ = c.decode(buf[:len(buf)-3], dnscap.LinkRaw)
	s.Equal(int64(2), read, "a packet cut by the end of the read is not read")
}

// bpfRecord is pkt as a read from /dev/bpf holds it: a bpf_hdr, the packet, and padding.
func bpfRecord(pkt []byte) []byte {
	b := make([]byte, hdrSize, hdrSize+len(pkt)+bpfAlign)
	binary.NativeEndian.PutUint32(b[caplenAt:], uint32(len(pkt))) //nolint:gosec // a short test packet
	binary.NativeEndian.PutUint16(b[hdrlenAt:], uint16(hdrSize))  //nolint:gosec // a bpf_hdr is a few bytes
	b = append(b, pkt...)
	for len(b)%bpfAlign != 0 {
		b = append(b, 0)
	}
	return b
}
