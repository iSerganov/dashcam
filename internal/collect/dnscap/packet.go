// Package dnscap names hosts from the traffic of the whole machine, by reading the answers of DNS
// responses and the server name a TLS client sends in its ClientHello. It keeps nothing itself:
// the caller caches the names, and stores only those of hosts an agent reaches.
//
// The parsers here read packets from any process on the machine, so they never trust a length
// they read, and a packet that does not parse yields nothing.
package dnscap

import (
	"encoding/binary"
	"net/netip"
	"time"
)

// Observation is a name learned for an address.
type Observation struct {
	Addr netip.Addr
	Name string
	// TTL is how long a DNS answer says it holds; zero for a server name.
	TTL time.Duration
	// SNI is true when Name is the server name a TLS client sent to Addr, false for a DNS answer.
	SNI bool
}

// Link types of the captured packets, as the capture device reports them (DLT_ values).
const (
	// LinkNull is the loopback link: a 4-byte address family in host order, then the IP packet.
	LinkNull = 0
	// LinkEthernet is Ethernet II.
	LinkEthernet = 1
	// LinkRaw is a bare IP packet, as on tunnel interfaces.
	LinkRaw = 12
	// LinkLoop is the loopback link with the address family in network order.
	LinkLoop = 108
)

const (
	protoTCP  = 6
	protoUDP  = 17
	portDNS   = 53
	portHTTPS = 443
	ipv4Min   = 20
	ipv6Hdr   = 40
	udpHdr    = 8
	tcpMin    = 20
)

// LinkHeader returns the length of the link header before the IP packet, and false for a link
// type this package does not read.
func LinkHeader(link int) (int, bool) {
	switch link {
	case LinkNull, LinkLoop:
		return 4, true
	case LinkEthernet:
		return 14, true
	case LinkRaw:
		return 0, true
	}
	return 0, false
}

// Decode returns what pkt, captured on a link of type link, tells about host names: the
// addresses of a DNS response, or the server name of a TLS ClientHello sent to port 443.
func Decode(link int, pkt []byte) []Observation {
	off, ok := LinkHeader(link)
	if !ok || len(pkt) < off {
		return nil
	}
	seg, ok := transport(pkt[off:])
	if !ok {
		return nil
	}
	switch {
	case seg.srcPort == portDNS:
		return dnsAnswers(seg)
	case seg.proto == protoTCP && seg.dstPort == portHTTPS:
		if name := serverName(seg.payload); name != "" {
			return []Observation{{Addr: seg.dst, Name: name, SNI: true}}
		}
	}
	return nil
}

// dnsAnswers returns the addresses of the DNS response in seg. One sent to a loopback address
// yields nothing: any local process can bind port 53 and send one, while a real answer also
// crosses the interface toward the resolver.
func dnsAnswers(seg segment) []Observation {
	switch {
	case seg.dst.IsLoopback():
		return nil
	case seg.proto == protoUDP:
		return answers(seg.payload)
	case len(seg.payload) < 2 || int(binary.BigEndian.Uint16(seg.payload)) != len(seg.payload)-2:
		// DNS over TCP prefixes each message with its length; only a whole one in a segment is read.
		return nil
	}
	return answers(seg.payload[2:])
}

type segment struct {
	proto            byte
	dst              netip.Addr
	srcPort, dstPort uint16
	payload          []byte
}

// transport reads the IP and the UDP or TCP header of ip. ok is false for anything else, for a
// fragment, and for an IPv6 packet with extension headers.
func transport(ip []byte) (segment, bool) {
	proto, dst, body, ok := network(ip)
	if !ok {
		return segment{}, false
	}
	hdr, ok := transportHeader(proto, body)
	if !ok {
		return segment{}, false
	}
	return segment{
		proto: proto, dst: dst,
		srcPort: binary.BigEndian.Uint16(body), dstPort: binary.BigEndian.Uint16(body[2:]),
		payload: body[hdr:],
	}, true
}

// network reads an IPv4 or IPv6 header, and returns the protocol, the destination and the body.
func network(ip []byte) (proto byte, dst netip.Addr, body []byte, ok bool) {
	switch {
	case len(ip) >= ipv4Min && ip[0]>>4 == 4:
		ihl := int(ip[0]&0x0f) * 4
		if ihl < ipv4Min || len(ip) < ihl || binary.BigEndian.Uint16(ip[6:])&0x3fff != 0 {
			return 0, netip.Addr{}, nil, false
		}
		total := int(binary.BigEndian.Uint16(ip[2:]))
		if total < ihl || total > len(ip) {
			total = len(ip)
		}
		return ip[9], netip.AddrFrom4([4]byte(ip[16:20])), ip[ihl:total], true
	case len(ip) >= ipv6Hdr && ip[0]>>4 == 6:
		end := min(ipv6Hdr+int(binary.BigEndian.Uint16(ip[4:])), len(ip))
		return ip[6], netip.AddrFrom16([16]byte(ip[24:40])), ip[ipv6Hdr:end], true
	}
	return 0, netip.Addr{}, nil, false
}

// transportHeader returns the length of the UDP or TCP header that opens body.
func transportHeader(proto byte, body []byte) (int, bool) {
	switch {
	case proto == protoUDP:
		return udpHdr, len(body) >= udpHdr
	case proto == protoTCP && len(body) >= tcpMin:
		hdr := int(body[12]>>4) * 4
		return hdr, hdr >= tcpMin && len(body) >= hdr
	}
	return 0, false
}
