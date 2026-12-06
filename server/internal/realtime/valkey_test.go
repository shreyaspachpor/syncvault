package realtime

import (
	"bufio"
	"context"
	"net"
	"testing"
	"time"
)

// fakeValkey answers one connection's first line with reply.
func fakeValkey(t *testing.T, reply string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		r := bufio.NewReader(c)
		for range 3 { // *1, $4, PING
			if _, err := r.ReadString('\n'); err != nil {
				return
			}
		}
		_, _ = c.Write([]byte(reply))
	}()
	return ln.Addr().String()
}

func TestPingValkey(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := PingValkey(ctx, fakeValkey(t, "+PONG\r\n")); err != nil {
		t.Fatalf("PONG: %v", err)
	}
	if err := PingValkey(ctx, fakeValkey(t, "-ERR nope\r\n")); err == nil {
		t.Fatal("want error on non-PONG reply")
	}
}
