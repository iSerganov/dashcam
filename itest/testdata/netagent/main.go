// Command itest-net-agent plays an agent for the network end-to-end test. It reads one command a
// line from stdin and prints "done" once it has carried it out:
//
//	hold ADDR BYTES MS
//
// connects to ADDR, which must be on 127.0.0.1, sends BYTES at once, reads what the server sends,
// keeps the connection open for MS milliseconds and closes it.
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

func main() {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		if err := run(strings.Fields(in.Text())); err != nil {
			fmt.Fprintln(os.Stderr, "itest-net-agent:", err)
			os.Exit(1)
		}
		fmt.Println("done")
	}
}

func run(args []string) error {
	if len(args) != 4 || args[0] != "hold" {
		return fmt.Errorf("want: hold ADDR BYTES MS, not %q", args)
	}
	addr, err := netip.ParseAddrPort(args[1])
	if err != nil || !addr.Addr().IsLoopback() {
		return fmt.Errorf("address %q: want one on the loopback", args[1])
	}
	size, err := strconv.Atoi(args[2])
	if err != nil {
		return err
	}
	ms, err := strconv.Atoi(args[3])
	if err != nil {
		return err
	}
	conn, err := new(net.Dialer).DialContext(context.Background(), "tcp", addr.String())
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write(make([]byte, size)); err != nil {
		return err
	}
	go func() { _, _ = io.Copy(io.Discard, conn) }()
	time.Sleep(time.Duration(ms) * time.Millisecond)
	return nil
}
