package auth

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLinkInBrowser(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	opened := make(chan string, 1)
	done := make(chan Linked, 1)
	go func() {
		l, err := LinkInBrowser(ctx, "https://vault.example", "laptop", "windows", "1.0",
			func(u string) error { opened <- u; return nil })
		if err != nil {
			t.Error(err)
		}
		done <- l
	}()
	u, err := url.Parse(<-opened)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "vault.example" || u.Path != "/link-device" || q.Get("name") != "laptop" || q.Get("platform") != "windows" {
		t.Fatalf("opened %s", u)
	}
	cb := "http://127.0.0.1:" + q.Get("port") + "/callback"
	post := func(form url.Values) int {
		res, err := http.Post(cb, //nolint:gosec // the test's own loopback listener
			"application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	good := url.Values{"state": {q.Get("state")}, "user_id": {"u"}, "device_id": {"d"}, "access_token": {"a"}, "refresh_token": {"r"}}

	bad := url.Values{}
	for k, v := range good {
		bad[k] = v
	}
	bad.Set("state", "wrong")
	if c := post(bad); c != http.StatusForbidden {
		t.Fatalf("wrong state: %d", c)
	}
	bad.Set("state", q.Get("state"))
	bad.Del("refresh_token")
	if c := post(bad); c != http.StatusBadRequest {
		t.Fatalf("missing field: %d", c)
	}
	res, err := http.Get(cb) //nolint:gosec // the test's own loopback listener
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET callback: %d", res.StatusCode)
	}
	if c := post(good); c != http.StatusOK {
		t.Fatalf("good post: %d", c)
	}
	if l := <-done; l != (Linked{UserID: "u", DeviceID: "d", AccessToken: "a", RefreshToken: "r"}) {
		t.Fatalf("linked = %+v", l)
	}
}

func TestLinkInBrowserGivesUpWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := LinkInBrowser(ctx, "https://x", "n", "linux", "v", func(string) error { return nil }); err == nil {
		t.Fatal("expected an error after cancel")
	}
}
