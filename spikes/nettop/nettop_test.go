//go:build darwin

package main

import (
	"bytes"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type NettopSuite struct {
	suite.Suite
}

func TestNettopSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(NettopSuite))
}

const (
	header      = "time,,interface,state,bytes_in,bytes_out,rx_dupe,rx_ooo,re-tx,rtt_avg,rcvsize,tx_win,tc_class,tc_mgt,cc_algo,P,C,R,W,arch,"
	processRow  = "13:31:50.288256,spike.11425,,,123456,123456,0,0,0,,,,,,,,,,,,"
	clientRow   = "13:31:50.288215,tcp4 127.0.0.1:65363<->127.0.0.1:65362,lo0,Established,0,123456,0,0,0,1.00 ms,408300,284992,BE,-,cubic,-,-,-,-,so,"
	serverRow   = "13:31:50.288235,tcp4 127.0.0.1:65362<->127.0.0.1:65363,lo0,Established,123456,0,0,0,0,1.00 ms,284992,408320,BE,-,cubic,-,-,-,-,so,"
	listenRow   = "13:31:50.288194,tcp4 127.0.0.1:65362<->*:*,lo0,Listen,,,,,,,,,,-,cubic,-,-,-,-,so,"
	flowLasting = 2500 * time.Millisecond
)

func (s *NettopSuite) TestFlowRow() {
	cases := []struct {
		name     string
		line     string
		wantPort uint16
		wantSent int64
		wantOK   bool
	}{
		{"the header is not a flow", header, 0, 0, false},
		{"a per-process summary is not a flow", processRow, 0, 0, false},
		{"the sending side reports its bytes out", clientRow, 65363, 123456, true},
		{"the receiving side reports zero bytes out", serverRow, 65362, 0, true},
		{"a listening socket has no byte counts", listenRow, 0, 0, false},
		{"a truncated row is skipped", "13:31:50,tcp4 127.0.0.1:1<->127.0.0.1:2", 0, 0, false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			port, sent, ok := flowRow(c.line)
			s.Equal(c.wantOK, ok)
			s.Equal(c.wantPort, port)
			s.Equal(c.wantSent, sent)
		})
	}
}

func (s *NettopSuite) TestBytesByPortKeepsTheLargestSample() {
	later := strings.Replace(clientRow, ",0,123456,", ",0,200000,", 1)
	got := bytesByPort(strings.NewReader(strings.Join([]string{header, clientRow, header, later, processRow}, "\n")))
	s.Equal(map[uint16]int64{65363: 200000}, got)
}

func (s *NettopSuite) TestTransferSendsEveryByte() {
	listener, err := new(net.ListenConfig).Listen(s.T().Context(), "tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer func() { _ = listener.Close() }()
	received := make(chan int, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			received <- -1
			return
		}
		defer func() { _ = conn.Close() }()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(conn)
		received <- buf.Len()
	}()

	port, err := transfer(s.T().Context(), listener.Addr().String(), 80*time.Millisecond)
	s.Require().NoError(err)
	s.NotZero(port)
	s.Equal(flowBytes, <-received)
}

// TestNettopCountsAFlowThatOutlivesASample pins the finding that nettop's count is exact once a
// sample happens after the last write, while the flow is still open.
func (s *NettopSuite) TestNettopCountsAFlowThatOutlivesASample() {
	listener, err := new(net.ListenConfig).Listen(s.T().Context(), "tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer func() { _ = listener.Close() }()
	go drain(listener)

	var out bytes.Buffer
	nettop := nettopCommand(s.T().Context(), 3)
	nettop.Stdout = &out
	s.Require().NoError(nettop.Start())

	conn, err := new(net.Dialer).DialContext(s.T().Context(), "tcp", listener.Addr().String())
	s.Require().NoError(err)
	_, err = conn.Write(make([]byte, flowBytes))
	s.Require().NoError(err)
	time.Sleep(flowLasting)
	s.Require().NoError(nettop.Wait())
	_ = conn.Close()

	local := netip.MustParseAddrPort(conn.LocalAddr().String())
	s.Equal(int64(flowBytes), bytesByPort(&out)[local.Port()])
}
