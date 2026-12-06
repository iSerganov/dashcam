package dnscap

import (
	"encoding/binary"
	"net/netip"
	"strings"
	"time"
)

const (
	dnsHeader  = 12
	typeA      = 1
	typeCNAME  = 5
	typeAAAA   = 28
	classIN    = 1
	maxRecords = 64
	maxName    = 255
	// maxJumps bounds the compression pointers one name may follow, so a loop of them ends.
	maxJumps = 32
	// maxChain is the longest chain of CNAMEs followed from the question's name.
	maxChain = 16
)

type record struct {
	owner, target string
	addr          netip.Addr
	ttl           time.Duration
}

// answers returns the addresses of a DNS response's A and AAAA answers. An address reached from
// the question's name, directly or through CNAMEs, is named by the question's name, since that is
// the name the program asked for; any other is named by its own owner.
func answers(msg []byte) []Observation {
	question, off, an, ok := responseHeader(msg)
	if !ok {
		return nil
	}
	var recs []record
	for range min(an, maxRecords) {
		var r record
		if r, off, ok = readRecord(msg, off); !ok {
			break
		}
		if r.owner != "" {
			recs = append(recs, r)
		}
	}
	aliases := chainOf(question, recs)
	var out []Observation
	for _, r := range recs {
		name := r.owner
		if aliases[r.owner] {
			name = question
		}
		if r.addr.IsValid() && validName(name) {
			out = append(out, Observation{Addr: r.addr, Name: name, TTL: r.ttl})
		}
	}
	return out
}

// responseHeader reads the header and the one question of a successful response with answers,
// and returns the question's name, the offset of the first answer and the number of answers.
func responseHeader(msg []byte) (question string, off, an int, ok bool) {
	if len(msg) < dnsHeader || msg[2]&0x80 == 0 || msg[3]&0x0f != 0 {
		return "", 0, 0, false
	}
	qd, an := int(binary.BigEndian.Uint16(msg[4:])), int(binary.BigEndian.Uint16(msg[6:]))
	if qd != 1 || an == 0 {
		return "", 0, 0, false
	}
	question, off, ok = readName(msg, dnsHeader)
	if !ok || off+4 > len(msg) {
		return "", 0, 0, false
	}
	return question, off + 4, an, true
}

// readRecord reads the resource record at off. A record of another class or type comes back with
// no owner, to be skipped.
func readRecord(msg []byte, off int) (record, int, bool) {
	owner, off, ok := readName(msg, off)
	if !ok || off+10 > len(msg) {
		return record{}, 0, false
	}
	typ, class := binary.BigEndian.Uint16(msg[off:]), binary.BigEndian.Uint16(msg[off+2:])
	ttl := time.Duration(binary.BigEndian.Uint32(msg[off+4:])&0x7fffffff) * time.Second
	size := int(binary.BigEndian.Uint16(msg[off+8:]))
	data := off + 10
	end := data + size
	if end > len(msg) {
		return record{}, 0, false
	}
	r := record{ttl: ttl}
	switch {
	case class != classIN:
	case typ == typeA && size == 4:
		r.owner, r.addr = owner, netip.AddrFrom4([4]byte(msg[data:end]))
	case typ == typeAAAA && size == 16:
		r.owner, r.addr = owner, netip.AddrFrom16([16]byte(msg[data:end])).Unmap()
	case typ == typeCNAME:
		if target, _, ok := readName(msg, data); ok {
			r.owner, r.target = owner, target
		}
	}
	return r, end, true
}

// chainOf returns the names reached from question through the CNAMEs of recs, question included.
func chainOf(question string, recs []record) map[string]bool {
	chain := map[string]bool{question: true}
	name := question
	for range maxChain {
		next := ""
		for _, r := range recs {
			if r.target != "" && r.owner == name && !chain[r.target] {
				next = r.target
				break
			}
		}
		if next == "" {
			break
		}
		chain[next], name = true, next
	}
	return chain
}

// readName reads the possibly compressed name at off, lowercased and without the root's dot, and
// returns the offset after it in the message.
func readName(msg []byte, off int) (string, int, bool) {
	var b strings.Builder
	p := pointers{end: -1}
	for {
		if off >= len(msg) {
			return "", 0, false
		}
		n := int(msg[off])
		switch {
		case n&0xc0 == 0xc0:
			var ok bool
			if off, ok = p.follow(msg, off); !ok {
				return "", 0, false
			}
		case n == 0:
			if p.end < 0 {
				p.end = off + 1
			}
			return strings.ToLower(b.String()), p.end, true
		case n&0xc0 != 0 || off+1+n > len(msg) || b.Len()+n+1 > maxName:
			return "", 0, false
		default:
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.Write(msg[off+1 : off+1+n])
			off += 1 + n
		}
	}
}

// pointers follows the compression pointers of one name.
type pointers struct {
	// end is the offset after the name in the message: after its first pointer, or -1 before one.
	end, jumps int
}

// follow returns where the pointer at off leads, and false for a pointer cut short or one jump too
// many, as in a loop.
func (p *pointers) follow(msg []byte, off int) (int, bool) {
	if off+1 >= len(msg) || p.jumps >= maxJumps {
		return 0, false
	}
	if p.end < 0 {
		p.end = off + 2
	}
	p.jumps++
	return int(binary.BigEndian.Uint16(msg[off:]) & 0x3fff), true
}

// validName reports whether name is a host name worth storing: letters, digits, hyphens and
// underscores in dot-separated labels. Anything else a packet carries is not written to the log.
func validName(name string) bool {
	if name == "" || len(name) > maxName {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || strings.IndexFunc(label, notHostRune) >= 0 {
			return false
		}
	}
	return true
}

func notHostRune(c rune) bool {
	return (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_'
}
