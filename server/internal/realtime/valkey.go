// Package realtime fans change notifications out through Valkey (CP5).
package realtime

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"time"
)

// PingValkey checks that Valkey answers PING.
// shortcut: raw PING with no AUTH/TLS, replace with the Valkey client chosen in CP5
func PingValkey(ctx context.Context, addr string) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(3 * time.Second)
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	if _, err := conn.Write([]byte("*1\r\n$4\r\nPING\r\n")); err != nil {
		return err
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return err
	}
	if strings.TrimRight(line, "\r\n") != "+PONG" {
		return fmt.Errorf("unexpected PING reply %q", line)
	}
	return nil
}
