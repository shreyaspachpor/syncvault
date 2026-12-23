package main

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/emptypb"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/config"
)

func TestDemoIsOffByDefault(t *testing.T) {
	_, err := authWith(t, func(*config.Config) {}).StartDemo(t.Context(), connect.NewRequest(&v1.StartDemoRequest{}))
	wantCode(t, err, connect.CodeNotFound)
}

func TestDemoSessionCanOnlyRead(t *testing.T) {
	resetLimits(t)
	email := newEmail()
	owner := register(t, email, "web").Msg.GetSession()
	cfg := config.Config{JWTSecret: []byte(strings.Repeat("t", 32)), WebOrigin: "http://localhost:5173", LoginRateLimit: 5, DemoEmail: email}
	h, err := newHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), pool, vk, testBlob, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	c := syncvaultv1connect.NewAuthServiceClient(s.Client(), s.URL)

	check, err := c.StartDemo(t.Context(), connect.NewRequest(&v1.StartDemoRequest{CheckOnly: true}))
	if err != nil || check.Msg.GetSession() != nil {
		t.Fatalf("check_only: %v %v", check, err)
	}
	start := func() *v1.Session {
		t.Helper()
		res, err := c.StartDemo(t.Context(), connect.NewRequest(&v1.StartDemoRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Header().Values("Set-Cookie")) != 0 {
			t.Fatal("a demo session must not set the refresh cookie")
		}
		checkSession(t, res.Msg.GetSession(), false)
		return res.Msg.GetSession()
	}
	demo, again := start(), start()
	if demo.GetUserId() != owner.GetUserId() || demo.GetDeviceId() == owner.GetDeviceId() || again.GetDeviceId() != demo.GetDeviceId() {
		t.Fatalf("want the demo account on one shared device: owner %v, demo %v, again %v", owner, demo, again)
	}

	// Every procedure in the API, so one added later is covered too. An empty request is enough: the refusal comes first.
	reads := map[string]bool{}
	for _, p := range []string{
		"AccountService/GetUsage", "DeviceService/ListDevices", "FileService/ListFolder", "FileService/Stat",
		"FileService/GetDownloadPlan", "FileService/ListTrash", "FileService/ListVersions", "KeyService/GetMyKeys",
		"ShareService/ListMembers", "ShareService/ListSharedWithMe", "SyncService/ListChanges", "SyncService/WatchChanges",
	} {
		reads["/syncvault.v1."+p] = true
	}
	public := map[string]bool{"Register": true, "Login": true, "BeginPasskeyLogin": true, "FinishPasskeyLogin": true, "Refresh": true, "Logout": true, "StartDemo": true}
	n := 0
	protoregistry.GlobalFiles.RangeFilesByPackage("syncvault.v1", func(f protoreflect.FileDescriptor) bool {
		for i := range f.Services().Len() {
			for j := range f.Services().Get(i).Methods().Len() {
				m := f.Services().Get(i).Methods().Get(j)
				path := "/" + string(m.Parent().FullName()) + "/" + string(m.Name())
				if m.IsStreamingServer() || (strings.Contains(path, "AuthService") && public[string(m.Name())]) {
					continue
				}
				n++
				raw := connect.NewClient[emptypb.Empty, emptypb.Empty](s.Client(), s.URL+path)
				_, err := raw.CallUnary(context.Background(), bearer(&emptypb.Empty{}, demo.GetAccessToken()))
				refused := connect.CodeOf(err) == connect.CodePermissionDenied && strings.Contains(err.Error(), "the demo is look-only")
				if refused == reads[path] {
					t.Errorf("%s: refused = %v (%v)", path, refused, err)
				}
			}
		}
		return true
	})
	if n < 30 {
		t.Fatalf("only %d procedures checked", n)
	}
	// Signing in to the account normally still allows changes.
	if _, err := filec.CreateFolder(t.Context(), bearer(&v1.CreateFolderRequest{Name: "Samples"}, owner.GetAccessToken())); connect.CodeOf(err) == connect.CodePermissionDenied {
		t.Fatal(err)
	}
}

const demoLimit = 30 // demoStartsPerMinute in server/internal/auth

func TestDemoStartIsRateLimited(t *testing.T) {
	resetLimits(t)
	email := newEmail()
	register(t, email, "web")
	c := authWith(t, func(cfg *config.Config) { cfg.DemoEmail = email })
	for range demoLimit {
		if _, err := c.StartDemo(t.Context(), connect.NewRequest(&v1.StartDemoRequest{})); err != nil {
			t.Fatal(err)
		}
	}
	_, err := c.StartDemo(t.Context(), connect.NewRequest(&v1.StartDemoRequest{}))
	wantCode(t, err, connect.CodeResourceExhausted)
}
