package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
)

type statServer struct {
	syncvaultv1connect.UnimplementedFileServiceHandler
}

func (statServer) Stat(_ context.Context, req *connect.Request[v1.StatRequest]) (*connect.Response[v1.StatResponse], error) {
	if req.Header().Get("Authorization") != "Bearer fresh" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("token revoked"))
	}
	return connect.NewResponse(&v1.StatResponse{File: &v1.FileInfo{Id: req.Msg.GetFileId()}}), nil
}

// tokens hands out "stale" until invalidated.
type tokens struct {
	mu          sync.Mutex
	invalidated int
}

func (t *tokens) Token(context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.invalidated > 0 {
		return "fresh", nil
	}
	return "stale", nil
}

func (t *tokens) Invalidate() {
	t.mu.Lock()
	t.invalidated++
	t.mu.Unlock()
}

func TestUnauthenticatedInvalidatesAndRetriesOnce(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle(syncvaultv1connect.NewFileServiceHandler(statServer{}))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ts := &tokens{}
	f, err := New(srv.URL, ts).Stat(t.Context(), "f1")
	if err != nil || f.GetId() != "f1" {
		t.Fatalf("Stat = %v, %v", f, err)
	}
	if ts.invalidated != 1 {
		t.Fatalf("invalidated %d times, want 1", ts.invalidated)
	}
}
