package integration

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/client/internal/api"
	"github.com/shreyaspachpor/syncvault/client/syncengine"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
)

// user is one account on one computer, running the full Syncer (root plus shared folders).
type user struct {
	*node
	id     string
	email  string
	token  string
	s      *syncengine.Syncer
	vaults syncengine.VaultKeys // set before run to let the Syncer open vaults
	shares syncvaultv1connect.ShareServiceClient
}

func newUser(t *testing.T, name string) *user {
	t.Helper()
	authc := syncvaultv1connect.NewAuthServiceClient(http.DefaultClient, serverURL)
	email := fmt.Sprintf("it-%s-%d@example.com", strings.ToLower(name), time.Now().UnixNano())
	reg, err := authc.Register(t.Context(), connect.NewRequest(&v1.RegisterRequest{
		Email: email, Password: "correct horse battery",
		DisplayName: name, Device: &v1.DeviceInfo{Name: name, Platform: "windows", ClientVersion: "it"}}))
	if err != nil {
		t.Fatal(err)
	}
	s := reg.Msg.GetSession()
	u := &user{node: newNode(t, name, s.GetAccessToken(), s.GetDeviceId()), id: s.GetUserId(), email: email, token: s.GetAccessToken()}
	u.shares = syncvaultv1connect.NewShareServiceClient(http.DefaultClient, serverURL,
		connect.WithInterceptors(connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
			return func(ctx context.Context, r connect.AnyRequest) (connect.AnyResponse, error) {
				r.Header().Set("Authorization", "Bearer "+u.token)
				return next(ctx, r)
			}
		})))
	return u
}

func (u *user) run(t *testing.T) {
	t.Helper()
	log := slog.New(slog.NewJSONHandler(&u.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s, err := syncengine.NewSyncer(u.cfg, syncengine.Deps{API: u.api, Logger: log, Vaults: u.vaults})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	u.s, u.cancel, u.done = s, cancel, make(chan struct{})
	go func() {
		defer close(u.done)
		if err := s.Run(ctx); err != nil {
			t.Errorf("%s: run: %v", u.name, err)
		}
	}()
	t.Cleanup(func() {
		u.stop()
		if t.Failed() {
			t.Logf("%s status %+v\n%s log tail:\n%s", u.name, u.s.Status(), u.name, u.logs.tail(60))
		}
	})
}

func (u *user) stop() {
	if u.cancel != nil {
		u.cancel()
		<-u.done
		u.cancel = nil
	}
}

func (u *user) rootNames(t *testing.T) []string {
	t.Helper()
	es, err := api.New(serverURL, staticToken(u.token)).ListFolder(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.GetName())
	}
	return out
}

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSharedFolderOnDesktop(t *testing.T) {
	ctx := t.Context()
	owner, editor, viewer := newUser(t, "Owner"), newUser(t, "Editor"), newUser(t, "Viewer")
	write(t, owner.path("Team/plan.txt"), "v1 by the owner")
	write(t, owner.path("Team/docs/notes.md"), "notes")
	for _, u := range []*user{owner, editor, viewer} {
		u.run(t)
	}
	folder := ""
	waitFor(t, 30*time.Second, "Team on the server", func() bool {
		es, err := owner.api.ListFolder(ctx, "")
		for _, e := range es {
			if e.GetName() == "Team" {
				folder = e.GetId()
			}
		}
		return err == nil && folder != "" && len(owner.s.Root().Conflicts()) == 0 && owner.s.Status().Queue == 0
	})
	waitFor(t, 30*time.Second, "owner idle", func() bool { return owner.s.Status().State == "synced" })

	res, err := owner.shares.ShareFolder(ctx, connect.NewRequest(&v1.ShareFolderRequest{FolderId: folder, Invites: []*v1.Invite{
		{Email: editor.email, Role: "editor"}, {Email: viewer.email, Role: "viewer"}}}))
	if err != nil {
		t.Fatal(err)
	}
	ns := res.Msg.GetNamespaceId()

	t.Run("members get the shared folder; the owner keeps theirs without copies", func(t *testing.T) {
		for _, u := range []*user{editor, viewer} {
			waitFor(t, 30*time.Second, u.name+" has Team", fileIs(u.path("Team/docs/notes.md"), []byte("notes")))
			waitFor(t, 10*time.Second, u.name+" has plan", fileIs(u.path("Team/plan.txt"), []byte("v1 by the owner")))
		}
		waitFor(t, 20*time.Second, "owner idle", func() bool { return owner.s.Status().State == "synced" })
		want := []string{"Team/", "Team/docs/", "Team/docs/notes.md=notes", "Team/plan.txt=v1 by the owner"}
		if got := owner.tree(); !slices.Equal(got, want) {
			t.Fatalf("owner tree after sharing = %q, want %q", got, want)
		}
		if names := owner.rootNames(t); !slices.Equal(names, []string{"Team"}) {
			t.Fatalf("owner's root on the server = %q", names)
		}
	})

	t.Run("editor and owner edits reach everyone", func(t *testing.T) {
		write(t, editor.path("Team/plan.txt"), "v2 by the editor")
		for _, u := range []*user{owner, viewer} {
			waitFor(t, 20*time.Second, u.name+" sees the edit", fileIs(u.path("Team/plan.txt"), []byte("v2 by the editor")))
		}
		write(t, owner.path("Team/docs/new.txt"), "added by the owner")
		for _, u := range []*user{editor, viewer} {
			waitFor(t, 20*time.Second, u.name+" sees the new file", fileIs(u.path("Team/docs/new.txt"), []byte("added by the owner")))
		}
	})

	t.Run("view-only folder is read-only on disk and local edits are not uploaded", func(t *testing.T) {
		p := viewer.path("Team/plan.txt")
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm()&0o200 != 0 {
			t.Fatalf("viewer's file mode %v is writable", st.Mode())
		}
		if err := os.Chmod(p, 0o600); err != nil {
			t.Fatal(err)
		}
		write(t, p, "the viewer tried to edit")
		waitFor(t, 20*time.Second, "server version restored for the viewer", fileIs(p, []byte("v2 by the editor")))
		waitFor(t, 10*time.Second, "viewer's edit kept as a conflicted copy", func() bool {
			des, _ := os.ReadDir(viewer.path("Team"))
			return slices.ContainsFunc(des, func(d os.DirEntry) bool { return strings.Contains(d.Name(), "conflicted copy") })
		})
		time.Sleep(2 * time.Second)
		if !fileIs(owner.path("Team/plan.txt"), []byte("v2 by the editor"))() {
			t.Fatal("the viewer's edit reached the owner")
		}
		if des, _ := os.ReadDir(owner.path("Team")); slices.ContainsFunc(des, func(d os.DirEntry) bool { return strings.Contains(d.Name(), "conflicted") }) {
			t.Fatal("the viewer's conflicted copy was uploaded")
		}
	})

	t.Run("renaming the mount locally renames it for that user only", func(t *testing.T) {
		// In two steps, as a slow rename or a move through another folder looks: the engine sees "Team" missing
		// before "Our team" exists, and must not re-create "Team" meanwhile (which made the rename a copy).
		aside := filepath.Join(filepath.Dir(editor.root), "team-aside")
		if err := os.Rename(editor.path("Team"), aside); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
		if err := os.Rename(aside, editor.path("Our team")); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 20*time.Second, "editor's mount renamed on the server", func() bool {
			return slices.Equal(editor.rootNames(t), []string{"Our team"})
		})
		write(t, owner.path("Team/after-rename.txt"), "still shared")
		waitFor(t, 20*time.Second, "editor still syncs the share", fileIs(editor.path("Our team/after-rename.txt"), []byte("still shared")))
		if names := owner.rootNames(t); !slices.Equal(names, []string{"Team"}) {
			t.Fatalf("owner's root changed: %q", names)
		}
	})

	t.Run("deleting the mount locally fetches it again and deletes nothing for others", func(t *testing.T) {
		if err := os.RemoveAll(editor.path("Our team")); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 20*time.Second, "editor's share fetched again", fileIs(editor.path("Our team/after-rename.txt"), []byte("still shared")))
		if !fileIs(owner.path("Team/after-rename.txt"), []byte("still shared"))() {
			t.Fatal("the editor's local delete reached the owner")
		}
		if names := editor.rootNames(t); !slices.Equal(names, []string{"Our team"}) {
			t.Fatalf("editor's root changed: %q", names)
		}
	})

	t.Run("removed member loses the synced files and keeps unsynced edits", func(t *testing.T) {
		if _, err := owner.shares.RemoveMember(ctx, connect.NewRequest(&v1.RemoveMemberRequest{NamespaceId: ns, UserId: viewer.id})); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 30*time.Second, "viewer's synced files gone", func() bool {
			_, e1 := os.Stat(viewer.path("Team/plan.txt"))
			_, e2 := os.Stat(viewer.path("Team/docs"))
			return os.IsNotExist(e1) && os.IsNotExist(e2)
		})
		waitFor(t, 30*time.Second, "the viewer's own copy uploaded to their root", func() bool {
			es, err := viewer.api.ListFolder(ctx, "")
			return err == nil && len(es) == 1 && es[0].GetName() == "Team" && es[0].GetMountNamespaceId() == ""
		})
	})
}
