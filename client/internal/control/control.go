// Package control lets the CLI talk to the running daemon: a 127.0.0.1-only HTTP API
// guarded by a random bearer token, found through <state dir>/control.json.
package control

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// ErrNotRunning means no daemon answered.
var ErrNotRunning = errors.New("SyncVault is not running: start it with `syncvault start`")

// Handlers are the daemon actions the API exposes.
type Handlers struct {
	Status    func() any
	Pause     func()
	Resume    func()
	Conflicts func() []string
}

type file struct {
	Port  int    `json:"port"`
	Token string `json:"token"`
}

const fileName = "control.json"

// Handler serves the API; every request needs "Authorization: Bearer <token>".
func Handler(token string, h Handlers) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, h.Status()) })
	mux.HandleFunc("GET /conflicts", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, h.Conflicts()) })
	mux.HandleFunc("POST /pause", func(w http.ResponseWriter, _ *http.Request) { h.Pause(); w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("POST /resume", func(w http.ResponseWriter, _ *http.Request) { h.Resume(); w.WriteHeader(http.StatusNoContent) })
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// Start serves the API on a random 127.0.0.1 port and records it in stateDir/control.json.
// The returned stop function shuts the server down and removes the file.
func Start(stateDir string, h Handlers) (stop func(), err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	tok := make([]byte, 32)
	_, _ = rand.Read(tok)
	f := file{Port: ln.Addr().(*net.TCPAddr).Port, Token: base64.RawURLEncoding.EncodeToString(tok)}
	b, _ := json.Marshal(f)
	path := filepath.Join(stateDir, fileName)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	srv := &http.Server{Handler: Handler(f.Token, h), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return func() {
		_ = srv.Close()
		_ = os.Remove(path)
	}, nil
}

// Client calls a running daemon.
type Client struct {
	base, token string
	http        *http.Client
}

// Dial reads stateDir/control.json and checks that the daemon answers.
func Dial(stateDir string) (*Client, error) {
	b, err := os.ReadFile(filepath.Join(stateDir, fileName)) //nolint:gosec // our own state dir
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotRunning
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("control.json: %w", err)
	}
	c := &Client{base: fmt.Sprintf("http://127.0.0.1:%d", f.Port), token: f.Token, http: &http.Client{Timeout: 5 * time.Second}}
	if err := c.do(http.MethodGet, "/status", nil); err != nil {
		return nil, ErrNotRunning // a stale file from a crashed daemon
	}
	return c, nil
}

// Running reports whether a daemon answers for stateDir.
func Running(stateDir string) bool {
	_, err := Dial(stateDir)
	return err == nil
}

// Status decodes the daemon's status into out.
func (c *Client) Status(out any) error { return c.do(http.MethodGet, "/status", out) }

// Conflicts lists conflicted copies.
func (c *Client) Conflicts() ([]string, error) {
	var out []string
	return out, c.do(http.MethodGet, "/conflicts", &out)
}

// Pause stops syncing.
func (c *Client) Pause() error { return c.do(http.MethodPost, "/pause", nil) }

// Resume restarts syncing.
func (c *Client) Resume() error { return c.do(http.MethodPost, "/resume", nil) }

func (c *Client) do(method, path string, out any) error {
	req, err := http.NewRequestWithContext(context.Background(), method, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("daemon: %s: %s", res.Status, b)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}
