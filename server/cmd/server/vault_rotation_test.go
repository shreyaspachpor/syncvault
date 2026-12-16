package main

import (
	"bytes"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/pkg/crypto"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// sealTo seals key to each member for the given epoch.
func sealTo(t *testing.T, key crypto.Key, epoch uint32, ms ...member) []*v1.NamespaceKey {
	t.Helper()
	var out []*v1.NamespaceKey
	for _, m := range ms {
		sealed, err := crypto.SealVaultKey(m.kp.Public, key)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, &v1.NamespaceKey{UserId: m.id, WrappedKey: sealed, Epoch: epoch})
	}
	return out
}

func rotate(t *testing.T, tok, ns string, epoch uint32, keys []*v1.NamespaceKey) error {
	t.Helper()
	_, err := keyc.RotateNamespaceKey(t.Context(), bearer(&v1.RotateNamespaceKeyRequest{NamespaceId: ns, NewEpoch: epoch, Keys: keys}, tok))
	return err
}

// keyring opens every epoch's key the server holds for m.
func keyring(t *testing.T, m member, ns string) (epoch uint32, keys map[uint32]crypto.Key) {
	t.Helper()
	res, err := keyc.GetNamespaceKey(t.Context(), bearer(&v1.GetNamespaceKeyRequest{NamespaceId: ns}, m.tok))
	if err != nil {
		t.Fatalf("GetNamespaceKey: %v", err)
	}
	keys = map[uint32]crypto.Key{}
	for _, k := range res.Msg.GetKeys() {
		key, err := crypto.OpenVaultKey(m.kp, k.GetWrappedKey())
		if err != nil {
			t.Fatalf("open epoch %d: %v", k.GetEpoch(), err)
		}
		keys[k.GetEpoch()] = key
	}
	if cur, err := crypto.OpenVaultKey(m.kp, res.Msg.GetWrappedKey()); err != nil || cur != keys[res.Msg.GetKeyEpoch()] {
		t.Fatalf("wrapped_key is not the current epoch's key: %v", err)
	}
	return res.Msg.GetKeyEpoch(), keys
}

func TestVaultKeyRotation(t *testing.T) {
	alice, bob, carol, dave, eve := setupMember(t), setupMember(t), setupMember(t), setupMember(t), setupMember(t)
	ns, key1, folder := newVault(t, alice, "Rotating")
	for _, m := range []member{bob, carol} {
		if _, err := keyc.PutNamespaceKeys(t.Context(), bearer(&v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: sealTo(t, key1, 1, m)}, alice.tok)); err != nil {
			t.Fatal(err)
		}
	}
	role := map[string]string{bob.email: "editor", carol.email: "viewer"}
	for email, r := range role {
		if _, err := shareFolder(t, alice.tok, folder.GetId(), &v1.Invite{Email: email, Role: r}); err != nil {
			t.Fatal(err)
		}
	}
	old := canaryData(11, 1<<20)
	oldFile, _ := vaultUpload(t, alice.tok, key1, ns, "old.bin", old)
	pending := vaultStart(t, alice.tok, key1, 1, ns, "pending.bin", canaryData(12, 1<<18))

	members, err := keyc.ListVaultMembers(t.Context(), bearer(&v1.ListVaultMembersRequest{NamespaceId: ns}, bob.tok))
	if err != nil || len(members.Msg.GetMembers()) != 3 || members.Msg.GetKeyEpoch() != 1 {
		t.Fatalf("members = %v, %v", members, err)
	}
	for _, m := range members.Msg.GetMembers() {
		if len(m.GetPublicKey()) != 32 {
			t.Fatalf("member %s has no public key", m.GetUserId())
		}
	}
	_, err = keyc.ListVaultMembers(t.Context(), bearer(&v1.ListVaultMembersRequest{NamespaceId: ns}, eve.tok))
	wantCode(t, err, connect.CodeNotFound)

	// Rights and the every-member rule.
	key2, _ := crypto.NewVaultKey()
	wantCode(t, rotate(t, carol.tok, ns, 2, sealTo(t, key2, 2, alice, bob, carol)), connect.CodePermissionDenied) // viewer
	wantCode(t, rotate(t, eve.tok, ns, 2, sealTo(t, key2, 2, alice, bob, carol)), connect.CodeNotFound)           // outsider
	wantCode(t, rotate(t, bob.tok, ns, 2, sealTo(t, key2, 2, alice, bob)), connect.CodeFailedPrecondition)        // carol missing
	wantCode(t, rotate(t, bob.tok, ns, 2, sealTo(t, key2, 2, alice, bob, carol, eve)), connect.CodeFailedPrecondition)
	wantCode(t, rotate(t, bob.tok, ns, 2, sealTo(t, key2, 2, alice, bob, carol)[:2]), connect.CodeFailedPrecondition)
	wantCode(t, rotate(t, bob.tok, ns, 2, []*v1.NamespaceKey{{UserId: alice.id, WrappedKey: []byte("short")}}), connect.CodeInvalidArgument)
	wantReason(t, rotate(t, bob.tok, ns, 3, sealTo(t, key2, 3, alice, bob, carol)), connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH) // skipped an epoch
	if e, _ := keyring(t, alice, ns); e != 1 {
		t.Fatalf("a refused rotation changed the epoch to %d", e)
	}

	// Remove carol, then an editor (not the owner) rotates to the remaining members.
	if _, err := sharec.RemoveMember(t.Context(), bearer(&v1.RemoveMemberRequest{NamespaceId: ns, UserId: carol.id}, alice.tok)); err != nil {
		t.Fatal(err)
	}
	if err := rotate(t, bob.tok, ns, 2, sealTo(t, key2, 2, alice, bob)); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	wantReason(t, rotate(t, alice.tok, ns, 2, sealTo(t, key2, 2, alice, bob)), connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH) // lost the race

	// The removed member has no key at any epoch.
	_, err = keyc.GetNamespaceKey(t.Context(), bearer(&v1.GetNamespaceKeyRequest{NamespaceId: ns}, carol.tok))
	wantCode(t, err, connect.CodeNotFound)
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM namespace_keys WHERE namespace_id = $1 AND user_id = $2`, ns, carol.id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("carol still has %d key rows (%v)", n, err)
	}

	// Remaining members hold both epochs: old content stays readable, new content uses the new key.
	for _, m := range []member{alice, bob} {
		e, keys := keyring(t, m, ns)
		if e != 2 || len(keys) != 2 || keys[1] != key1 || keys[2] != key2 {
			t.Fatalf("%s: epoch %d keys %d", m.email, e, len(keys))
		}
		if !bytes.Equal(vaultDownload(t, m.tok, keys[1], ns, oldFile.GetFile().GetId()), old) {
			t.Fatal("old content unreadable after rotation")
		}
	}

	// Uploads under the old epoch are refused, at start and at commit of a session begun before the rotation.
	refs, _ := vaultRefs(key1, ns, old)
	_, err = upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{NamespaceId: ns, Name: "late.bin", Size: int64(len(old)), Chunks: refs, KeyEpoch: 1}, bob.tok))
	wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH)
	_, err = upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{NamespaceId: ns, Name: "late.bin", Size: int64(len(old)), Chunks: refs, KeyEpoch: 3}, bob.tok))
	wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH)
	_, err = upc.CommitUpload(t.Context(), bearer(&v1.CommitUploadRequest{SessionId: pending}, alice.tok))
	wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH)
	// The removed member cannot upload at all.
	_, err = upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{NamespaceId: ns, Name: "x", Size: int64(len(old)), Chunks: refs, KeyEpoch: 2}, carol.tok))
	wantCode(t, err, connect.CodeNotFound)

	// New content under epoch 2 has new chunk IDs (no dedup against epoch 1) and is readable with the new key only.
	nf, sent := vaultUploadAt(t, bob.tok, key2, 2, ns, "new.bin", old)
	if sent == 0 {
		t.Fatal("same plaintext under a new epoch was deduplicated against the old key's chunks")
	}
	if !bytes.Equal(vaultDownload(t, alice.tok, key2, ns, nf.GetFile().GetId()), old) {
		t.Fatal("new content unreadable with the new key")
	}
	plan, _ := filec.GetDownloadPlan(t.Context(), bearer(&v1.GetDownloadPlanRequest{FileId: nf.GetFile().GetId()}, alice.tok))
	if _, err := crypto.DecryptChunk(key1, fetchBody(t, plan.Msg.GetChunks()[0].GetUrl()), []byte(ns)); err == nil {
		t.Fatal("the old key opened content uploaded after the rotation")
	}

	// A member added after the rotation needs the current key, and gets every epoch's key to read history.
	if _, err := keyc.PutNamespaceKeys(t.Context(), bearer(&v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: sealTo(t, key1, 1, dave)}, alice.tok)); err != nil {
		t.Fatal(err)
	}
	_, err = shareFolder(t, alice.tok, folder.GetId(), &v1.Invite{Email: dave.email, Role: "viewer"})
	wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH) // only an old epoch's key
	_, err = keyc.PutNamespaceKeys(t.Context(), bearer(&v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: sealTo(t, key2, 3, dave)}, alice.tok))
	wantCode(t, err, connect.CodeInvalidArgument) // an epoch that does not exist yet
	if _, err := keyc.PutNamespaceKeys(t.Context(), bearer(&v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: sealTo(t, key2, 2, dave)}, alice.tok)); err != nil {
		t.Fatal(err)
	}
	if _, err := shareFolder(t, alice.tok, folder.GetId(), &v1.Invite{Email: dave.email, Role: "viewer"}); err != nil {
		t.Fatal(err)
	}
	if _, keys := keyring(t, dave, ns); !bytes.Equal(vaultDownload(t, dave.tok, keys[1], ns, oldFile.GetFile().GetId()), old) {
		t.Fatal("a late member cannot read old content")
	}
}

// vaultStart opens an upload session and uploads its chunks, without committing.
func vaultStart(t *testing.T, tok string, key crypto.Key, epoch uint32, ns, name string, data []byte) string {
	t.Helper()
	refs, stored := vaultRefs(key, ns, data)
	start, err := upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{NamespaceId: ns, Name: name, Size: int64(len(data)), Chunks: refs, KeyEpoch: epoch}, tok))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	for _, m := range start.Msg.GetMissing() {
		if code := put(t, m, stored[m.GetHash()]); code != http.StatusOK {
			t.Fatalf("PUT: %d", code)
		}
	}
	return start.Msg.GetSessionId()
}

func fetchBody(t *testing.T, url string) []byte {
	t.Helper()
	res, err := http.Get(url) //nolint:noctx,gosec // test helper, presigned URL from the server under test
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return b
}

// vaultWith creates a vault owned by owner and shares it with the others as editors.
func vaultWith(t *testing.T, owner member, name string, others ...member) (ns string, key crypto.Key, folder *v1.FileInfo) {
	t.Helper()
	ns, key, folder = newVault(t, owner, name)
	for _, m := range others {
		if _, err := keyc.PutNamespaceKeys(t.Context(), bearer(&v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: sealTo(t, key, 1, m)}, owner.tok)); err != nil {
			t.Fatal(err)
		}
		if _, err := shareFolder(t, owner.tok, folder.GetId(), &v1.Invite{Email: m.email, Role: "editor"}); err != nil {
			t.Fatal(err)
		}
	}
	return ns, key, folder
}

func rotationRequired(t *testing.T, m member, ns string) bool {
	t.Helper()
	res, err := keyc.GetNamespaceKey(t.Context(), bearer(&v1.GetNamespaceKeyRequest{NamespaceId: ns}, m.tok))
	if err != nil {
		t.Fatal(err)
	}
	lm, err := keyc.ListVaultMembers(t.Context(), bearer(&v1.ListVaultMembersRequest{NamespaceId: ns}, m.tok))
	if err != nil || lm.Msg.GetRotationRequired() != res.Msg.GetRotationRequired() {
		t.Fatalf("flag differs between GetNamespaceKey and ListVaultMembers: %v", err)
	}
	return res.Msg.GetRotationRequired()
}

// TestRotationRequiredAfterDeparture: every way a member leaves a vault (removal, leaving, deleting the account)
// sets the flag, uploads are refused until a rotation, including a session begun before the departure.
func TestRotationRequiredAfterDeparture(t *testing.T) {
	alice, bob, carol, dave := setupMember(t), setupMember(t), setupMember(t), setupMember(t)
	ns, key1, _ := vaultWith(t, alice, "Departures", bob, carol, dave)
	if rotationRequired(t, alice, ns) {
		t.Fatal("a fresh vault owes a rotation")
	}
	data := canaryData(21, 1<<17)
	pending := vaultStart(t, alice.tok, key1, 1, ns, "pending.bin", data)

	refused := func(epoch uint32, key crypto.Key, tok string) {
		t.Helper()
		refs, _ := vaultRefs(key, ns, data)
		_, err := upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{NamespaceId: ns, Name: "n.bin", Size: int64(len(data)), Chunks: refs, KeyEpoch: epoch}, tok))
		wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_ROTATION_REQUIRED)
	}

	// 1. The owner removes bob.
	if _, err := sharec.RemoveMember(t.Context(), bearer(&v1.RemoveMemberRequest{NamespaceId: ns, UserId: bob.id}, alice.tok)); err != nil {
		t.Fatal(err)
	}
	if !rotationRequired(t, alice, ns) {
		t.Fatal("removal did not set the flag")
	}
	refused(1, key1, alice.tok)
	refused(1, key1, carol.tok)
	_, err := upc.CommitUpload(t.Context(), bearer(&v1.CommitUploadRequest{SessionId: pending}, alice.tok)) // begun before the removal
	wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_ROTATION_REQUIRED)
	key2, _ := crypto.NewVaultKey()
	if err := rotate(t, carol.tok, ns, 2, sealTo(t, key2, 2, alice, carol, dave)); err != nil { // an editor rotates
		t.Fatal(err)
	}
	if rotationRequired(t, alice, ns) {
		t.Fatal("rotation did not clear the flag")
	}
	vaultUploadAt(t, alice.tok, key2, 2, ns, "after-removal.bin", data)

	// 2. A member leaves on their own.
	if _, err := sharec.LeaveShare(t.Context(), bearer(&v1.LeaveShareRequest{NamespaceId: ns}, carol.tok)); err != nil {
		t.Fatal(err)
	}
	if !rotationRequired(t, alice, ns) {
		t.Fatal("leaving did not set the flag")
	}
	refused(2, key2, alice.tok)
	key3, _ := crypto.NewVaultKey()
	if err := rotate(t, alice.tok, ns, 3, sealTo(t, key3, 3, alice, dave)); err != nil {
		t.Fatal(err)
	}
	vaultUploadAt(t, dave.tok, key3, 3, ns, "after-leave.bin", data)

	// 3. A member deletes their account.
	if _, err := acctc.DeleteAccount(t.Context(), bearer(&v1.DeleteAccountRequest{Password: "correct horse"}, dave.tok)); err != nil {
		t.Fatal(err)
	}
	if !rotationRequired(t, alice, ns) {
		t.Fatal("account deletion did not set the flag")
	}
	refused(3, key3, alice.tok)
	key4, _ := crypto.NewVaultKey()
	if err := rotate(t, alice.tok, ns, 4, sealTo(t, key4, 4, alice)); err != nil {
		t.Fatal(err)
	}
	vaultUploadAt(t, alice.tok, key4, 4, ns, "last.bin", data)
}

// lockEpoch holds the namespace row exclusively, so the calls started meanwhile queue up behind it in order.
func lockEpoch(t *testing.T, ns string) func() {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM namespaces WHERE id = $1::uuid FOR UPDATE`, ns); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// TestInviteRacesRotation interleaves an invite and a rotation on one vault in both orders; whichever commits
// first, no member ends up without the current key.
func TestInviteRacesRotation(t *testing.T) {
	alice, bob, eve, frank := setupMember(t), setupMember(t), setupMember(t), setupMember(t)

	// Invite first: the rotation then finds a member it has no key for, fails, and succeeds on a retry.
	ns, key1, folder := vaultWith(t, alice, "Race A", bob)
	if _, err := keyc.PutNamespaceKeys(t.Context(), bearer(&v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: sealTo(t, key1, 1, eve)}, alice.tok)); err != nil {
		t.Fatal(err)
	}
	key2, _ := crypto.NewVaultKey()
	release := lockEpoch(t, ns)
	var wg sync.WaitGroup
	var shareErr, rotErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, shareErr = shareFolder(t, alice.tok, folder.GetId(), &v1.Invite{Email: eve.email, Role: "editor"})
	}()
	time.Sleep(700 * time.Millisecond)
	wg.Add(1)
	go func() {
		defer wg.Done()
		rotErr = rotate(t, bob.tok, ns, 2, sealTo(t, key2, 2, alice, bob))
	}()
	time.Sleep(700 * time.Millisecond)
	release()
	wg.Wait()
	if shareErr != nil {
		t.Fatalf("invite: %v", shareErr)
	}
	wantCode(t, rotErr, connect.CodeFailedPrecondition) // eve joined first and has no epoch-2 key in this rotation
	if e, _ := keyring(t, alice, ns); e != 1 {
		t.Fatalf("the failed rotation left epoch %d", e)
	}
	if err := rotate(t, bob.tok, ns, 2, sealTo(t, key2, 2, alice, bob, eve)); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if _, keys := keyring(t, eve, ns); keys[2] != key2 || keys[1] != key1 {
		t.Fatal("the invitee lacks a key")
	}

	// Rotation first: the invite is refused as stale until the invitee has the new key too.
	ns, key1, folder = vaultWith(t, alice, "Race B", bob)
	if _, err := keyc.PutNamespaceKeys(t.Context(), bearer(&v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: sealTo(t, key1, 1, frank)}, alice.tok)); err != nil {
		t.Fatal(err)
	}
	key2, _ = crypto.NewVaultKey()
	release = lockEpoch(t, ns)
	wg.Add(1)
	go func() {
		defer wg.Done()
		rotErr = rotate(t, bob.tok, ns, 2, sealTo(t, key2, 2, alice, bob))
	}()
	time.Sleep(700 * time.Millisecond)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, shareErr = shareFolder(t, alice.tok, folder.GetId(), &v1.Invite{Email: frank.email, Role: "editor"})
	}()
	time.Sleep(700 * time.Millisecond)
	release()
	wg.Wait()
	if rotErr != nil {
		t.Fatalf("rotation: %v", rotErr)
	}
	wantReason(t, shareErr, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH)
	if _, err := keyc.PutNamespaceKeys(t.Context(), bearer(&v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: sealTo(t, key2, 2, frank)}, alice.tok)); err != nil {
		t.Fatal(err)
	}
	if _, err := shareFolder(t, alice.tok, folder.GetId(), &v1.Invite{Email: frank.email, Role: "editor"}); err != nil {
		t.Fatalf("invite after sealing the new key: %v", err)
	}
	if e, keys := keyring(t, frank, ns); e != 2 || len(keys) != 2 {
		t.Fatalf("frank holds epoch %d, %d keys", e, len(keys))
	}
}
