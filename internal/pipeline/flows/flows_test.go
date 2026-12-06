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
		{"known server name is not", []string{"sni.test"}, flows.Names{SNI: "sni.test"}, false},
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
