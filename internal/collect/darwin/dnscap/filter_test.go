package dnscap_test

import (
	"testing"

	"github.com/stretchr/testify/suite"
	"golang.org/x/net/bpf"

	"github.com/iSerganov/dashcam/internal/collect/darwin/dnscap"
)

type FilterSuite struct {
	suite.Suite
}

func TestFilterSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(FilterSuite))
}

func (s *FilterSuite) TestKeepsOnlyDNSResponsesAndClientHellos() {
	tests := filterCases()
	links := []struct {
		name string
		link int
		wrap func([]byte) []byte
	}{
		{"Ethernet", dnscap.LinkEthernet, ether},
		{"loopback", dnscap.LinkNull, null},
		{"tunnel", dnscap.LinkRaw, func(ip []byte) []byte { return ip }},
	}
	for _, l := range links {
		header, ok := dnscap.LinkHeader(l.link)
		s.Require().True(ok)
		raw, err := dnscap.Filter(uint32(header)) //nolint:gosec // a link header is a few bytes
		s.Require().NoError(err)
		prog, _ := bpf.Disassemble(raw)
		vm, err := bpf.NewVM(prog)
		s.Require().NoError(err)
		for _, tc := range tests {
			s.Run(l.name+": "+tc.name, func() {
				kept, err := vm.Run(l.wrap(append([]byte(nil), tc.ip...)))
				s.Require().NoError(err)
				s.Equal(tc.keep, kept > 0)
				if tc.keep {
					s.Equal(dnscap.SnapLen, kept)
				}
			})
		}
	}
	s.Run("an ARP frame on Ethernet", func() {
		raw, err := dnscap.Filter(14)
		s.Require().NoError(err)
		prog, _ := bpf.Disassemble(raw)
		vm, err := bpf.NewVM(prog)
		s.Require().NoError(err)
		arp := append(make([]byte, 12), 0x08, 0x06, 0, 1, 8, 0, 6, 4, 0, 1)
		kept, err := vm.Run(append(arp, make([]byte, 20)...))
		s.Require().NoError(err)
		s.Zero(kept)
	})
}

func fragmentIP(ip []byte) []byte {
	ip[6] |= 0x20
	return ip
}

// filterCases are IP packets and whether the filter keeps them.
func filterCases() []filterCase {
	answer := response(host, rr{name: host, typ: typeA, data: addr4.AsSlice()})
	hello := clientHello(host)
	ipOptions := ipv4(udp(53, 50000, answer), resolver4, client4)
	ipOptions = append(append([]byte{0x46}, ipOptions[1:20]...), append([]byte{1, 1, 1, 1}, ipOptions[20:]...)...)
	return []filterCase{
		{"a DNS response over UDP and IPv4", ipv4(udp(53, 50000, answer), resolver4, client4), true},
		{"a DNS response over UDP and IPv6", ipv6(udp(53, 50000, answer), resolver6, client6), true},
		{"a DNS response over TCP", ipv4(tcp(53, 50000, 5, withLength(answer)), resolver4, client4), true},
		{"a DNS response after IPv4 options", ipOptions, true},
		{"a ClientHello over IPv4", ipv4(tcp(50000, 443, 5, hello), client4, server4), true},
		{"a ClientHello over IPv6 after TCP options", ipv6(tcp(50000, 443, 8, hello), client6, server6), true},
		{"a DNS query", ipv4(udp(50000, 53, answer), client4, resolver4), false},
		{"TLS application data", ipv4(tcp(50000, 443, 5, []byte{0x17, 3, 3, 0, 1, 0}), client4, server4), false},
		{"a TLS record that is not a ClientHello", ipv4(tcp(50000, 443, 5, []byte{0x16, 3, 3, 0, 4, 2, 0, 0, 0}), client4, server4), false},
		{"a reply from port 443", ipv4(tcp(443, 50000, 5, hello), server4, client4), false},
		{"QUIC on UDP port 443", ipv4(udp(50000, 443, hello), client4, server4), false},
		{"plain HTTP", ipv4(tcp(50000, 80, 5, []byte("GET / HTTP/1.1\r\n")), client4, server4), false},
		{"an IPv4 fragment", fragmentIP(ipv4(udp(53, 50000, answer), resolver4, client4)), false},
		{"an IPv6 packet with an extension header", ipv6Ext(udp(53, 50000, answer)), false},
		{"ICMP", append([]byte{0x45, 0, 0, 28, 0, 0, 0, 0, 64, 1}, make([]byte, 18)...), false},
	}
}

type filterCase struct {
	name string
	ip   []byte
	keep bool
}
