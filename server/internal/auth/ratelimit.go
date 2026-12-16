package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"strings"

	"connectrpc.com/connect"
	"github.com/valkey-io/valkey-go"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
)

// incr counts one hit in a fixed window; INCR and PEXPIRE run atomically so a key can never outlive its window.
var incr = valkey.NewLuaScript(`local n = redis.call('INCR', KEYS[1])
if n == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[1]) end
return n`)

// Allow counts one hit on key in a fixed one-minute window and reports whether it is within limit.
func Allow(ctx context.Context, vk *realtime.Valkey, key string, limit int) (bool, error) {
	c, err := vk.Client()
	if err != nil {
		return false, err
	}
	n, err := incr.Exec(ctx, c, []string{key}, []string{"60000"}).AsInt64()
	if err != nil {
		return false, err
	}
	return n <= int64(limit), nil
}

// RateLimited is the RATE_LIMITED error.
func RateLimited(msg string) error {
	e := connect.NewError(connect.CodeResourceExhausted, errors.New(msg))
	if d, err := connect.NewErrorDetail(&v1.ErrorDetail{Reason: v1.ErrorReason_ERROR_REASON_RATE_LIMITED}); err == nil {
		e.AddDetail(d)
	}
	return e
}

// allowLogin counts a login attempt and fails closed: if Valkey is unreachable, logins are refused.
func (s *Service) allowLogin(ctx context.Context, ip, email string) error {
	sum := sha256.Sum256([]byte(strings.ToLower(email))) // keeps raw emails out of Valkey
	for _, key := range []string{"rl:ip:" + ip + ":login", "rl:email:" + hex.EncodeToString(sum[:16]) + ":login"} {
		ok, err := Allow(ctx, s.vk, key, s.loginLimit)
		if err != nil {
			s.log.ErrorContext(ctx, "rate limiter unavailable", "err", err)
			return connect.NewError(connect.CodeUnavailable, errors.New("login temporarily unavailable"))
		}
		if !ok {
			return RateLimited("too many login attempts, try again in a minute")
		}
	}
	return nil
}

// PeerIP strips the port from a peer address.
// shortcut: uses the socket peer address, trust X-Forwarded-For from Caddy in CP10
func PeerIP(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}
