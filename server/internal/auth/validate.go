package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/mail"
	"strings"
	"unicode"
	"unicode/utf8"

	"connectrpc.com/connect"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

var platforms = map[string]bool{"web": true, "windows": true, "macos": true, "linux": true, "android": true, "ios": true}

func invalid(msg string) error { return connect.NewError(connect.CodeInvalidArgument, errors.New(msg)) }

func unauthenticated(msg string) error {
	return connect.NewError(connect.CodeUnauthenticated, errors.New(msg))
}

// Internal logs err with the request context and returns an error that hides it from the caller.
func Internal(ctx context.Context, log *slog.Logger, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) { // the client went away (closed tab, reconnect)
		return connect.NewError(connect.CodeCanceled, err)
	}
	log.ErrorContext(ctx, "internal error", "err", err)
	return connect.NewError(connect.CodeInternal, errors.New("internal error"))
}

// normalizeEmail trims and validates a bare address (no display-name form); comparisons elsewhere ignore case.
func normalizeEmail(s string) (string, error) {
	s = strings.TrimSpace(s)
	a, err := mail.ParseAddress(s)
	if len(s) > 254 || err != nil || a.Address != s {
		return "", invalid("invalid email address")
	}
	return s, nil
}

func validPassword(p string) error {
	if len(p) < 8 || len(p) > 128 {
		return invalid("password must be 8 to 128 bytes")
	}
	return nil
}

// CleanName trims a user-supplied label and requires 1 to 100 printable characters.
func CleanName(s, field string) (string, error) {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	if !utf8.ValidString(s) || n < 1 || n > 100 || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return "", invalid(field + " must be 1 to 100 printable characters")
	}
	return s, nil
}

// ValidateDevice checks a DeviceInfo and returns a cleaned copy.
func ValidateDevice(d *v1.DeviceInfo) (*v1.DeviceInfo, error) {
	if d == nil {
		return nil, invalid("device is required")
	}
	name, err := CleanName(d.GetName(), "device name")
	if err != nil {
		return nil, err
	}
	if !platforms[d.GetPlatform()] {
		return nil, invalid("device platform must be one of web, windows, macos, linux, android, ios")
	}
	if len(d.GetClientVersion()) > 50 {
		return nil, invalid("client_version must be at most 50 bytes")
	}
	return &v1.DeviceInfo{Name: name, Platform: d.GetPlatform(), ClientVersion: d.GetClientVersion(), DeviceId: d.GetDeviceId()}, nil
}
