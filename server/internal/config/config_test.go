package config

import (
	"strconv"
	"strings"
	"testing"
)

func setAll(t *testing.T) {
	for k, v := range map[string]string{
		"DATABASE_URL": "postgres://x", "VALKEY_ADDR": "localhost:6379", "S3_ENDPOINT": "http://localhost:8333",
		"S3_ACCESS_KEY": "a", "S3_SECRET_KEY": "s", "SYNCVAULT_HTTP_ADDR": "", "S3_REGION": "",
		"JWT_SECRET": strings.Repeat("k", 32), "WEB_ORIGIN": "http://localhost:5173", "LOGIN_RATE_LIMIT_PER_MINUTE": "",
	} {
		t.Setenv(k, v)
	}
}

func TestLoadDefaults(t *testing.T) {
	setAll(t)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":8080" || c.S3Region != "us-east-1" || c.LoginRateLimit != 5 {
		t.Fatalf("defaults not applied: %+v", c)
	}
}

func TestLoadMissing(t *testing.T) {
	setAll(t)
	t.Setenv("S3_SECRET_KEY", "")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "S3_SECRET_KEY") {
		t.Fatalf("want error naming S3_SECRET_KEY, got %v", err)
	}
}

func TestLoadShortJWTSecret(t *testing.T) {
	setAll(t)
	t.Setenv("JWT_SECRET", "too-short")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "JWT_SECRET") {
		t.Fatalf("want JWT_SECRET length error, got %v", err)
	}
}

func TestLoadLoginRateLimit(t *testing.T) {
	setAll(t)
	for v, ok := range map[string]bool{"100": true, "1": true, "0": false, "-3": false, "lots": false} {
		t.Setenv("LOGIN_RATE_LIMIT_PER_MINUTE", v)
		c, err := Load()
		if (err == nil) != ok {
			t.Errorf("%q: ok=%v, err=%v", v, ok, err)
		}
		if ok && strconv.Itoa(c.LoginRateLimit) != v {
			t.Errorf("%q: got %d", v, c.LoginRateLimit)
		}
	}
}
