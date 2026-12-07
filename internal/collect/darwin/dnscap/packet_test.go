package dnscap_test

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/dnscap"
)

type DecodeSuite struct {
	suite.Suite
}

func TestDecodeSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(DecodeSuite))
}

const (
	host      = "api.example.com"
	edge      = "edge.example.net"
	resolver4 = "192.0.2.53"
	client4   = "192.0.2.10"
	server4   = "198.51.100.7"
	resolver6 = "2001:db8::53"
	client6   = "2001:db8::10"
	server6   = "2001:db8:1::7"
	ttl       = 300
	typeA     = 1
	typeCNAME = 5
	typeAAAA  = 28
)

var (
	addr4 = netip.MustParseAddr(server4)
	addr6 = netip.MustParseAddr(server6)
)

func (s *DecodeSuite) TestDNSAnswers() {
	cname := rr{name: host, typ: typeCNAME, data: labels(edge)}
	tests := []struct {
		name string
		pkt  []byte
		want []dnscap.Observation
	}{
		{
			"an A answer over UDP and IPv4 on Ethernet",
			ether(ipv4(udp(53, 50000, response(host, rr{name: host, typ: typeA, data: addr4.AsSlice()})), resolver4, client4)),
			[]dnscap.Observation{{Addr: addr4, Name: host, TTL: ttl * time.Second}},
		},
		{
			"an AAAA answer over IPv6 on a tunnel",
			ipv6(udp(53, 50000, response(host, rr{name: host, typ: typeAAAA, data: addr6.AsSlice()})), resolver6, client6),
			[]dnscap.Observation{{Addr: addr6, Name: host, TTL: ttl * time.Second}},
		},
		{
			"an address behind a CNAME is named by the question",
			ether(ipv4(udp(53, 50000, response(host, cname, rr{name: edge, typ: typeA, data: addr4.AsSlice()})), resolver4, client4)),
			[]dnscap.Observation{{Addr: addr4, Name: host, TTL: ttl * time.Second}},
		},
		{
			"an address the question does not lead to is named by its owner",
			ether(ipv4(udp(53, 50000, response(host, rr{name: edge, typ: typeA, data: addr4.AsSlice()})), resolver4, client4)),
			[]dnscap.Observation{{Addr: addr4, Name: edge, TTL: ttl * time.Second}},
		},
		{
			"a compressed owner name is read through its pointer",
			ether(ipv4(udp(53, 50000, compressed(host, addr4)), resolver4, client4)),
			[]dnscap.Observation{{Addr: addr4, Name: host, TTL: ttl * time.Second}},
		},
		{
			"names are lowercased",
			ether(ipv4(udp(53, 50000, response("API.Example.COM", rr{name: "API.Example.COM", typ: typeA, data: addr4.AsSlice()})), resolver4, client4)),
			[]dnscap.Observation{{Addr: addr4, Name: host, TTL: ttl * time.Second}},
		},
		{
			"an answer over TCP with its length prefix",
			ether(ipv4(tcp(53, 50000, 5, withLength(response(host, rr{name: host, typ: typeA, data: addr4.AsSlice()}))), resolver4, client4)),
			[]dnscap.Observation{{Addr: addr4, Name: host, TTL: ttl * time.Second}},
		},
		{
			"an answer on the loopback link",
			null(ipv4(udp(53, 50000, response(host, rr{name: host, typ: typeA, data: addr4.AsSlice()})), resolver4, client4)),
			[]dnscap.Observation{{Addr: addr4, Name: host, TTL: ttl * time.Second}},
		},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			s.Equal(tc.want, dnscap.Decode(linkOf(tc.pkt), tc.pkt))
		})
	}
}

func (s *DecodeSuite) TestDNSAnswersSentToLoopbackNameNothing() {
	tests := []struct {
		name string
		pkt  []byte
	}{
		{"over UDP and IPv4", null(ipv4(udp(53, 50000, response(host, rr{name: host, typ: typeA, data: addr4.AsSlice()})), "127.0.0.1", "127.0.0.1"))},
		{"over UDP and IPv6", null(ipv6(udp(53, 50000, response(host, rr{name: host, typ: typeAAAA, data: addr6.AsSlice()})), "::1", "::1"))},
		{"over TCP", null(ipv4(tcp(53, 50000, 5, withLength(response(host, rr{name: host, typ: typeA, data: addr4.AsSlice()}))), "127.0.0.1", "127.0.0.1"))},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			s.Empty(dnscap.Decode(dnscap.LinkNull, tc.pkt))
		})
	}
}

func (s *DecodeSuite) TestDNSMessagesThatNameNothing() {
	good := rr{name: host, typ: typeA, data: addr4.AsSlice()}
	query := response(host, good)
	query[2] &^= 0x80
	nxdomain := response(host, good)
	nxdomain[3] |= 0x03
	chaos := response(host, good)
	binary.BigEndian.PutUint16(chaos[len(chaos)-4-2-4-2:], 3)
	loop := response(host)
	loop = append(loop[:12], 0xc0, 0x0c, 0, 1, 0, 1)
	binary.BigEndian.PutUint16(loop[6:], 1)
	loop = append(loop, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 1, 0, 4, 1, 2, 3, 4)
	tests := []struct {
		name string
		msg  []byte
	}{
		{"a query", query},
		{"an error response", nxdomain},
		{"a record of another class", chaos},
		{"an A record of the wrong size", response(host, rr{name: host, typ: typeA, data: []byte{1, 2, 3}})},
		{"a name with a character no host name has", response("a b.example.com", rr{name: "a b.example.com", typ: typeA, data: addr4.AsSlice()})},
		{"a name that points at itself", loop},
		{"a response with no answers", response(host)},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			pkt := ether(ipv4(udp(53, 50000, tc.msg), resolver4, client4))
			s.Empty(dnscap.Decode(dnscap.LinkEthernet, pkt))
		})
	}
}

func (s *DecodeSuite) TestServerNames() {
	hello := clientHello(host)
	tests := []struct {
		name string
		pkt  []byte
		want []dnscap.Observation
	}{
		{"a ClientHello over IPv4", ether(ipv4(tcp(50000, 443, 5, hello), client4, server4)), []dnscap.Observation{{Addr: addr4, Name: host, SNI: true}}},
		{"a ClientHello over IPv6", ipv6(tcp(50000, 443, 5, hello), client6, server6), []dnscap.Observation{{Addr: addr6, Name: host, SNI: true}}},
		{"a ClientHello after TCP options", ether(ipv4(tcp(50000, 443, 8, hello), client4, server4)), []dnscap.Observation{{Addr: addr4, Name: host, SNI: true}}},
		{
			"a ClientHello cut after its server name", ether(ipv4(tcp(50000, 443, 5, hello[:len(hello)-20]), client4, server4)),
			[]dnscap.Observation{{Addr: addr4, Name: host, SNI: true}},
		},
		{"a ClientHello cut inside its server name", ether(ipv4(tcp(50000, 443, 5, hello[:len(hello)-26-5]), client4, server4)), nil},
		{"a ClientHello to another port", ether(ipv4(tcp(50000, 8443, 5, hello), client4, server4)), nil},
		{"a ClientHello with no server name", ether(ipv4(tcp(50000, 443, 5, clientHello("")), client4, server4)), nil},
		{"application data", ether(ipv4(tcp(50000, 443, 5, []byte{0x17, 3, 3, 0, 4, 1, 2, 3, 4}), client4, server4)), nil},
		{"a fragment", fragment(ether(ipv4(tcp(50000, 443, 5, hello), client4, server4))), nil},
		{"a TCP header shorter than 20 bytes", shortTCP(ether(ipv4(tcp(50000, 443, 5, hello), client4, server4))), nil},
		{"an IPv6 packet with an extension header", ipv6Ext(tcp(50000, 443, 5, hello)), nil},
		{"a link type this package does not read", hello, nil},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			link := linkOf(tc.pkt)
			if tc.name == "a link type this package does not read" {
				link = 999
			}
			s.Equal(tc.want, dnscap.Decode(link, tc.pkt))
		})
	}
}

// TestNoPacketPanics cuts and corrupts valid packets, since Decode reads whatever the machine
// sends: none may panic.
func (s *DecodeSuite) TestNoPacketPanics() {
	packets := [][]byte{
		ether(ipv4(udp(53, 50000, response(host, rr{name: host, typ: typeCNAME, data: labels(edge)}, rr{name: edge, typ: typeA, data: addr4.AsSlice()})), resolver4, client4)),
		ether(ipv4(udp(53, 50000, compressed(host, addr4)), resolver4, client4)),
		ether(ipv4(tcp(53, 50000, 5, withLength(response(host, rr{name: host, typ: typeAAAA, data: addr6.AsSlice()}))), resolver4, client4)),
		ipv6(tcp(50000, 443, 5, clientHello(host)), client6, server6),
	}
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a fixed seed makes the corruption repeatable
	for _, pkt := range packets {
		link := linkOf(pkt)
		for n := range pkt {
			s.NotPanics(func() { dnscap.Decode(link, pkt[:n]) })
		}
		for range 2000 {
			bad := append([]byte(nil), pkt...)
			for range 1 + rng.IntN(4) {
				bad[rng.IntN(len(bad))] = corruptions[rng.IntN(len(corruptions))]
			}
			s.NotPanics(func() { dnscap.Decode(link, bad) })
		}
	}
}

// corruptions are the bytes the panic test writes over a packet: the extremes, a compression
// pointer's tag, and the opening byte of a TLS handshake.
var corruptions = []byte{0x00, 0x01, 0x16, 0x3f, 0x40, 0x7f, 0x80, 0xc0, 0xfe, 0xff}

type rr struct {
	name string
	typ  uint16
	data []byte
}

func labels(name string) []byte {
	var b []byte
	for l := range strings.SplitSeq(name, ".") {
		b = append(b, byte(len(l))) //nolint:gosec // test labels are short
		b = append(b, l...)
	}
	return append(b, 0)
}

// response is a DNS response to an IN A question for question, with answers.
func response(question string, answers ...rr) []byte {
	msg := []byte{0x12, 0x34, 0x81, 0x80, 0, 1, 0, byte(len(answers)), 0, 0, 0, 0} //nolint:gosec // a few answers
	msg = append(msg, labels(question)...)
	msg = append(msg, 0, typeA, 0, 1)
	for _, a := range answers {
		msg = append(msg, labels(a.name)...)
		msg = binary.BigEndian.AppendUint16(msg, a.typ)
		msg = append(msg, 0, 1)
		msg = binary.BigEndian.AppendUint32(msg, ttl)
		msg = binary.BigEndian.AppendUint16(msg, uint16(len(a.data))) //nolint:gosec // test data is short
		msg = append(msg, a.data...)
	}
	return msg
}

// compressed is a response whose answer names its owner with a pointer to the question.
func compressed(question string, addr netip.Addr) []byte {
	msg := response(question)
	msg[7] = 1
	msg = append(msg, 0xc0, 12, 0, typeA, 0, 1)
	msg = binary.BigEndian.AppendUint32(msg, ttl)
	msg = append(msg, 0, 4)
	return append(msg, addr.AsSlice()...)
}

func withLength(msg []byte) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(msg))), msg...) //nolint:gosec // test data is short
}

// clientHello is a TLS record holding a ClientHello whose first extension is server_name with
// sni, or that has no server_name when sni is empty. Two extensions of 6 and 20 bytes follow.
func clientHello(sni string) []byte {
	body := bytes.Repeat([]byte{0}, 34)   // version and random
	body = append(body, 0)                // session ID
	body = append(body, 0, 2, 0x13, 0x01) // one cipher suite
	body = append(body, 1, 0)             // no compression
	var exts []byte
	if sni != "" {
		entry := append([]byte{0}, binary.BigEndian.AppendUint16(nil, uint16(len(sni)))...) //nolint:gosec // test data is short
		entry = append(entry, sni...)
		list := append(binary.BigEndian.AppendUint16(nil, uint16(len(entry))), entry...) //nolint:gosec // test data is short
		exts = append(exts, 0, 0)
		exts = binary.BigEndian.AppendUint16(exts, uint16(len(list))) //nolint:gosec // test data is short
		exts = append(exts, list...)
	}
	exts = append(exts, 0, 0x0b, 0, 2, 1, 0)                         // ec_point_formats
	exts = append(append(exts, 0, 0x15, 0, 16), make([]byte, 16)...) // padding
	body = binary.BigEndian.AppendUint16(body, uint16(len(exts)))    //nolint:gosec // test data is short
	body = append(body, exts...)
	hs := append([]byte{1, 0}, binary.BigEndian.AppendUint16(nil, uint16(len(body)))...) //nolint:gosec // test data is short
	hs = append(hs, body...)
	rec := append([]byte{0x16, 3, 1}, binary.BigEndian.AppendUint16(nil, uint16(len(hs)))...) //nolint:gosec // test data is short
	return append(rec, hs...)
}

func udp(src, dst uint16, payload []byte) []byte {
	h := binary.BigEndian.AppendUint16(nil, src)
	h = binary.BigEndian.AppendUint16(h, dst)
	h = binary.BigEndian.AppendUint16(h, uint16(8+len(payload))) //nolint:gosec // test data is short
	return append(append(h, 0, 0), payload...)
}

// tcp is a TCP segment whose header is words 32-bit words long; options are padding.
func tcp(src, dst uint16, words int, payload []byte) []byte {
	h := binary.BigEndian.AppendUint16(nil, src)
	h = binary.BigEndian.AppendUint16(h, dst)
	h = append(h, make([]byte, 8)...)
	h = append(h, byte(words<<4), 0x18, 0xff, 0xff, 0, 0, 0, 0) //nolint:gosec // a TCP header is 5 to 15 words
	h = append(h, make([]byte, (words-5)*4)...)
	return append(h, payload...)
}

func protoOf(seg []byte) byte {
	if binary.BigEndian.Uint16(seg[4:]) == uint16(len(seg)) { //nolint:gosec // test data is short
		return 17
	}
	return 6
}

func ipv4(seg []byte, src, dst string) []byte {
	h := []byte{0x45, 0}
	h = binary.BigEndian.AppendUint16(h, uint16(20+len(seg))) //nolint:gosec // test data is short
	h = append(h, 0, 0, 0x40, 0, 64, protoOf(seg), 0, 0)
	h = append(h, netip.MustParseAddr(src).AsSlice()...)
	h = append(h, netip.MustParseAddr(dst).AsSlice()...)
	return append(h, seg...)
}

func ipv6(seg []byte, src, dst string) []byte {
	h := []byte{0x60, 0, 0, 0}
	h = binary.BigEndian.AppendUint16(h, uint16(len(seg))) //nolint:gosec // test data is short
	h = append(h, protoOf(seg), 64)
	h = append(h, netip.MustParseAddr(src).AsSlice()...)
	h = append(h, netip.MustParseAddr(dst).AsSlice()...)
	return append(h, seg...)
}

func ipv6Ext(seg []byte) []byte {
	pkt := ipv6(seg, client6, server6)
	pkt[6] = 0
	return pkt
}

// The link-layer wrappers prefix a marker byte the tests use to pick the link type back out.
func ether(ip []byte) []byte {
	etherType := []byte{0x08, 0x00}
	if ip[0]>>4 == 6 {
		etherType = []byte{0x86, 0xdd}
	}
	h := append(make([]byte, 12), etherType...)
	h[0] = 0xee
	return append(h, ip...)
}

func null(ip []byte) []byte {
	return append([]byte{0xaa, 0, 0, 0}, ip...)
}

// shortTCP sets the data offset of the TCP segment in an IPv4 packet on Ethernet to 2 words.
func shortTCP(pkt []byte) []byte {
	pkt[14+20+12] = 2 << 4
	return pkt
}

func fragment(pkt []byte) []byte {
	pkt[14+6] |= 0x20
	return pkt
}

func linkOf(pkt []byte) int {
	switch pkt[0] {
	case 0xee:
		return dnscap.LinkEthernet
	case 0xaa:
		return dnscap.LinkNull
	}
	return dnscap.LinkRaw
}
