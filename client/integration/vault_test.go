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

// TestVaultKeyRotationOnDesktop: two desktops keep syncing a vault while a member is removed and the key is
// rotated; a member added afterwards reads both epochs; the removed member's old key opens only old content.
func TestVaultKeyRotationOnDesktop(t *testing.T) {
	ctx := t.Context()
	alice, bob, carol, dave := newUser(t, "Alice"), newUser(t, "Bob"), newUser(t, "Carol"), newUser(t, "Dave")
	mgrs := map[*user]*vault.Manager{}
	for _, u := range []*user{alice, bob, carol, dave} {
		mgrs[u] = u.manager()
		u.vaults = mgrs[u]
		if _, err := mgrs[u].Setup(ctx, "correct horse battery"); err != nil {
			t.Fatal(err)
		}
	}
	am := mgrs[alice]
	ns, _, err := am.CreateVault(ctx, "Rotating")
	if err != nil {
		t.Fatal(err)
	}
	vc := api.New(serverURL, staticToken(alice.token))
	alice.run(t)
	waitFor(t, 30*time.Second, "alice's vault folder", func() bool {
		st, err := os.Stat(alice.path("Rotating"))
		return err == nil && st.IsDir()
	})
	var mount string
	list, _ := vc.ListSharedWithMe(ctx)
	for _, f := range list {
		if f.GetNamespaceId() == ns {
			mount = f.GetMountId()
		}
	}
	share := func(u *user) {
		t.Helper()
		if err := am.GrantAccess(ctx, ns, u.email); err != nil {
			t.Fatal(err)
		}
		if err := vc.ShareFolder(ctx, mount, &v1.Invite{Email: u.email, Role: "editor"}); err != nil {
			t.Fatal(err)
		}
	}
	share(bob)
	share(carol)
	bob.run(t)
	carol.run(t)
	old := bytes.Repeat([]byte("epoch one content "), 50_000)
	if err := os.WriteFile(alice.path("Rotating/old.bin"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, u := range []*user{bob, carol} {
		waitFor(t, 60*time.Second, "old file reaches "+u.email, fileIs(u.path("Rotating/old.bin"), old))
	}
	carolOld, err := mgrs[carol].VaultKeys(ctx, ns) // carol's epoch-1 key, which removal cannot take back
	if err != nil || carolOld.Epoch != 1 {
		t.Fatalf("carol's keys: %+v %v", carolOld, err)
	}

	// Remove carol and rotate while bob and alice keep editing.
	write(t, bob.path("Rotating/during.txt"), "bob writes around the rotation")
	if err := am.RemoveMember(ctx, ns, carol.email); err != nil {
		t.Fatal(err)
	}
	if set, err := am.VaultKeys(ctx, ns); err != nil || set.Epoch != 2 || len(set.Keys) != 2 {
		t.Fatalf("after removal: %+v %v", set, err)
	}
	fresh := bytes.Repeat([]byte("epoch two content "), 50_000)
	if err := os.WriteFile(alice.path("Rotating/new.bin"), fresh, 0o600); err != nil {
		t.Fatal(err)
	}
	write(t, bob.path("Rotating/bobs.txt"), "bob after the rotation")
	waitFor(t, 90*time.Second, "bob gets alice's new file", fileIs(bob.path("Rotating/new.bin"), fresh))
	waitFor(t, 60*time.Second, "alice gets bob's new file", fileIs(alice.path("Rotating/bobs.txt"), []byte("bob after the rotation")))
	waitFor(t, 60*time.Second, "alice gets bob's file written around the rotation", fileIs(alice.path("Rotating/during.txt"), []byte("bob writes around the rotation")))

	// The removed member has no access to the new key, and the old key opens nothing uploaded since.
	if _, err := mgrs[carol].VaultKeys(ctx, ns); err == nil {
		t.Fatal("carol can still fetch vault keys")
	}
	es, err := vc.Namespace(ns).ListFolder(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	opened := map[string]bool{}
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
			_, err = crypto.DecryptChunk(carolOld.Keys[1], body, []byte(ns))
			opened[e.GetName()] = opened[e.GetName()] || err == nil
		}
	}
	if !opened["old.bin"] {
		t.Fatal("the epoch-1 key should still open epoch-1 content (rotation is lazy)")
	}
	if opened["new.bin"] || opened["bobs.txt"] {
		t.Fatalf("the removed member's key opened content uploaded after the rotation: %v", opened)
	}

	// A member added after the rotation reads both epochs.
	share(dave)
	dave.run(t)
	waitFor(t, 90*time.Second, "dave reads the epoch-1 file", fileIs(dave.path("Rotating/old.bin"), old))
	waitFor(t, 90*time.Second, "dave reads the epoch-2 file", fileIs(dave.path("Rotating/new.bin"), fresh))

	// On-demand rotation by an editor (bob), with everyone online: all keep syncing.
	if err := mgrs[bob].Rotate(ctx, ns); err != nil {
		t.Fatalf("editor rotate: %v", err)
	}
	write(t, dave.path("Rotating/after3.txt"), "dave under epoch three")
	waitFor(t, 90*time.Second, "alice gets dave's file", fileIs(alice.path("Rotating/after3.txt"), []byte("dave under epoch three")))
	waitFor(t, 90*time.Second, "bob gets dave's file", fileIs(bob.path("Rotating/after3.txt"), []byte("dave under epoch three")))
}

// TestVaultAutoRotatesAfterLeave: a member leaves while two desktops sync; the server refuses uploads until the
// key is rotated, an editor's engine rotates by itself on the refusal, and the leaver's key opens nothing new.
func TestVaultAutoRotatesAfterLeave(t *testing.T) {
	ctx := t.Context()
	alice, bob, carol := newUser(t, "Alice"), newUser(t, "Bob"), newUser(t, "Carol")
	mgrs := map[*user]*vault.Manager{}
	for _, u := range []*user{alice, bob, carol} {
		mgrs[u] = u.manager()
		u.vaults = mgrs[u]
		if _, err := mgrs[u].Setup(ctx, "correct horse battery"); err != nil {
			t.Fatal(err)
		}
	}
	ns, _, err := mgrs[alice].CreateVault(ctx, "Leaving")
	if err != nil {
		t.Fatal(err)
	}
	vc := api.New(serverURL, staticToken(alice.token))
	alice.run(t)
	waitFor(t, 30*time.Second, "alice's vault folder", func() bool {
		st, err := os.Stat(alice.path("Leaving"))
		return err == nil && st.IsDir()
	})
	var mount string
	list, _ := vc.ListSharedWithMe(ctx)
	for _, f := range list {
		if f.GetNamespaceId() == ns {
			mount = f.GetMountId()
		}
	}
	for _, u := range []*user{bob, carol} {
		if err := mgrs[alice].GrantAccess(ctx, ns, u.email); err != nil {
			t.Fatal(err)
		}
		if err := vc.ShareFolder(ctx, mount, &v1.Invite{Email: u.email, Role: "editor"}); err != nil {
			t.Fatal(err)
		}
	}
	bob.run(t)
	carol.run(t)
	old := bytes.Repeat([]byte("before the departure "), 40_000)
	if err := os.WriteFile(alice.path("Leaving/old.bin"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 60*time.Second, "bob gets the old file", fileIs(bob.path("Leaving/old.bin"), old))
	waitFor(t, 60*time.Second, "carol gets the old file", fileIs(carol.path("Leaving/old.bin"), old))
	carolKeys, err := mgrs[carol].VaultKeys(ctx, ns)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := carol.shares.LeaveShare(ctx, connect.NewRequest(&v1.LeaveShareRequest{NamespaceId: ns})); err != nil {
		t.Fatal(err)
	}
	if set, err := mgrs[alice].VaultKeys(ctx, ns); err != nil || !set.RotationRequired || set.Epoch != 1 {
		t.Fatalf("after leaving: %+v %v", set, err)
	}

	// Bob's next upload hits the refusal; his engine rotates and goes on, and alice's engine follows.
	fresh := bytes.Repeat([]byte("after the departure "), 40_000)
	if err := os.WriteFile(bob.path("Leaving/new.bin"), fresh, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 90*time.Second, "alice gets bob's new file", fileIs(alice.path("Leaving/new.bin"), fresh))
	set, err := mgrs[alice].VaultKeys(ctx, ns)
	if err != nil || set.RotationRequired || set.Epoch != 2 {
		t.Fatalf("after the automatic rotation: %+v %v", set, err)
	}
	if err := os.WriteFile(alice.path("Leaving/more.txt"), []byte("alice keeps going"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 60*time.Second, "bob gets alice's file", fileIs(bob.path("Leaving/more.txt"), []byte("alice keeps going")))

	// The leaver's key (epoch 1) opens the old file's chunks and nothing uploaded since.
	es, err := vc.Namespace(ns).ListFolder(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	opened := map[string]bool{}
	for _, e := range es {
		if e.GetIsDir() {
			continue
		}
		plan, err := vc.GetDownloadPlan(ctx, e.GetId())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range plan.GetChunks() {
			res, err := http.Get(c.GetUrl()) //nolint:noctx,gosec // test helper, presigned URL from the server under test
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			_, err = crypto.DecryptChunk(carolKeys.Keys[1], body, []byte(ns))
			opened[e.GetName()] = opened[e.GetName()] || err == nil
		}
	}
	if !opened["old.bin"] || opened["new.bin"] || opened["more.txt"] {
		t.Fatalf("what the leaver's key opens: %v", opened)
	}
}
