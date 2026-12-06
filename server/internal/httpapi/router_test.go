package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code, rec.Body.String()
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func ok(context.Context) error { return nil }

func TestHealthz(t *testing.T) {
	code, body := get(t, NewRouter(quiet, nil, nil), "/healthz")
	if code != http.StatusOK || !strings.Contains(body, `"ok"`) {
		t.Fatalf("got %d %s", code, body)
	}
}

func TestReadyzAllOK(t *testing.T) {
	code, body := get(t, NewRouter(quiet, map[string]Check{"postgres": ok, "valkey": ok, "storage": ok}, nil), "/readyz")
	if code != http.StatusOK {
		t.Fatalf("got %d %s", code, body)
	}
}

func TestReadyzFailureHidesError(t *testing.T) {
	bad := func(context.Context) error { return errors.New("dial tcp 10.0.0.5:6379: secret detail") }
	code, body := get(t, NewRouter(quiet, map[string]Check{"postgres": ok, "valkey": bad}, nil), "/readyz")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d", code)
	}
	var res map[string]string
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	if res["valkey"] != "fail" || res["postgres"] != "ok" {
		t.Fatalf("got %v", res)
	}
	if strings.Contains(body, "secret") {
		t.Fatalf("error text leaked: %s", body)
	}
}
