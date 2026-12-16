package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/shreyaspachpor/syncvault/pkg/chunker"
	"github.com/shreyaspachpor/syncvault/pkg/crypto"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// canary is plaintext that must never appear in the database or the bucket for a vault.
const canary = "SYNCVAULT-E2EE-CANARY-7f3a9c41-do-not-leak"

var testKDF = crypto.KDFParams{Time: 1, MemoryKiB: 64}

type member struct {
	acct
	pass     string
	kp       crypto.KeyPair
	recovery string
}

func setupMember(t *testing.T) member {
	t.Helper()
	m := member{acct: newAccount(t), pass: "correct horse battery staple"}
	var err error
	if m.kp, err = crypto.GenerateKeyPair(); err != nil {
		t.Fatal(err)
	}
	salt, _ := crypto.NewSalt()
	wk, err := crypto.DeriveKey([]byte(m.pass), salt, testKDF)
	if err != nil {
		t.Fatal(err)
	}
	rk, printed, err := crypto.NewRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	m.recovery = printed
	enc, _ := crypto.WrapPrivateKey(wk, m.kp.Private)
	rec, _ := crypto.WrapPrivateKey(rk, m.kp.Private)
	params, _ := json.Marshal(testKDF)
	_, err = keyc.SetupKeys(t.Context(), bearer(&v1.SetupKeysRequest{PublicKey: m.kp.Public[:], EncryptedPrivateKey: enc,
		KdfSalt: salt, KdfParams: string(params), RecoveryEncryptedPrivateKey: rec}, m.tok))
	if err != nil {
		t.Fatalf("setup keys: %v", err)
	}
	return m
}

func newVault(t *testing.T, m member, name string) (ns string, key crypto.Key, folder *v1.FileInfo) {
	t.Helper()
	key, _ = crypto.NewVaultKey()
	sealed, _ := crypto.SealVaultKey(m.kp.Public, key)
	res, err := keyc.CreateVault(t.Context(), bearer(&v1.CreateVaultRequest{Name: name, WrappedKey: sealed}, m.tok))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	return res.Msg.GetNamespaceId(), key, res.Msg.GetFolder()
}

// vaultRefs chunks and encrypts data the way a vault client does.
func vaultRefs(key crypto.Key, ns string, data []byte) ([]*v1.ChunkRef, map[string][]byte) {
	var refs []*v1.ChunkRef
	stored := map[string][]byte{}
	for _, c := range chunker.Split(data) {
		plain := data[c.Offset : c.Offset+int64(c.Length)]
		id := crypto.ChunkID(key, plain).String()
		body := crypto.SealChunk(key, plain, []byte(ns))
		sum := sha256.Sum256(body)
		refs = append(refs, &v1.ChunkRef{Hash: id, Size: int64(c.Length), Encoding: "raw", StoredSize: int64(len(body)),
			ChecksumSha256: base64.StdEncoding.EncodeToString(sum[:])})
		stored[id] = body
	}
	return refs, stored
}

func vaultUpload(t *testing.T, tok string, key crypto.Key, ns, name string, data []byte) (*v1.CommitUploadResponse, int) {
	t.Helper()
	return vaultUploadAt(t, tok, key, 1, ns, name, data)
}

func vaultUploadAt(t *testing.T, tok string, key crypto.Key, epoch uint32, ns, name string, data []byte) (*v1.CommitUploadResponse, int) {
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
	res, err := upc.CommitUpload(t.Context(), bearer(&v1.CommitUploadRequest{SessionId: start.Msg.GetSessionId()}, tok))
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	return res.Msg, len(start.Msg.GetMissing())
}

func vaultDownload(t *testing.T, tok string, key crypto.Key, ns, fileID string) []byte {
	t.Helper()
	plan, err := filec.GetDownloadPlan(t.Context(), bearer(&v1.GetDownloadPlanRequest{FileId: fileID}, tok))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	var out []byte
	for _, c := range plan.Msg.GetChunks() {
		res, err := http.Get(c.GetUrl()) //nolint:noctx // test helper
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		plain, err := crypto.DecryptChunk(key, body, []byte(ns))
		if err != nil {
			t.Fatalf("decrypt chunk: %v", err)
		}
		if crypto.ChunkID(key, plain).String() != c.GetHash() {
			t.Fatal("chunk failed its keyed-ID check")
		}
		out = append(out, plain...)
	}
	return out
}

func canaryData(seed uint64, n int) []byte {
	r := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // reproducible test data, not a secret
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32()) //nolint:gosec // truncation to a byte is intended
	}
	return append([]byte(canary), b...)
}

func TestKeySetupAndRecovery(t *testing.T) {
	m := setupMember(t)
	got, err := keyc.GetMyKeys(t.Context(), bearer(&v1.GetMyKeysRequest{}, m.tok))
	if err != nil {
		t.Fatal(err)
	}
	var p crypto.KDFParams
	if err := json.Unmarshal([]byte(got.Msg.GetKdfParams()), &p); err != nil {
		t.Fatal(err)
	}
	wk, _ := crypto.DeriveKey([]byte(m.pass), got.Msg.GetKdfSalt(), p)
	if priv, err := crypto.UnwrapPrivateKey(wk, got.Msg.GetEncryptedPrivateKey()); err != nil || priv != m.kp.Private {
		t.Fatalf("passphrase unlock: %v", err)
	}
	rk, err := crypto.ParseRecoveryKey(strings.ToLower(m.recovery))
	if err != nil {
		t.Fatal(err)
	}
	if priv, err := crypto.UnwrapPrivateKey(rk, got.Msg.GetRecoveryEncryptedPrivateKey()); err != nil || priv != m.kp.Private {
		t.Fatalf("recovery unlock: %v", err)
	}
	wrong, _ := crypto.DeriveKey([]byte("wrong"), got.Msg.GetKdfSalt(), p)
	if _, err := crypto.UnwrapPrivateKey(wrong, got.Msg.GetEncryptedPrivateKey()); err == nil {
		t.Fatal("the wrong passphrase unlocked the key")
	}

	_, err = keyc.SetupKeys(t.Context(), bearer(&v1.SetupKeysRequest{PublicKey: m.kp.Public[:], EncryptedPrivateKey: got.Msg.GetEncryptedPrivateKey(),
		KdfSalt: got.Msg.GetKdfSalt(), KdfParams: got.Msg.GetKdfParams(), RecoveryEncryptedPrivateKey: got.Msg.GetRecoveryEncryptedPrivateKey()}, m.tok))
	wantCode(t, err, connect.CodeAlreadyExists)

	// After a recovery the user picks a new passphrase.
	salt, _ := crypto.NewSalt()
	nk, _ := crypto.DeriveKey([]byte("a new passphrase"), salt, testKDF)
	enc, _ := crypto.WrapPrivateKey(nk, m.kp.Private)
	params, _ := json.Marshal(testKDF)
	if _, err := keyc.ChangePassphrase(t.Context(), bearer(&v1.ChangePassphraseRequest{EncryptedPrivateKey: enc, KdfSalt: salt, KdfParams: string(params)}, m.tok)); err != nil {
		t.Fatal(err)
	}
	if got, _ = keyc.GetMyKeys(t.Context(), bearer(&v1.GetMyKeysRequest{}, m.tok)); !bytes.Equal(got.Msg.GetKdfSalt(), salt) {
		t.Fatal("passphrase wrapping not replaced")
	}

	// Malformed input is refused, and a user without keys has none to fetch.
	_, err = keyc.SetupKeys(t.Context(), bearer(&v1.SetupKeysRequest{PublicKey: []byte("short")}, newAccount(t).tok))
	wantCode(t, err, connect.CodeInvalidArgument)
	_, err = keyc.GetMyKeys(t.Context(), bearer(&v1.GetMyKeysRequest{}, newAccount(t).tok))
	wantCode(t, err, connect.CodeNotFound)
	other := newAccount(t)
	_, err = keyc.GetPublicKey(t.Context(), bearer(&v1.GetPublicKeyRequest{Email: other.email}, m.tok))
	wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_KEYS_NOT_SET_UP)
	pk, err := keyc.GetPublicKey(t.Context(), bearer(&v1.GetPublicKeyRequest{Email: strings.ToUpper(m.email)}, other.tok))
	if err != nil || !bytes.Equal(pk.Msg.GetPublicKey(), m.kp.Public[:]) {
		t.Fatalf("GetPublicKey: %v", err)
	}
}

func TestVaultUploadDedupSharingAndGuards(t *testing.T) {
	alice, bob, carol := setupMember(t), setupMember(t), setupMember(t)
	noKeys := newAccount(t)
	ns, key, folder := newVault(t, alice, "Secrets")
	if !folder.GetIsDir() || folder.GetMountNamespaceId() != ns {
		t.Fatalf("mount folder = %v", folder)
	}
	if list := sharedWithMe(t, alice.tok); len(list) != 1 || !list[0].GetEncrypted() || list[0].GetRole() != "owner" {
		t.Fatalf("shared with me = %v", list)
	}
	if _, err := mkdir(t, alice.tok, "", "Secrets"); err == nil {
		t.Fatal("a second folder took the vault's name")
	}

	// The creator opens the key from the server's copy.
	nk, err := keyc.GetNamespaceKey(t.Context(), bearer(&v1.GetNamespaceKeyRequest{NamespaceId: ns}, alice.tok))
	if err != nil || !nk.Msg.GetEncrypted() {
		t.Fatalf("GetNamespaceKey: %v", err)
	}
	if got, err := crypto.OpenVaultKey(alice.kp, nk.Msg.GetWrappedKey()); err != nil || got != key {
		t.Fatalf("open vault key: %v", err)
	}
	if plain, err := keyc.GetNamespaceKey(t.Context(), bearer(&v1.GetNamespaceKeyRequest{}, alice.tok)); err != nil || plain.Msg.GetEncrypted() {
		t.Fatalf("root namespace is not a vault: %v", err)
	}
	_, err = keyc.GetNamespaceKey(t.Context(), bearer(&v1.GetNamespaceKeyRequest{NamespaceId: ns}, carol.tok))
	wantCode(t, err, connect.CodeNotFound)

	// Encrypted upload, download and dedup inside the vault.
	data := canaryData(1, 3<<20)
	a, missing := vaultUpload(t, alice.tok, key, ns, "a.bin", data)
	if missing == 0 {
		t.Fatal("nothing uploaded")
	}
	if !bytes.Equal(vaultDownload(t, alice.tok, key, ns, a.GetFile().GetId()), data) {
		t.Fatal("downloaded vault file differs")
	}
	if _, missing := vaultUpload(t, alice.tok, key, ns, "copy-of-a.bin", data); missing != 0 {
		t.Fatalf("dedup inside the vault failed: %d chunks re-uploaded", missing)
	}
	// The same bytes in another vault share nothing: different keys, different IDs, a full upload.
	ns2, key2, _ := newVault(t, alice, "Other")
	if _, missing2 := vaultUpload(t, alice.tok, key2, ns2, "a.bin", data); missing2 != missing {
		t.Fatalf("a second vault uploaded %d chunks, want all %d", missing2, missing)
	}

	// Plaintext (or compressed) chunks are not accepted into a vault.
	refs, _ := chunkRefs(data)
	_, err = upc.StartUpload(t.Context(), bearer(&v1.StartUploadRequest{NamespaceId: ns, Name: "plain.bin", Size: int64(len(data)), Chunks: refs, KeyEpoch: 1}, alice.tok))
	wantCode(t, err, connect.CodeInvalidArgument)

	// No public links, no moves in or out.
	_, err = linkc.CreateLink(t.Context(), bearer(&v1.CreateLinkRequest{FileId: a.GetFile().GetId()}, alice.tok))
	wantCode(t, err, connect.CodeFailedPrecondition)
	_, err = linkc.CreateLink(t.Context(), bearer(&v1.CreateLinkRequest{FileId: folder.GetId()}, alice.tok))
	wantCode(t, err, connect.CodeFailedPrecondition)
	plainDir, _ := mkdir(t, alice.tok, "", "Plain")
	if _, err := move(t, alice.tok, a.GetFile().GetId(), plainDir.GetId()); err == nil {
		t.Fatal("moved a vault file out into plaintext storage")
	}
	loose, _ := doUpload(t, alice.tok, upload{name: "loose.txt"}, []byte("loose"))
	if _, err := move(t, alice.tok, loose.GetFile().GetId(), folder.GetId()); err == nil {
		t.Fatal("moved a plaintext file into a vault")
	}

	// Sharing: the owner seals the key to Bob first; the server refuses members it holds no key for.
	_, err = shareFolder(t, alice.tok, folder.GetId(), &v1.Invite{Email: bob.email, Role: "editor"})
	wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_KEYS_NOT_SET_UP)
	_, err = keyc.PutNamespaceKeys(t.Context(), bearer(&v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: []*v1.NamespaceKey{{UserId: noKeys.id, Epoch: 1, WrappedKey: make([]byte, 80)}}}, alice.tok))
	wantReason(t, err, connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_KEYS_NOT_SET_UP)
	sealedBob, _ := crypto.SealVaultKey(bob.kp.Public, key)
	_, err = keyc.PutNamespaceKeys(t.Context(), bearer(&v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: []*v1.NamespaceKey{{UserId: bob.id, Epoch: 1, WrappedKey: sealedBob}}}, bob.tok))
	wantCode(t, err, connect.CodeNotFound) // not a member yet; members who are not the owner get permission_denied
	if _, err := keyc.PutNamespaceKeys(t.Context(), bearer(&v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: []*v1.NamespaceKey{{UserId: bob.id, Epoch: 1, WrappedKey: sealedBob}}}, alice.tok)); err != nil {
		t.Fatal(err)
	}
	if _, err := shareFolder(t, alice.tok, folder.GetId(), &v1.Invite{Email: bob.email, Role: "editor"}); err != nil {
		t.Fatalf("share vault: %v", err)
	}
	bk, err := keyc.GetNamespaceKey(t.Context(), bearer(&v1.GetNamespaceKeyRequest{NamespaceId: ns}, bob.tok))
	if err != nil {
		t.Fatal(err)
	}
	bobKey, err := crypto.OpenVaultKey(bob.kp, bk.Msg.GetWrappedKey())
	if err != nil || bobKey != key {
		t.Fatalf("bob's vault key: %v", err)
	}
	if !bytes.Equal(vaultDownload(t, bob.tok, bobKey, ns, a.GetFile().GetId()), data) {
		t.Fatal("bob cannot read the vault")
	}
	mine := sharedWithMe(t, bob.tok)
	if len(mine) != 1 || !mine[0].GetEncrypted() || mine[0].GetRole() != "editor" {
		t.Fatalf("bob's shares = %v", mine)
	}
	if _, missing := vaultUpload(t, bob.tok, bobKey, ns, "from-bob.bin", data); missing != 0 {
		t.Fatalf("bob's upload of known content sent %d chunks", missing)
	}
	// Folders inside a vault cannot be shared on their own.
	sub, _ := mkdirIn(t, alice.tok, ns, "sub")
	_, err = shareFolder(t, alice.tok, sub.GetId(), &v1.Invite{Email: carol.email, Role: "viewer"})
	wantCode(t, err, connect.CodeFailedPrecondition)

	// Removing a member drops their key row too.
	if _, err := sharec.RemoveMember(t.Context(), bearer(&v1.RemoveMemberRequest{NamespaceId: ns, UserId: bob.id}, alice.tok)); err != nil {
		t.Fatal(err)
	}
	_, err = keyc.GetNamespaceKey(t.Context(), bearer(&v1.GetNamespaceKeyRequest{NamespaceId: ns}, bob.tok))
	wantCode(t, err, connect.CodeNotFound)
}

// TestNoPlaintextInDatabaseOrBucket uploads known plaintext to a vault (and, as a control, to a normal folder)
// and scans every table and every object for it, and for the plaintext chunk hashes.
func TestNoPlaintextInDatabaseOrBucket(t *testing.T) {
	alice := setupMember(t)
	ns, key, _ := newVault(t, alice, "Canary vault")
	secret := canaryData(7, 1<<20)
	if _, missing := vaultUpload(t, alice.tok, key, ns, "secret.txt", secret); missing == 0 {
		t.Fatal("nothing uploaded")
	}
	// A rotation changes nothing about what the server can see: the second epoch's content is ciphertext too.
	key2, _ := crypto.NewVaultKey()
	if err := rotate(t, alice.tok, ns, 2, sealTo(t, key2, 2, alice)); err != nil {
		t.Fatal(err)
	}
	if _, missing := vaultUploadAt(t, alice.tok, key2, 2, ns, "secret2.txt", secret); missing == 0 {
		t.Fatal("nothing uploaded under the new epoch")
	}
	// Control: the same bytes in a normal folder, stored raw (random tail, so zstd does not help).
	plain, _ := doUpload(t, alice.tok, upload{name: "plain.txt"}, secret)
	if plain.GetVersionNo() != 1 {
		t.Fatal("control upload failed")
	}

	var plainHashes []string
	for _, c := range chunker.Split(secret) {
		plainHashes = append(plainHashes, hashing.Sum(secret[c.Offset:c.Offset+int64(c.Length)]).String())
	}
	needles := map[string][]byte{"canary": []byte(canary), "canary hex": []byte(hex.EncodeToString([]byte(canary))),
		"canary base64": []byte(base64.StdEncoding.EncodeToString([]byte(canary)))}

	// Every table, as text (bytea renders as hex, jsonb as JSON): only the control upload may match.
	rows, err := pool.Query(t.Context(), `SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	vaultIDs := map[string]bool{}
	for _, c := range chunker.Split(secret) {
		vaultIDs[crypto.ChunkID(key, secret[c.Offset:c.Offset+int64(c.Length)]).String()] = true
		vaultIDs[crypto.ChunkID(key2, secret[c.Offset:c.Offset+int64(c.Length)]).String()] = true
	}
	var dump strings.Builder
	for _, tbl := range tables {
		rs, err := pool.Query(t.Context(), `SELECT t::text FROM `+pgIdent(tbl)+` t`)
		if err != nil {
			t.Fatal(err)
		}
		for rs.Next() {
			var row string
			_ = rs.Scan(&row)
			dump.WriteString(row + "\n")
		}
		rs.Close()
	}
	db := dump.String()
	for name, n := range needles {
		if strings.Contains(db, string(n)) {
			t.Errorf("database contains the %s", name)
		}
	}
	// Plaintext hashes belong only to the control's chunks; the vault's rows use keyed IDs.
	vaultRows := 0
	for _, line := range strings.Split(db, "\n") {
		for id := range vaultIDs {
			if strings.Contains(line, id) {
				vaultRows++
				for _, h := range plainHashes {
					if strings.Contains(line, h) {
						t.Errorf("a row mixes a vault chunk ID with a plaintext hash: %.200s", line)
					}
				}
			}
		}
	}
	if vaultRows == 0 {
		t.Error("scan is broken: no row mentions the vault's chunk IDs")
	}
	if !strings.Contains(db, plainHashes[0]) {
		t.Error("scan is broken: the control upload's plaintext hash is missing")
	}
	for _, id := range slicesKeys(vaultIDs) {
		for _, h := range plainHashes {
			if id == h {
				t.Error("a vault chunk ID equals the plaintext hash")
			}
		}
	}

	// Every object in the bucket.
	ctx := t.Context()
	var token *string
	objects, controlHit := 0, false
	for {
		page, err := testS3.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(testBucket), ContinuationToken: token})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range page.Contents {
			res, err := testS3.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(testBucket), Key: o.Key})
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			objects++
			hit := bytes.Contains(body, []byte(canary))
			inVault := strings.HasPrefix(*o.Key, ns+"/")
			switch {
			case hit && inVault:
				t.Errorf("object %s of the vault contains plaintext", *o.Key)
			case hit:
				controlHit = true
			}
			if inVault && !strings.Contains(*o.Key, "/") {
				t.Errorf("odd key %s", *o.Key)
			}
		}
		if !aws.ToBool(page.IsTruncated) {
			break
		}
		token = page.NextContinuationToken
	}
	if objects == 0 || !controlHit {
		t.Errorf("scan is broken: %d objects scanned, control found = %v", objects, controlHit)
	}
}

func pgIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func slicesKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
