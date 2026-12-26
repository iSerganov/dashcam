package flows_test

import (
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/flows"
)

type FlowsSuite struct {
	suite.Suite
}

func TestFlowsSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(FlowsSuite))
}

const (
	tcp         = "tcp"
	connectEv   = "net.connect:7"
	sendEv      = "net.send:7"
	exampleHost = "example.test"
	sniHost     = "sni.test"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)

type fakeResolver map[netip.Addr]flows.Names

func (r fakeResolver) Resolve(a netip.Addr) flows.Names { return r[a] }

func sock(local, remote string) flows.Socket {
	s := flows.Socket{Proto: tcp, State: "ESTABLISHED", Local: netip.MustParseAddrPort(local)}
	if remote != "" {
		s.Remote = netip.MustParseAddrPort(remote)
	}
	return s
}

func proc(pid int, socks ...flows.Socket) flows.Process {
	return flows.Process{PID: pid, Start: t0, Sockets: socks}
}

func kinds(evs []*event.Event) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, fmt.Sprintf("%s:%d", e.Kind, e.Proc.PID))
	}
	return out
}

func (s *FlowsSuite) TestFlowLifetime() {
	conn := sock("10.0.0.2:50000", "93.184.216.34:443")
	tests := []struct {
		name  string
		open  time.Duration
		bytes int64
		want  []string
	}{
		{"flow of 0.3 s with no bytes is only connected", 300 * time.Millisecond, 0, []string{connectEv}},
		{"flow of 1.2 s with no bytes is reported at close", 1200 * time.Millisecond, 0, []string{connectEv, sendEv}},
		{"flow of 0.3 s with bytes is reported at close", 300 * time.Millisecond, 10, []string{connectEv, sendEv}},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			tr := flows.New()
			got := tr.Poll(t0, []flows.Process{proc(7, conn)}).Events
			if tc.bytes > 0 {
				tr.SetBytes([]flows.Bytes{{Proto: tcp, Local: conn.Local, Remote: conn.Remote, In: tc.bytes}})
			}
			got = append(got, tr.Poll(t0.Add(tc.open), []flows.Process{proc(7, conn)}).Events...)
			got = append(got, tr.Poll(t0.Add(tc.open+time.Second), []flows.Process{proc(7)}).Events...)
			s.Equal(tc.want, kinds(got))
			s.Zero(tr.Flows())
		})
	}
}

func (s *FlowsSuite) TestCloseSendCarriesTotals() {
	conn := sock("10.0.0.2:50000", "93.184.216.34:443")
	tr := flows.New()
	tr.Poll(t0, []flows.Process{proc(7, conn)})
	tr.SetBytes([]flows.Bytes{{Proto: tcp, Local: conn.Local, Remote: conn.Remote, In: 5, Out: 9}})
	tr.SetBytes([]flows.Bytes{{Proto: tcp, Local: conn.Local, Remote: conn.Remote, In: 3, Out: 12}})
	tr.Poll(t0.Add(2*time.Second), []flows.Process{proc(7, conn)})
	res := tr.Poll(t0.Add(3*time.Second), []flows.Process{proc(7)})
	s.Require().Len(res.Events, 1)
	n := res.Events[0].Net
	s.Equal(int64(5), n.BytesIn)
	s.Equal(int64(12), n.BytesOut)
	s.True(n.BytesPartial)
	s.Equal(int64(2000), n.DurationMS)
	s.Equal("93.184.216.34", n.RemoteIP)
	s.Equal(443, n.RemotePort)
}

func (s *FlowsSuite) TestAddressFamilies() {
	tests := []struct {
		name, local, remote, wantIP string
	}{
		{"ipv4 flow", "10.0.0.2:50000", "93.184.216.34:443", "93.184.216.34"},
		{"ipv6 flow", "[fd00::2]:50000", "[2606:2800:220:1::1]:443", "2606:2800:220:1::1"},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			res := flows.New().Poll(t0, []flows.Process{proc(7, sock(tc.local, tc.remote))})
			s.Require().Len(res.Events, 1)
			s.Equal(tc.wantIP, res.Events[0].Net.RemoteIP)
		})
	}
}

func (s *FlowsSuite) TestUDPFlowWithNoBytesNeedsOneSecond() {
	udp := flows.Socket{Proto: "udp", Local: netip.MustParseAddrPort("10.0.0.2:5353"), Remote: netip.MustParseAddrPort("10.0.0.1:53")}
	tr := flows.New()
	s.Len(tr.Poll(t0, []flows.Process{proc(7, udp)}).Events, 1)
	tr.Poll(t0.Add(500*time.Millisecond), []flows.Process{proc(7, udp)})
	s.Empty(tr.Poll(t0.Add(time.Second), []flows.Process{proc(7)}).Events)
}

func (s *FlowsSuite) TestReusedLocalPortIsAnotherFlow() {
	a := sock("10.0.0.2:50000", "93.184.216.34:443")
	b := sock("10.0.0.2:50000", "151.101.1.1:443")
	tr := flows.New()
	got := tr.Poll(t0, []flows.Process{proc(7, a)}).Events
	tr.Poll(t0.Add(1500*time.Millisecond), []flows.Process{proc(7, a)})
	got = append(got, tr.Poll(t0.Add(2*time.Second), []flows.Process{proc(7, b)}).Events...)
	s.Equal([]string{connectEv, sendEv, connectEv}, kinds(got))
	s.Equal("93.184.216.34", got[1].Net.RemoteIP)
	s.Equal("151.101.1.1", got[2].Net.RemoteIP)
}

func (s *FlowsSuite) TestShutDownTCPSocketsCloseTheFlow() {
	for _, state := range []string{"CLOSED", "TIME_WAIT"} {
		s.Run(state+" closes the flow", func() {
			conn := sock("10.0.0.2:50000", "93.184.216.34:443")
			tr := flows.New()
			tr.Poll(t0, []flows.Process{proc(7, conn)})
			conn.State = state
			res := tr.Poll(t0.Add(2*time.Second), []flows.Process{proc(7, conn)})
			s.Empty(res.Events)
			s.Zero(tr.Flows())
		})
	}
}

func (s *FlowsSuite) TestProcessChanges() {
	conn := sock("10.0.0.2:50000", "93.184.216.34:443")
	shared := func(pids ...int) []flows.Process {
		ps := make([]flows.Process, 0, len(pids))
		for _, pid := range pids {
			ps = append(ps, proc(pid, conn))
		}
		return ps
	}
	tests := []struct {
		name  string
		first []flows.Process
		next  []flows.Process
		want  []string
	}{
		{"process gone between polls closes its flow", shared(7), nil, []string{sendEv}},
		{"socket inherited by a child stays open under the first owner", shared(7, 8), shared(7, 8), []string{}},
		{"socket handed to a child when the parent exits stays open", shared(7, 8), shared(8), []string{}},
		{
			"process replaced under the same PID closes the old flow and opens a new one",
			shared(7),
			[]flows.Process{{PID: 7, Start: t0.Add(time.Hour), Sockets: []flows.Socket{conn}}},
			[]string{sendEv, connectEv},
		},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			tr := flows.New()
			first := tr.Poll(t0, tc.first)
			s.Len(first.Events, 1, "one connect for the shared socket")
			s.Equal("net.connect", string(first.Events[0].Kind))
			s.Equal(tc.first[0].PID, first.Events[0].Proc.PID)
			tr.Poll(t0.Add(1500*time.Millisecond), tc.first)
			got := tr.Poll(t0.Add(2*time.Second), tc.next).Events
			s.Equal(tc.want, kinds(got))
		})
	}
}

func (s *FlowsSuite) TestListenerReportedOnce() {
	l := flows.Socket{Proto: tcp, State: "LISTEN", Local: netip.MustParseAddrPort("0.0.0.0:8080")}
	tr := flows.New()
	first := tr.Poll(t0, []flows.Process{proc(7, l)})
	s.Require().Len(first.Events, 1)
	s.Equal(event.KindNetListen, first.Events[0].Kind)
	s.Equal(8080, first.Events[0].Net.LocalPort)
	s.Empty(tr.Poll(t0.Add(time.Second), []flows.Process{proc(7, l)}).Events)
	tr.Poll(t0.Add(2*time.Second), []flows.Process{proc(7)})
	s.Len(tr.Poll(t0.Add(3*time.Second), []flows.Process{proc(7, l)}).Events, 1, "a listener that came back is new")
}

func (s *FlowsSuite) TestConnectCapPerProcessMinute() {
	many := func(n int) []flows.Socket {
		out := make([]flows.Socket, 0, n)
		for i := range n {
			out = append(out, sock(fmt.Sprintf("10.0.0.2:%d", 40000+i), "93.184.216.34:443"))
		}
		return out
	}
	tests := []struct {
		name              string
		opens             int
		wantKept, wantCut int
	}{
		{"at the cap nothing is dropped", flows.ConnectsPerMinute, flows.ConnectsPerMinute, 0},
		{"over the cap the rest is dropped", flows.ConnectsPerMinute + 30, flows.ConnectsPerMinute, 30},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			tr := flows.New()
			res := tr.Poll(t0, []flows.Process{proc(7, many(tc.opens)...)})
			s.Len(res.Events, tc.wantKept)
			s.Len(res.Dropped, tc.wantCut)
			s.Equal(tc.opens, tr.Flows(), "dropped flows are still followed")
		})
	}
	s.Run("the cap is per process", func() {
		tr := flows.New()
		res := tr.Poll(t0, []flows.Process{proc(7, many(flows.ConnectsPerMinute)...), proc(8, sock("10.0.0.3:1", "1.1.1.1:443"))})
		s.Empty(res.Dropped)
	})
	s.Run("the cap resets the next minute", func() {
		tr := flows.New()
		tr.Poll(t0, []flows.Process{proc(7, many(flows.ConnectsPerMinute)...)})
		next := append(many(flows.ConnectsPerMinute), sock("10.0.0.2:60000", "1.1.1.1:443"))
		res := tr.Poll(t0.Add(time.Minute), []flows.Process{proc(7, next...)})
		s.Empty(res.Dropped)
	})
}

func (s *FlowsSuite) TestOpenFlowSummarizedEveryMinute() {
	conn := sock("10.0.0.2:50000", "93.184.216.34:443")
	tr := flows.New()
	tr.Poll(t0, []flows.Process{proc(7, conn)})
	s.Empty(tr.Poll(t0.Add(59*time.Second), []flows.Process{proc(7, conn)}).Events)
	res := tr.Poll(t0.Add(90*time.Second), []flows.Process{proc(7, conn)})
	s.Require().Len(res.Events, 1)
	s.Equal(event.KindNetSend, res.Events[0].Kind)
	s.Equal(int64(90_000), res.Events[0].Net.DurationMS)
	s.Equal([]string{sendEv}, kinds(tr.Poll(t0.Add(91*time.Second), []flows.Process{proc(7)}).Events))
}

func (s *FlowsSuite) TestFirstSeen() {
	conn := sock("10.0.0.2:50000", "93.184.216.34:443")
	addr := conn.Remote.Addr()
	tests := []struct {
		name  string
		known []string
		names flows.Names
		want  bool
	}{
		{"unknown address is first seen", nil, flows.Names{}, true},
		{"known address is not", []string{"93.184.216.34"}, flows.Names{}, false},
		{"unknown DNS name is first seen", []string{"other.test"}, flows.Names{DNS: exampleHost}, true},
		{"known DNS name is not", []string{exampleHost}, flows.Names{DNS: exampleHost}, false},
		{"a known server name does not make its address known", []string{sniHost}, flows.Names{SNI: sniHost}, true},
		{"an address with only a server name is known by the address", []string{addr.String()}, flows.Names{SNI: sniHost}, false},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			tr := flows.New(flows.WithKnownHosts(tc.known), flows.WithResolver(fakeResolver{addr: tc.names}))
			res := tr.Poll(t0, []flows.Process{proc(7, conn)})
			s.Require().Len(res.Events, 1)
			s.Equal(tc.want, res.Events[0].Net.FirstSeen)
			s.Equal(tc.names.DNS, res.Events[0].Net.DNSName)
			s.Equal(tc.names.SNI, res.Events[0].Net.TLSSNI)
		})
	}
	s.Run("a second flow to the same host is not first seen", func() {
		tr := flows.New()
		other := sock("10.0.0.2:50001", "93.184.216.34:443")
		tr.Poll(t0, []flows.Process{proc(7, conn)})
		res := tr.Poll(t0.Add(time.Second), []flows.Process{proc(7, conn, other)})
		s.Require().Len(res.Events, 1)
		s.False(res.Events[0].Net.FirstSeen)
	})
	s.Run("a forgotten host is first seen again", func() {
		tr := flows.New(flows.WithKnownHosts([]string{addr.String()}))
		tr.Forget(addr.String())
		res := tr.Poll(t0, []flows.Process{proc(7, conn)})
		s.Require().Len(res.Events, 1)
		s.True(res.Events[0].Net.FirstSeen)
	})
}

func (s *FlowsSuite) TestNamesLearnedAfterConnectAppearAtClose() {
	conn := sock("10.0.0.2:50000", "93.184.216.34:443")
	r := fakeResolver{}
	tr := flows.New(flows.WithResolver(r))
	tr.Poll(t0, []flows.Process{proc(7, conn)})
	tr.Poll(t0.Add(1500*time.Millisecond), []flows.Process{proc(7, conn)})
	r[conn.Remote.Addr()] = flows.Names{DNS: exampleHost, SNI: exampleHost}
	res := tr.Poll(t0.Add(2*time.Second), []flows.Process{proc(7)})
	s.Require().Len(res.Events, 1)
	s.Equal(exampleHost, res.Events[0].Net.DNSName)
	s.Equal(exampleHost, res.Events[0].Net.TLSSNI)
}

func (s *FlowsSuite) TestDroppedConnectKeepsHostFirstSeen() {
	over := make([]flows.Socket, 0, flows.ConnectsPerMinute)
	for i := range flows.ConnectsPerMinute {
		over = append(over, sock(fmt.Sprintf("10.0.0.2:%d", 40000+i), "1.1.1.1:443"))
	}
	fresh := sock("10.0.0.2:50000", "93.184.216.34:443")
	tr := flows.New()
	res := tr.Poll(t0, []flows.Process{proc(7, append(over, fresh)...)})
	s.Require().Len(res.Dropped, 1)
	s.False(res.Dropped[0].Net.FirstSeen)
	res = tr.Poll(t0.Add(time.Minute), []flows.Process{proc(7, fresh, sock("10.0.0.2:50001", "93.184.216.34:443"))})
	s.Require().Len(res.Events, 1)
	s.True(res.Events[0].Net.FirstSeen, "the host was only seen by a dropped connect")
}

func (s *FlowsSuite) TestDroppedFlowsReportNoSends() {
	socks := make([]flows.Socket, 0, flows.ConnectsPerMinute+1)
	for i := range flows.ConnectsPerMinute + 1 {
		socks = append(socks, sock(fmt.Sprintf("10.0.0.2:%d", 40000+i), "93.184.216.34:443"))
	}
	tr := flows.New()
	tr.Poll(t0, []flows.Process{proc(7, socks...)})
	tr.SetBytes([]flows.Bytes{{Proto: tcp, Local: socks[flows.ConnectsPerMinute].Local, Remote: socks[0].Remote, In: 9}})
	summary := tr.Poll(t0.Add(time.Minute), []flows.Process{proc(7, socks...)})
	s.Len(summary.Events, flows.ConnectsPerMinute, "no summary for the dropped flow")
	closed := tr.Poll(t0.Add(2*time.Minute), []flows.Process{proc(7)})
	s.Len(closed.Events, flows.ConnectsPerMinute, "no close for the dropped flow")
}

func (s *FlowsSuite) TestFullTrackerCountsUntrackedSockets() {
	const maxFlows = 10_000
	procs := make([]flows.Process, 0, maxFlows/flows.ConnectsPerMinute+1)
	for pid := range maxFlows/flows.ConnectsPerMinute + 1 {
		socks := make([]flows.Socket, 0, flows.ConnectsPerMinute)
		for i := range flows.ConnectsPerMinute {
			socks = append(socks, sock(fmt.Sprintf("10.0.%d.2:%d", pid, 1024+i), "93.184.216.34:443"))
		}
		procs = append(procs, proc(pid+1, socks...))
	}
	tr := flows.New()
	res := tr.Poll(t0, procs)
	s.Equal(maxFlows, tr.Flows())
	s.Equal(flows.ConnectsPerMinute, res.Untracked)
}

func (s *FlowsSuite) TestListenerOwnership() {
	l := flows.Socket{Proto: tcp, State: "LISTEN", Local: netip.MustParseAddrPort("0.0.0.0:8080")}
	tests := []struct {
		name  string
		first []flows.Process
		next  []flows.Process
		want  []string
	}{
		{"listener inherited by a child is reported once", []flows.Process{proc(7, l), proc(8, l)}, []flows.Process{proc(7, l), proc(8, l)}, []string{}},
		{"listener handed to a child when the parent exits stays reported", []flows.Process{proc(7, l), proc(8, l)}, []flows.Process{proc(8, l)}, []string{}},
		{
			"listener bound again by a process that reuses the PID is reported anew",
			[]flows.Process{proc(7, l)},
			[]flows.Process{{PID: 7, Start: t0.Add(time.Hour), Sockets: []flows.Socket{l}}},
			[]string{"net.listen:7"},
		},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			tr := flows.New()
			s.Len(tr.Poll(t0, tc.first).Events, 1)
			s.Equal(tc.want, kinds(tr.Poll(t0.Add(time.Second), tc.next).Events))
		})
	}
}

func (s *FlowsSuite) TestSocketMovesToTheProcessThatStillHoldsIt() {
	conn := sock("10.0.0.2:50000", "93.184.216.34:443")
	tr := flows.New()
	tr.Poll(t0, []flows.Process{proc(7, conn), proc(8, conn)})
	tr.Poll(t0.Add(time.Second), []flows.Process{proc(7), proc(8, conn)})
	res := tr.Poll(t0.Add(2*time.Second), []flows.Process{proc(7), proc(8)})
	s.Equal([]string{"net.send:8"}, kinds(res.Events))
}

func (s *FlowsSuite) TestEventsOfOnePollAreOrdered() {
	remotes := []string{"9.9.9.9:443", "1.1.1.1:443", "1.1.1.1:80", "5.5.5.5:443"}
	socks := make([]flows.Socket, 0, len(remotes))
	for i, r := range remotes {
		socks = append(socks, sock(fmt.Sprintf("10.0.0.2:%d", 50000+i), r))
	}
	want := remotes // the sockets' local ports ascend in this order
	for range 20 {
		tr := flows.New()
		tr.Poll(t0, []flows.Process{proc(7, socks...)})
		tr.Poll(t0.Add(2*time.Second), []flows.Process{proc(7, socks...)})
		res := tr.Poll(t0.Add(3*time.Second), []flows.Process{proc(7)})
		got := make([]string, 0, len(res.Events))
		for _, e := range res.Events {
			got = append(got, fmt.Sprintf("%s:%d", e.Net.RemoteIP, e.Net.RemotePort))
		}
		s.Equal(want, got)
	}
}

func (s *FlowsSuite) TestIPv4MappedAddressIsThePlainAddress() {
	mapped := sock("[::ffff:10.0.0.2]:50000", "[::ffff:93.184.216.34]:443")
	plain := sock("10.0.0.2:50001", "93.184.216.34:443")
	tr := flows.New()
	first := tr.Poll(t0, []flows.Process{proc(7, mapped)})
	s.Require().Len(first.Events, 1)
	s.Equal("93.184.216.34", first.Events[0].Net.RemoteIP)
	second := tr.Poll(t0.Add(time.Second), []flows.Process{proc(7, mapped, plain)})
	s.Require().Len(second.Events, 1)
	s.False(second.Events[0].Net.FirstSeen)
	tr.SetBytes([]flows.Bytes{{Proto: tcp, Local: netip.MustParseAddrPort("10.0.0.2:50000"), Remote: netip.MustParseAddrPort("93.184.216.34:443"), In: 4}})
	closed := tr.Poll(t0.Add(2*time.Second), []flows.Process{proc(7)})
	s.Equal(int64(4), closed.Events[0].Net.BytesIn)
}

func (s *FlowsSuite) TestNamesLearnedPerField() {
	conn := sock("10.0.0.2:50000", "93.184.216.34:443")
	r := fakeResolver{conn.Remote.Addr(): {DNS: exampleHost}}
	tr := flows.New(flows.WithResolver(r))
	tr.Poll(t0, []flows.Process{proc(7, conn)})
	tr.Poll(t0.Add(1500*time.Millisecond), []flows.Process{proc(7, conn)})
	r[conn.Remote.Addr()] = flows.Names{DNS: "later.test", SNI: sniHost}
	res := tr.Poll(t0.Add(2*time.Second), []flows.Process{proc(7)})
	s.Require().Len(res.Events, 1)
	s.Equal(exampleHost, res.Events[0].Net.DNSName, "a name known at connect is kept")
	s.Equal(sniHost, res.Events[0].Net.TLSSNI)
}
