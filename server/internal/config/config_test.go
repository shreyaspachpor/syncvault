package config

import (
	"strings"
	"testing"
)

func setAll(t *testing.T) {
	for k, v := range map[string]string{
		"DATABASE_URL": "postgres://x", "VALKEY_ADDR": "localhost:6379", "S3_ENDPOINT": "http://localhost:8333",
		"S3_ACCESS_KEY": "a", "S3_SECRET_KEY": "s", "SYNCVAULT_HTTP_ADDR": "", "S3_REGION": "",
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
	if c.HTTPAddr != ":8080" || c.S3Region != "us-east-1" {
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
