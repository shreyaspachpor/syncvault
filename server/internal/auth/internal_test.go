package auth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"connectrpc.com/connect"
)

func TestInternalIgnoresClientCancellation(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Internal(gone, log, errors.New("conn closed")); connect.CodeOf(err) != connect.CodeCanceled {
		t.Fatalf("canceled request: %v", err)
	}
	if err := Internal(context.Background(), log, context.Canceled); connect.CodeOf(err) != connect.CodeCanceled {
		t.Fatalf("canceled error: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("cancellation was logged: %s", buf.String())
	}
	if err := Internal(context.Background(), log, errors.New("db down")); connect.CodeOf(err) != connect.CodeInternal || buf.Len() == 0 {
		t.Fatalf("real failure: %v, logged %q", err, buf.String())
	}
}
