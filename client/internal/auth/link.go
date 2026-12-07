package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Linked is what the web app posts back after registering this computer as a device.
type Linked struct {
	UserID, DeviceID, AccessToken, RefreshToken string
}

// LinkInBrowser opens <webOrigin>/link-device and waits for the signed-in web app to post the
// new device's tokens to a one-shot listener on 127.0.0.1 (a top-level form POST, so no CORS).
// open receives the URL to show the user; it should start a browser.
func LinkInBrowser(ctx context.Context, webOrigin, name, platform, version string, open func(string) error) (Linked, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return Linked{}, err
	}
	state := randomToken()
	got := make(chan Linked, 1)
	srv := &http.Server{Handler: callbackHandler(state, got), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	q := url.Values{
		"port":     {strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)},
		"state":    {state},
		"name":     {name},
		"platform": {platform},
		"version":  {version},
	}
	if err := open(webOrigin + "/link-device?" + q.Encode()); err != nil {
		return Linked{}, err
	}
	select {
	case l := <-got:
		time.Sleep(200 * time.Millisecond) // let the "you can close this tab" page finish sending
		return l, nil
	case <-ctx.Done():
		return Linked{}, fmt.Errorf("waiting for the browser: %w", ctx.Err())
	}
}

const donePage = `<!doctype html><meta charset="utf-8"><title>SyncVault</title>
<body style="font-family:system-ui;margin:3rem"><h1>This computer is linked</h1>
<p>You can close this tab and return to the terminal.</p></body>`

func callbackHandler(state string, got chan<- Linked) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("state")), []byte(state)) != 1 {
			http.Error(w, "state mismatch", http.StatusForbidden)
			return
		}
		l := Linked{
			UserID:       r.PostForm.Get("user_id"),
			DeviceID:     r.PostForm.Get("device_id"),
			AccessToken:  r.PostForm.Get("access_token"),
			RefreshToken: r.PostForm.Get("refresh_token"),
		}
		if l.UserID == "" || l.DeviceID == "" || l.AccessToken == "" || l.RefreshToken == "" {
			http.Error(w, "missing fields", http.StatusBadRequest)
			return
		}
		select {
		case got <- l: // only the first valid post counts
		default:
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, donePage)
	})
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // crypto/rand.Read never fails on supported platforms
	return base64.RawURLEncoding.EncodeToString(b)
}
