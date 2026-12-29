package dnscap

import (
	"encoding/binary"
	"strings"
)

const (
	recordHandshake = 0x16
	typeClientHello = 0x01
	extServerName   = 0x0000
	nameTypeHost    = 0x00
	recordHeader    = 5
	handshakeHeader = 4
	// randomAndVersion is the client version and random that open a ClientHello's body.
	randomAndVersion = 34
)

// serverName returns the host name in the server_name extension of the TLS ClientHello that
// opens payload, or "" when there is none. A ClientHello longer than one segment is read as far
// as it goes, so the name is missed only when it comes after the cut.
func serverName(payload []byte) string {
	if len(payload) < recordHeader+handshakeHeader || payload[0] != recordHandshake || payload[1] != 3 ||
		payload[recordHeader] != typeClientHello {
		return ""
	}
	r := reader{buf: payload[recordHeader+handshakeHeader:]}
	r.skip(randomAndVersion)
	r.skip(int(r.u8()))  // session ID
	r.skip(int(r.u16())) // cipher suites
	r.skip(int(r.u8()))  // compression methods
	exts := reader{buf: r.upTo(int(r.u16()))}
	for !exts.failed && len(exts.buf) >= 4 {
		typ, ext := exts.u16(), reader{buf: exts.bytes(int(exts.u16()))}
		if typ == extServerName {
			return hostName(&ext)
		}
	}
	return ""
}

// hostName returns the first valid host name of a server_name extension's list.
func hostName(ext *reader) string {
	list := reader{buf: ext.bytes(int(ext.u16()))}
	for !list.failed && len(list.buf) >= 3 {
		kind, name := list.u8(), list.bytes(int(list.u16()))
		if host := strings.ToLower(string(name)); kind == nameTypeHost && !list.failed && validName(host) {
			return host
		}
	}
	return ""
}

// reader reads big-endian fields from buf, and returns zeros once it has run past the end.
type reader struct {
	buf    []byte
	failed bool
}

func (r *reader) bytes(n int) []byte {
	if r.failed || n > len(r.buf) {
		r.failed, r.buf = true, nil
		return nil
	}
	b := r.buf[:n]
	r.buf = r.buf[n:]
	return b
}

// upTo returns the next n bytes, or as many as are left.
func (r *reader) upTo(n int) []byte {
	if r.failed {
		return nil
	}
	return r.bytes(min(n, len(r.buf)))
}

func (r *reader) skip(n int) { r.bytes(n) }

func (r *reader) u8() byte {
	if b := r.bytes(1); b != nil {
		return b[0]
	}
	return 0
}

func (r *reader) u16() uint16 {
	if b := r.bytes(2); b != nil {
		return binary.BigEndian.Uint16(b)
	}
	return 0
}
