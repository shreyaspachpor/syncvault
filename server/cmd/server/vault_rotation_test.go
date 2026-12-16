package main

import (
	"bytes"
	"io"
	"net/http"
	"testing"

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
	wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_KEYS_NOT_SET_UP)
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
