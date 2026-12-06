package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLogLinesCarryIdentity(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(NewLogHandler(slog.NewJSONHandler(&buf, nil)))
	rpc := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		SetIdentity(r.Context(), "user-1", "device-1")
		log.InfoContext(r.Context(), "inside handler")
	})
	h := NewRouter(log, nil, map[string]http.Handler{"/svc/": rpc})
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/svc/Method", nil))

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want handler line + access line, got %q", buf.String())
	}
	for _, l := range lines {
		for _, want := range []string{`"request_id":"`, `"user_id":"user-1"`, `"device_id":"device-1"`} {
			if !strings.Contains(l, want) {
				t.Errorf("line %s lacks %s", l, want)
			}
		}
	}
}
