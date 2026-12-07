package hostnames_test

import (
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/pipeline/flows"
	"github.com/iSerganov/dashcam/internal/pipeline/hostnames"
)

type CacheSuite struct {
	suite.Suite
}

func TestCacheSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(CacheSuite))
}

const (
	name  = "api.example.com"
	other = "cdn.example.net"
)

var (
	t0    = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	addr  = netip.MustParseAddr("198.51.100.7")
	addr2 = netip.MustParseAddr("198.51.100.8")
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func (s *CacheSuite) TestNamesExpire() {
	tests := []struct {
		name  string
		add   func(c *hostnames.Cache)
		after time.Duration
		want  flows.Names
	}{
		{"a DNS name holds for its TTL", func(c *hostnames.Cache) { c.AddDNS(addr, name, 5*time.Minute) }, 4 * time.Minute, flows.Names{DNS: name}},
		{"a DNS name is gone after its TTL", func(c *hostnames.Cache) { c.AddDNS(addr, name, 5*time.Minute) }, 5 * time.Minute, flows.Names{}},
		{"a short TTL holds for a minute", func(c *hostnames.Cache) { c.AddDNS(addr, name, time.Second) }, 59 * time.Second, flows.Names{DNS: name}},
		{"a long TTL holds for an hour at most", func(c *hostnames.Cache) { c.AddDNS(addr, name, 48*time.Hour) }, time.Hour, flows.Names{}},
		{"a server name holds for an hour", func(c *hostnames.Cache) { c.AddSNI(addr, name) }, 59 * time.Minute, flows.Names{SNI: name}},
		{
			"both names are kept side by side",
			func(c *hostnames.Cache) { c.AddDNS(addr, name, time.Hour); c.AddSNI(addr, other) },
			time.Minute, flows.Names{DNS: name, SNI: other},
		},
		{
			"the latest answer for an address wins",
			func(c *hostnames.Cache) { c.AddDNS(addr, name, time.Hour); c.AddDNS(addr, other, time.Hour) },
			time.Minute, flows.Names{DNS: other},
		},
		{
			"an IPv4-mapped address is the same host",
			func(c *hostnames.Cache) { c.AddDNS(netip.AddrFrom16(addr.As16()), name, time.Hour) },
			time.Minute, flows.Names{DNS: name},
		},
		{"an unknown address has no names", func(*hostnames.Cache) {}, 0, flows.Names{}},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			clk := &clock{now: t0}
			c := hostnames.New(10, clk.Now)
			tc.add(c)
			clk.now = t0.Add(tc.after)
			s.Equal(tc.want, c.Resolve(addr))
		})
	}
}

func (s *CacheSuite) TestAFullCacheMakesRoomOnlyFromExpiredNames() {
	clk := &clock{now: t0}
	c := hostnames.New(1, clk.Now)
	c.AddDNS(addr, name, time.Minute)

	c.AddDNS(addr2, other, time.Hour)
	s.Equal(flows.Names{}, c.Resolve(addr2), "the cache is full of a live name")
	s.Equal(flows.Names{DNS: name}, c.Resolve(addr))

	clk.now = t0.Add(2 * time.Minute)
	c.AddDNS(addr2, other, time.Hour)
	s.Equal(flows.Names{DNS: other}, c.Resolve(addr2), "the expired name made room")
	s.Equal(1, c.Len())
}
