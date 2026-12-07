// Package hostnames remembers the names learned for addresses from DNS answers and TLS server
// names, so the flow tracker can name the host behind a connection. It holds names of the whole
// machine's traffic and never stores them: only the names of hosts an agent reaches are written.
package hostnames

import (
	"net/netip"
	"time"

	"github.com/iSerganov/dashcam/internal/pipeline/flows"
)

// Bounds of how long a name is kept.
const (
	// MinTTL is the least time a DNS answer is kept, however short its TTL: a program often
	// connects a little after its answer expired.
	MinTTL = time.Minute
	// MaxTTL is the most time a name is kept, and how long a server name is kept.
	MaxTTL = time.Hour
)

type entry struct {
	dns, sni           string
	dnsUntil, sniUntil time.Time
}

// Cache maps addresses to the names last learned for them. Many names can share an address, as
// on a CDN; the latest wins. It is not safe for concurrent use.
type Cache struct {
	max     int
	now     func() time.Time
	entries map[netip.Addr]*entry
}

// New returns a Cache of at most max addresses that reads the time from now.
func New(maxEntries int, now func() time.Time) *Cache {
	return &Cache{max: maxEntries, now: now, entries: map[netip.Addr]*entry{}}
}

// AddDNS remembers that a DNS answer named addr name for ttl.
func (c *Cache) AddDNS(addr netip.Addr, name string, ttl time.Duration) {
	if e := c.entry(addr); e != nil {
		e.dns, e.dnsUntil = name, c.now().Add(min(max(ttl, MinTTL), MaxTTL))
	}
}

// AddSNI remembers that a TLS client asked addr for the server name.
func (c *Cache) AddSNI(addr netip.Addr, name string) {
	if e := c.entry(addr); e != nil {
		e.sni, e.sniUntil = name, c.now().Add(MaxTTL)
	}
}

// Resolve returns the names of addr that have not expired.
func (c *Cache) Resolve(addr netip.Addr) flows.Names {
	e := c.entries[addr.Unmap()]
	if e == nil {
		return flows.Names{}
	}
	now := c.now()
	var n flows.Names
	if now.Before(e.dnsUntil) {
		n.DNS = e.dns
	}
	if now.Before(e.sniUntil) {
		n.SNI = e.sni
	}
	return n
}

// Len returns how many addresses the cache holds, expired ones included until the next sweep.
func (c *Cache) Len() int {
	return len(c.entries)
}

// entry returns the entry of addr, made if needed. When the cache is full it first forgets the
// expired entries; if it is still full, a new address is not remembered and entry returns nil.
func (c *Cache) entry(addr netip.Addr) *entry {
	addr = addr.Unmap()
	if e := c.entries[addr]; e != nil {
		return e
	}
	if len(c.entries) >= c.max {
		c.sweep()
		if len(c.entries) >= c.max {
			return nil
		}
	}
	e := &entry{}
	c.entries[addr] = e
	return e
}

func (c *Cache) sweep() {
	now := c.now()
	for addr, e := range c.entries {
		if !now.Before(e.dnsUntil) && !now.Before(e.sniUntil) {
			delete(c.entries, addr)
		}
	}
}
