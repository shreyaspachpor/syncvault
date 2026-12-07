package control

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func handlers(paused *bool) Handlers {
	return Handlers{
		Status:    func() any { return map[string]any{"state": "synced", "paused": *paused} },
		Pause:     func() { *paused = true },
		Resume:    func() { *paused = false },
		Conflicts: func() []string { return []string{"a (conflicted copy).txt"} },
	}
}

func TestHandlerRequiresToken(t *testing.T) {
	var paused bool
	h := Handler("secret", handlers(&paused))
	for _, auth := range []string{"", "Bearer wrong", "secret", "Bearer secret2"} {
		req := httptest.NewRequest(http.MethodPost, "/pause", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("auth %q: %d", auth, rec.Code)
		}
	}
	if paused {
		t.Fatal("an unauthorised request paused the daemon")
	}
	req := httptest.NewRequest(http.MethodGet, "/pause", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /pause: %d", rec.Code)
	}
}

func TestStartDialAndCommands(t *testing.T) {
	dir := t.TempDir()
	if Running(dir) {
		t.Fatal("running before start")
	}
	var paused bool
	stop, err := Start(dir, handlers(&paused))
	if err != nil {
		t.Fatal(err)
	}
	c, err := Dial(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Pause(); err != nil || !paused {
		t.Fatalf("pause: %v paused=%v", err, paused)
	}
	var st struct{ State string }
	if err := c.Status(&st); err != nil || st.State != "synced" {
		t.Fatalf("status: %+v %v", st, err)
	}
	if err := c.Resume(); err != nil || paused {
		t.Fatalf("resume: %v paused=%v", err, paused)
	}
	if cs, err := c.Conflicts(); err != nil || len(cs) != 1 || !strings.Contains(cs[0], "conflicted") {
		t.Fatalf("conflicts: %v %v", cs, err)
	}
	stop()
	if Running(dir) {
		t.Fatal("still running after stop")
	}
}
