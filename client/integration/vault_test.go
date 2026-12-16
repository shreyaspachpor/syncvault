package integration

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/client/internal/api"
	"github.com/shreyaspachpor/syncvault/client/internal/vault"
	"github.com/shreyaspachpor/syncvault/pkg/crypto"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

type memKey struct {
	k  crypto.Key
	ok bool
}

func (m *memKey) Load() (crypto.Key, error) {
	if !m.ok {
		return m.k, vault.ErrLocked
	}
	return m.k, nil
}
func (m *memKey) Save(k crypto.Key) error { m.k, m.ok = k, true; return nil }
func (m *memKey) Delete() error           { m.ok = false; return nil }

func (u *user) manager() *vault.Manager {
	return &vault.Manager{Server: api.New(serverURL, staticToken(u.token)), Store: &memKey{},
		KDF: crypto.KDFParams{Time: 1, MemoryKiB: 64}}
}

// TestVaultOnDesktop: two desktops sync an encrypted vault through the real server, and what the server stores
// for it is ciphertext.
func TestVaultOnDesktop(t *testing.T) {
	ctx := t.Context()
	alice, bob := newUser(t, "Alice"), newUser(t, "Bob")
	am, bm := alice.manager(), bob.manager()
	alice.vaults, bob.vaults = am, bm
	for _, m := range []*vault.Manager{am, bm} {
		recovery, err := m.Setup(ctx, "correct horse battery")
		if err != nil || recovery == "" {
			t.Fatalf("setup: %v", err)
		}
	}
	const secret = "TOP SECRET plan for the merger, desktop edition"
	ns, _, err := am.CreateVault(ctx, "Secrets")
	if err != nil {
		t.Fatal(err)
	}
	alice.run(t)
	bob.run(t)
	waitFor(t, 30*time.Second, "alice's vault folder", func() bool {
		st, err := os.Stat(alice.path("Secrets"))
		return err == nil && st.IsDir()
	})
	write(t, alice.path("Secrets/plan.txt"), secret)
	big := bytes.Repeat([]byte("0123456789abcdef"), 200_000) // several chunks, compressible on purpose: still never stored compressed
	if err := os.WriteFile(alice.path("Secrets/big.bin"), big, 0o600); err != nil {
		t.Fatal(err)
	}

	// Alice shares the vault: seal its key to Bob, then invite him.
	vc := api.New(serverURL, staticToken(alice.token))
	waitFor(t, 30*time.Second, "files in the vault on the server", func() bool {
		es, err := vc.Namespace(ns).ListFolder(ctx, "")
		return err == nil && len(es) == 2
	})
	if err := am.GrantAccess(ctx, ns, bob.email); err != nil {
		t.Fatal(err)
	}
	var mount string
	list, _ := vc.ListSharedWithMe(ctx)
	for _, f := range list {
		if f.GetNamespaceId() == ns {
			mount = f.GetMountId()
		}
	}
	if err := vc.ShareFolder(ctx, mount, &v1.Invite{Email: bob.email, Role: "editor"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 60*time.Second, "bob has the vault's files", fileIs(bob.path("Secrets/plan.txt"), []byte(secret)))
	waitFor(t, 30*time.Second, "bob has the big file", fileIs(bob.path("Secrets/big.bin"), big))

	write(t, bob.path("Secrets/reply.txt"), "reply from Bob")
	waitFor(t, 30*time.Second, "alice gets bob's file", fileIs(alice.path("Secrets/reply.txt"), []byte("reply from Bob")))

	// Whatever the server hands out for the vault's chunks is ciphertext, not the secret.
	es, err := vc.Namespace(ns).ListFolder(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if e.GetIsDir() {
			continue
		}
		plan, err := vc.GetDownloadPlan(ctx, e.GetId())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range plan.GetChunks() {
			res, err := http.Get(c.GetUrl()) //nolint:noctx // test helper
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if bytes.Contains(body, []byte("TOP SECRET")) || bytes.Contains(body, []byte("0123456789abcdef")) {
				t.Fatalf("%s: stored chunk is readable", e.GetName())
			}
			if c.GetEncoding() != "raw" {
				t.Fatalf("vault chunk stored as %q", c.GetEncoding())
			}
		}
	}
	// Bob edits while his client is off, then loses the vault. His synced copies go, his draft stays on his
	// computer, and none of it reaches his own (unencrypted) root on the server.
	bob.stop()
	write(t, bob.path("Secrets/draft.txt"), "TOP SECRET draft only on Bob's laptop")
	if _, err := alice.shares.RemoveMember(ctx, connect.NewRequest(&v1.RemoveMemberRequest{NamespaceId: ns, UserId: bob.id})); err != nil {
		t.Fatal(err)
	}
	bob.run(t)
	waitFor(t, 30*time.Second, "bob's synced vault files gone", func() bool {
		_, e1 := os.Stat(bob.path("Secrets/plan.txt"))
		_, e2 := os.Stat(bob.path("Secrets/big.bin"))
		return os.IsNotExist(e1) && os.IsNotExist(e2)
	})
	if b, err := os.ReadFile(bob.path("Secrets/draft.txt")); err != nil || !bytes.Contains(b, []byte("draft only")) {
		t.Fatalf("bob's unsynced draft: %q, %v", b, err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if names := bob.rootNames(t); len(names) != 0 {
			t.Fatalf("vault plaintext reached bob's root on the server: %q", names)
		}
	}
}
