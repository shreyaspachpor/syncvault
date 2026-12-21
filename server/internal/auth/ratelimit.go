package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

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
	return AllowIn(ctx, vk, key, limit, time.Minute)
}

// AllowIn is Allow with a window of the given length (the window starts at the first hit).
func AllowIn(ctx context.Context, vk *realtime.Valkey, key string, limit int, window time.Duration) (bool, error) {
	c, err := vk.Client()
	if err != nil {
		return false, err
	}
	n, err := incr.Exec(ctx, c, []string{key}, []string{strconv.FormatInt(window.Milliseconds(), 10)}).AsInt64()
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

// allowSignup counts a sign-up attempt for ip in an hour window (SIGNUP_LIMIT_PER_HOUR; 0 = unlimited) and fails closed.
func (s *Service) allowSignup(ctx context.Context, ip string) error {
	if s.SignupLimitPerHour <= 0 {
		return nil
	}
	ok, err := AllowIn(ctx, s.vk, "rl:ip:"+ip+":signup", s.SignupLimitPerHour, time.Hour)
	if err != nil {
		s.log.ErrorContext(ctx, "rate limiter unavailable", "err", err)
		return connect.NewError(connect.CodeUnavailable, errors.New("sign-up temporarily unavailable"))
	}
	if !ok {
		return RateLimited("Too many sign-ups from your network. Try again in an hour.")
	}
	return nil
}

// errAccountLimit is shown to visitors as is. It carries no error reason: the web app turns QUOTA_EXCEEDED into
// "Storage full", which would be wrong here.
func errAccountLimit() error {
	return connect.NewError(connect.CodeResourceExhausted, errors.New("Sign-ups are closed: this server has reached its account limit")) //nolint:staticcheck // a sentence for visitors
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

// ClientIP is the visitor's IP for rate limits. It is the socket peer's IP, except when the peer is one of the
// addresses the host name trusted currently resolves to (the reverse proxy): then it is the last address in
// X-Forwarded-For, the one the proxy itself appended. trusted == "" never trusts a header. A missing or invalid
// header, or a failed lookup, falls back to the peer. Caddy discards a visitor's own X-Forwarded-For (deploy/Caddyfile
// sets no trusted_proxies), so the last entry is the real client.
func ClientIP(ctx context.Context, trusted, peerAddr string, h http.Header) string {
	host, _, err := net.SplitHostPort(peerAddr)
	if err != nil {
		host = peerAddr
	}
	peer := net.ParseIP(host)
	if trusted == "" || peer == nil {
		return host
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, trusted)
	if err != nil || !slices.ContainsFunc(addrs, func(a net.IPAddr) bool { return a.IP.Equal(peer) }) {
		return host
	}
	parts := strings.Split(strings.Join(h.Values("X-Forwarded-For"), ","), ",")
	if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
		return ip.String()
	}
	return host
}
