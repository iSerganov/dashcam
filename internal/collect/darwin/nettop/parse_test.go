package nettop_test

import (
	"bufio"
	"net/netip"
	"os"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/collect/darwin/nettop"
)

type ParseSuite struct {
	suite.Suite
}

func TestParseSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ParseSuite))
}

const (
	header   = "time,,interface,state,bytes_in,bytes_out,rx_dupe,rx_ooo,re-tx,rtt_avg,rcvsize,tx_win,tc_class,tc_mgt,cc_algo,P,C,R,W,arch,"
	proto    = "tcp"
	agent    = "10:00:00.2,agent.4242,,,1,2,0,0,0,,,,,,,,,,,,"
	listen   = "10:00:00.1,tcp4 192.0.2.10:8080<->*:*,en0,Listen,,,,,,,,,,-,cubic,-,-,-,-,so,"
	flow6    = "10:00:00.1,tcp6 2001:db8::10.50001<->2001:db8:1::7.443,en0,Established,30,40,0,0,0,5.00 ms,1,2,RD,-,cubic,1,-,-,-,ch,"
	negative = "10:00:00.1,tcp4 192.0.2.10:50000<->198.51.100.7:443,en0,Established,-1,2,0,0,0,,,,,,,,,,,,"
	flow4    = "10:00:00.1,tcp4 192.0.2.10:50000<->198.51.100.7:443,en0,Established,1000,2000,0,0,0,5.00 ms,1,2,RD,-,cubic,1,-,-,-,ch,"
)

func (s *ParseSuite) TestRows() {
	want4 := collect.Flow{
		PID: 4242, Proto: proto, In: 1000, Out: 2000,
		Local: netip.MustParseAddrPort("192.0.2.10:50000"), Remote: netip.MustParseAddrPort("198.51.100.7:443"),
	}
	want6 := collect.Flow{
		PID: 4242, Proto: proto, In: 30, Out: 40,
		Local: netip.MustParseAddrPort("[2001:db8::10]:50001"), Remote: netip.MustParseAddrPort("[2001:db8:1::7]:443"),
	}
	tests := []struct {
		name  string
		lines []string
		want  []collect.Flow
	}{
		{"ipv4 flow takes the pid of the process row before it", []string{agent, flow4}, []collect.Flow{want4}},
		{
			"ipv6 flow has a dot before the port",
			[]string{agent, flow6},
			[]collect.Flow{want6},
		},
		{"listening socket is skipped", []string{agent, listen}, nil},
		{"process name with dots and spaces still gives the pid", []string{"10:00:00.0,my.tool name.77,,,1,2,0,0,0,,,,,,,,,,,,", flow4}, []collect.Flow{{
			PID: 77, Proto: proto, In: 1000, Out: 2000, Local: want4.Local, Remote: want4.Remote,
		}}},
		{"flow with no process row before it is dropped", []string{flow4}, nil},
		{"process row with no pid drops the flows after it", []string{agent, "10:00:00.2,agent,,,1,2,0,0,0,,,,,,,,,,,,", flow4}, nil},
		{"each flow takes the pid of the nearest process row above it", []string{agent, flow4, "10:00:00.3,other.77,,,1,2,0,0,0,,,,,,,,,,,,", flow6}, []collect.Flow{want4, {
			PID: 77, Proto: proto, In: 30, Out: 40, Local: want6.Local, Remote: want6.Remote,
		}}},
		{"negative byte count is dropped", []string{agent, negative}, nil},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			s.Equal(tc.want, s.parse(tc.lines...))
		})
	}
}

func (s *ParseSuite) TestMalformedLinesAreSkipped() {
	lines := []string{
		"", ",", "garbage", "10:00:00.1,tcp4 <->,en0,Established,1,2",
		"10:00:00.1,tcp4 192.0.2.10:99999<->198.51.100.7:443,en0,Established,1,2,0",
		"10:00:00.1,tcp4 192.0.2.10:1<->198.51.100.7:443,en0,Established,x,2,0",
		"10:00:00.1,tcp6 nonsense<->nonsense,en0,Established,1,2,0",
		"10:00:00.1,tcp4 192.0.2.10:1<->198.51.100.7:443",
		"10:00:00.2,x.1,,,1,2,0",
	}
	s.Empty(s.parse(lines...))
}

func (s *ParseSuite) TestCarriageReturnsOfATerminalAreIgnored() {
	got := s.parse("10:00:00.0,agent.4242,,,1000,2000,0,0,0,,,,,,,,,,,,\r", flow4+"\r")
	s.Require().Len(got, 1)
	s.Equal(int64(1000), got[0].In)
}

func (s *ParseSuite) TestAHeaderEndsTheSample() {
	f, err := os.Open("testdata/sample.csv")
	s.Require().NoError(err)
	defer func() { _ = f.Close() }()

	var p nettop.Parser
	var samples [][]collect.Flow
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if flows := p.Line(sc.Text()); flows != nil {
			samples = append(samples, flows)
		}
	}
	samples = append(samples, p.Flush())

	s.Require().Len(samples, 2)
	s.Len(samples[0], 3, "two flows of pid 4242 and one of pid 77; the idle process has none")
	s.Equal([]int{4242, 4242, 77}, []int{samples[0][0].PID, samples[0][1].PID, samples[0][2].PID})
	s.Require().Len(samples[1], 1)
	s.Equal(int64(2500), samples[1][0].Out)
}

func (s *ParseSuite) TestASampleIsBounded() {
	var p nettop.Parser
	p.Line(agent)
	for range 60_000 {
		p.Line(flow4)
	}
	s.Len(p.Flush(), 50_000)
}

func (s *ParseSuite) parse(lines ...string) []collect.Flow {
	var p nettop.Parser
	for _, l := range lines {
		s.Nil(p.Line(l), "no sample ends before the next header")
	}
	return p.Flush()
}
