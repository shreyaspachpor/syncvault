package auth

import (
	"net/http"
	"testing"
)

func TestClientIP(t *testing.T) {
	// "localhost" stands in for the proxy's host name: it resolves to 127.0.0.1 (and ::1).
	hdr := func(v ...string) http.Header { return http.Header{"X-Forwarded-For": v} }
	cases := []struct {
		name, trusted, peer string
		h                   http.Header
		want                string
	}{
		{"visitor A through the proxy", "localhost", "127.0.0.1:5000", hdr("203.0.113.1"), "203.0.113.1"},
		{"visitor B through the proxy", "localhost", "127.0.0.1:5001", hdr("203.0.113.2"), "203.0.113.2"},
		{"forged header from a non-proxy peer", "localhost", "198.51.100.9:5000", hdr("203.0.113.1"), "198.51.100.9"},
		{"no proxy configured", "", "127.0.0.1:5000", hdr("203.0.113.1"), "127.0.0.1"},
		{"visitor-supplied entry before the proxy's own", "localhost", "127.0.0.1:5000", hdr("1.2.3.4, 203.0.113.1"), "203.0.113.1"},
		{"entries spread over several header lines", "localhost", "127.0.0.1:5000", hdr("1.2.3.4", "203.0.113.1"), "203.0.113.1"},
		{"ipv6 client", "localhost", "127.0.0.1:5000", hdr("2001:db8::1"), "2001:db8::1"},
		{"garbage header", "localhost", "127.0.0.1:5000", hdr("not-an-ip"), "127.0.0.1"},
		{"empty last entry", "localhost", "127.0.0.1:5000", hdr("203.0.113.1,"), "127.0.0.1"},
		{"missing header", "localhost", "127.0.0.1:5000", http.Header{}, "127.0.0.1"},
		{"lookup fails", "no-such-host.invalid", "127.0.0.1:5000", hdr("203.0.113.1"), "127.0.0.1"},
		{"peer without a port", "localhost", "127.0.0.1", hdr("203.0.113.1"), "203.0.113.1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ClientIP(t.Context(), c.trusted, c.peer, c.h); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}
