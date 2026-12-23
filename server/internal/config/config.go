// Package config loads server settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds every server setting; see .env.example for meanings.
type Config struct {
	HTTPAddr    string
	DatabaseURL string
	ValkeyAddr  string
	S3Endpoint  string
	S3Region    string
	S3AccessKey string
	S3SecretKey string
	S3Bucket    string
	// S3PublicEndpoint is the origin presigned URLs are signed for: the address clients reach the store at.
	S3PublicEndpoint string
	JWTSecret        []byte
	WebOrigin        string
	// LoginRateLimit is password-login attempts allowed per minute, per IP and per email.
	LoginRateLimit int
	// QuotaBytesDefault is the storage quota new accounts get.
	QuotaBytesDefault int64
	// TrustedProxy is the host name of the reverse proxy whose X-Forwarded-For is believed ("" = never).
	TrustedProxy string
	// MaxAccounts caps total accounts and SignupLimitPerHour caps sign-ups per client IP per hour (0 = no limit).
	MaxAccounts, SignupLimitPerHour int
	// DemoEmail is the account StartDemo opens read-only for anyone ("" = no demo).
	DemoEmail string
	// RetentionInterval is how often the trash and version retention job runs.
	RetentionInterval time.Duration
	// GC timings (see .env.example): grace and orphan age, and how often each job runs.
	GCGrace, GCOrphanAge                                   time.Duration
	GCSweepInterval, GCMarkSweepInterval, GCOrphanInterval time.Duration
	ScrubInterval                                          time.Duration
	ScrubSample                                            int32
	// GCOrphanPages is how many bucket pages one orphan run walks before resuming next time.
	GCOrphanPages int32
	// WatchHeartbeat overrides WatchChanges' 25 s keep-alive; tests only, not read from the environment.
	WatchHeartbeat time.Duration
}

// Load reads the environment. Secrets have no defaults: a missing one is an error.
func Load() (Config, error) {
	var missing []string
	req := func(k string) string {
		v := os.Getenv(k)
		if v == "" {
			missing = append(missing, k)
		}
		return v
	}
	opt := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	c := Config{
		HTTPAddr:    opt("SYNCVAULT_HTTP_ADDR", ":8080"),
		DatabaseURL: req("DATABASE_URL"),
		ValkeyAddr:  req("VALKEY_ADDR"),
		S3Endpoint:  req("S3_ENDPOINT"),
		S3Region:    opt("S3_REGION", "us-east-1"),
		S3AccessKey: req("S3_ACCESS_KEY"),
		S3SecretKey: req("S3_SECRET_KEY"),
		S3Bucket:    opt("S3_BUCKET", "syncvault-chunks"),
		JWTSecret:   []byte(req("JWT_SECRET")),
		WebOrigin:   req("WEB_ORIGIN"),
		DemoEmail:   os.Getenv("DEMO_EMAIL"),
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("missing required environment variables: %v", missing)
	}
	n, err := strconv.Atoi(opt("LOGIN_RATE_LIMIT_PER_MINUTE", "5"))
	if err != nil || n < 1 {
		return Config{}, errors.New("LOGIN_RATE_LIMIT_PER_MINUTE must be an integer >= 1")
	}
	c.LoginRateLimit = n
	if c.TrustedProxy = os.Getenv("TRUSTED_PROXY"); strings.ContainsAny(c.TrustedProxy, " /:,") {
		return Config{}, errors.New("TRUSTED_PROXY must be a bare host name such as caddy, or empty")
	}
	for _, d := range []struct {
		key string
		dst *int
	}{{"MAX_ACCOUNTS", &c.MaxAccounts}, {"SIGNUP_LIMIT_PER_HOUR", &c.SignupLimitPerHour}} {
		if *d.dst, err = strconv.Atoi(opt(d.key, "0")); err != nil || *d.dst < 0 {
			return Config{}, fmt.Errorf("%s must be an integer >= 0 (0 = no limit)", d.key)
		}
	}
	if c.RetentionInterval, err = time.ParseDuration(opt("RETENTION_INTERVAL", "1h")); err != nil || c.RetentionInterval <= 0 {
		return Config{}, errors.New("RETENTION_INTERVAL must be a positive duration such as 1h")
	}
	if c.QuotaBytesDefault, err = strconv.ParseInt(opt("QUOTA_BYTES_DEFAULT", "5368709120"), 10, 64); err != nil || c.QuotaBytesDefault < 0 {
		return Config{}, errors.New("QUOTA_BYTES_DEFAULT must be a non-negative number of bytes")
	}
	for _, d := range []struct {
		key, def string
		dst      *time.Duration
	}{
		{"GC_GRACE", "24h", &c.GCGrace}, {"GC_ORPHAN_AGE", "48h", &c.GCOrphanAge},
		{"GC_INTERVAL", "1h", &c.GCSweepInterval}, {"GC_MARK_SWEEP_INTERVAL", "168h", &c.GCMarkSweepInterval},
		{"GC_ORPHAN_INTERVAL", "24h", &c.GCOrphanInterval}, {"SCRUB_INTERVAL", "24h", &c.ScrubInterval},
	} {
		if *d.dst, err = time.ParseDuration(opt(d.key, d.def)); err != nil || *d.dst <= 0 {
			return Config{}, fmt.Errorf("%s must be a positive duration such as %s", d.key, d.def)
		}
	}
	sample, err := strconv.ParseInt(opt("SCRUB_SAMPLE", "500"), 10, 32)
	if err != nil || sample < 0 {
		return Config{}, errors.New("SCRUB_SAMPLE must be a non-negative integer")
	}
	c.ScrubSample = int32(sample) //nolint:gosec // parsed with bitSize 32
	pages, err := strconv.ParseInt(opt("GC_ORPHAN_PAGES", "1000"), 10, 32)
	if err != nil || pages < 1 {
		return Config{}, errors.New("GC_ORPHAN_PAGES must be a positive integer")
	}
	c.GCOrphanPages = int32(pages) //nolint:gosec // parsed with bitSize 32
	c.S3PublicEndpoint = opt("S3_PUBLIC_ENDPOINT", c.S3Endpoint)
	if len(c.JWTSecret) < 32 {
		return Config{}, errors.New("JWT_SECRET must be at least 32 bytes")
	}
	return c, nil
}
