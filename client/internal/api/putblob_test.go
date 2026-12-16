package api

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/shreyaspachpor/syncvault/client/internal/throttle"
)

type captureRT struct{ req *http.Request }

func (c *captureRT) RoundTrip(r *http.Request) (*http.Response, error) {
	c.req = r
	return &http.Response{StatusCode: 200, Body: http.NoBody, Request: r}, nil
}

func TestPutBlobIsReplayable(t *testing.T) {
	rt := &captureRT{}
	c := &Client{http: &http.Client{Transport: rt}, up: &throttle.Limiter{}, down: &throttle.Limiter{}}
	body := []byte("chunk bytes")
	if err := c.PutBlob(t.Context(), "http://store.invalid/k", nil, body); err != nil {
		t.Fatal(err)
	}
	if rt.req.GetBody == nil || rt.req.ContentLength != int64(len(body)) {
		t.Fatalf("GetBody nil or wrong ContentLength %d", rt.req.ContentLength)
	}
	rc, err := rt.req.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, body) {
		t.Fatalf("replayed %q", got)
	}
}
