// Package config loads server settings from environment variables.
package config

import (
	"fmt"
	"os"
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
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("missing required environment variables: %v", missing)
	}
	return c, nil
}
