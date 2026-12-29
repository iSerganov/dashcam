package dnscap

import "golang.org/x/net/bpf"

// Labels of the filter's two exits.
const (
	keep = "keep"
	drop = "drop"
)

// SnapLen is the most bytes of a packet the filter keeps: enough for a DNS response over UDP with
// EDNS and for the first segment of a ClientHello.
const SnapLen = 8192

// Filter returns the kernel packet filter for a link whose header is linkHeader bytes long. It
// keeps unfragmented IPv4 and IPv6 packets that are DNS responses from port 53 over UDP or TCP,
// and TCP segments to port 443 whose payload starts a TLS ClientHello, and drops the rest in the
// kernel, so a large download costs nothing here.
func Filter(linkHeader uint32) ([]bpf.RawInstruction, error) {
	l := linkHeader
	prog := assemble([]step{
		{ins: bpf.LoadAbsolute{Off: l, Size: 1}},
		{ins: bpf.ALUOpConstant{Op: bpf.ALUOpAnd, Val: 0xf0}},
		{cond: bpf.JumpEqual, val: 0x40, yes: "v4", no: "not4"},
		{label: "v4", ins: bpf.LoadAbsolute{Off: l + 6, Size: 2}},
		{cond: bpf.JumpBitsSet, val: 0x3fff, yes: drop, no: "whole"},
		{label: "whole", ins: bpf.LoadMemShift{Off: l}},
		{ins: bpf.LoadAbsolute{Off: l + 9, Size: 1}},
		{jump: "proto"},
		{label: "not4", cond: bpf.JumpEqual, val: 0x60, yes: "v6", no: drop},
		{label: "v6", ins: bpf.LoadConstant{Dst: bpf.RegX, Val: ipv6Hdr}},
		{ins: bpf.LoadAbsolute{Off: l + 6, Size: 1}},
		{label: "proto", cond: bpf.JumpEqual, val: protoUDP, yes: "udp", no: "nudp"},
		{label: "nudp", cond: bpf.JumpEqual, val: protoTCP, yes: "tcp", no: drop},
		{label: "udp", ins: bpf.LoadIndirect{Off: l, Size: 2}},
		{cond: bpf.JumpEqual, val: portDNS, yes: keep, no: drop},
		{label: "tcp", ins: bpf.LoadIndirect{Off: l, Size: 2}},
		{cond: bpf.JumpEqual, val: portDNS, yes: keep, no: "dport"},
		{label: "dport", ins: bpf.LoadIndirect{Off: l + 2, Size: 2}},
		{cond: bpf.JumpEqual, val: portHTTPS, yes: "hello", no: drop},
		// X becomes the offset of the TCP payload: the IP header plus the TCP data offset.
		{label: "hello", ins: bpf.LoadIndirect{Off: l + 12, Size: 1}},
		{ins: bpf.ALUOpConstant{Op: bpf.ALUOpAnd, Val: 0xf0}},
		{ins: bpf.ALUOpConstant{Op: bpf.ALUOpShiftRight, Val: 2}},
		{ins: bpf.ALUOpX{Op: bpf.ALUOpAdd}},
		{ins: bpf.TAX{}},
		{ins: bpf.LoadIndirect{Off: l, Size: 1}},
		{cond: bpf.JumpEqual, val: recordHandshake, yes: "type", no: drop},
		{label: "type", ins: bpf.LoadIndirect{Off: l + recordHeader, Size: 1}},
		{cond: bpf.JumpEqual, val: typeClientHello, yes: keep, no: drop},
		{label: keep, ins: bpf.RetConstant{Val: SnapLen}},
		{label: drop, ins: bpf.RetConstant{Val: 0}},
	})
	return bpf.Assemble(prog)
}

// step is one instruction of the filter. A step with a cond is a conditional jump to the steps
// labelled yes and no; one with jump is an unconditional jump.
type step struct {
	label         string
	ins           bpf.Instruction
	cond          bpf.JumpTest
	val           uint32
	yes, no, jump string
}

// assemble resolves the labels of steps into relative jumps. Every jump goes forward, as BPF
// requires.
func assemble(steps []step) []bpf.Instruction {
	at := map[string]int{}
	for i, s := range steps {
		if s.label != "" {
			at[s.label] = i
		}
	}
	skip := func(from int, label string) uint8 { return uint8(at[label] - from - 1) } //nolint:gosec // the program is a few dozen steps long
	prog := make([]bpf.Instruction, len(steps))
	for i, s := range steps {
		switch {
		case s.jump != "":
			prog[i] = bpf.Jump{Skip: uint32(skip(i, s.jump))}
		case s.yes != "":
			prog[i] = bpf.JumpIf{Cond: s.cond, Val: s.val, SkipTrue: skip(i, s.yes), SkipFalse: skip(i, s.no)}
		default:
			prog[i] = s.ins
		}
	}
	return prog
}
