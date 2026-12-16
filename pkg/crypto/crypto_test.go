package crypto

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/interop.json")

// fastKDF keeps tests quick; production uses DefaultKDFParams.
var fastKDF = KDFParams{Time: 1, MemoryKiB: 64}

func mustKey(t *testing.T, f func() (Key, error)) Key {
	t.Helper()
	k, err := f()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestChunkRoundTripAndTamper(t *testing.T) {
	key := mustKey(t, NewVaultKey)
	ad := []byte("0193f5a8-namespace")
	pt := []byte("hello vault")
	sealed, err := EncryptChunk(key, pt, ad)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecryptChunk(key, sealed, ad)
	if err != nil || !bytes.Equal(got, pt) {
		t.Fatalf("round trip: %q %v", got, err)
	}
	// Flip one bit in the nonce, the ciphertext and the tag.
	for _, i := range []int{0, 24, len(sealed) - 1} {
		bad := bytes.Clone(sealed)
		bad[i] ^= 1
		if _, err := DecryptChunk(key, bad, ad); !errors.Is(err, ErrDecrypt) {
			t.Errorf("tampered byte %d: err = %v", i, err)
		}
	}
	if _, err := DecryptChunk(key, sealed, []byte("other-namespace")); !errors.Is(err, ErrDecrypt) {
		t.Error("wrong AD accepted")
	}
	if _, err := DecryptChunk(mustKey(t, NewVaultKey), sealed, ad); !errors.Is(err, ErrDecrypt) {
		t.Error("wrong key accepted")
	}
	if _, err := DecryptChunk(key, sealed[:30], ad); !errors.Is(err, ErrDecrypt) {
		t.Error("truncated input accepted")
	}
	again, _ := EncryptChunk(key, pt, ad)
	if bytes.Equal(again[:24], sealed[:24]) {
		t.Error("nonce reused across encryptions")
	}
}

func TestPrivateKeyWrapWithPassphraseAndRecoveryKey(t *testing.T) {
	kp, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	salt, _ := NewSalt()
	pass, err := DeriveKey([]byte("correct horse"), salt, fastKDF)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := DeriveKey([]byte("correct horse"), salt, fastKDF)
	if pass != again {
		t.Fatal("KDF not deterministic")
	}
	if other, _ := DeriveKey([]byte("correct horsf"), salt, fastKDF); other == pass {
		t.Fatal("different passphrases gave the same key")
	}
	rec, printed, err := NewRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, wrapKey := range []Key{pass, rec} {
		wrapped, err := WrapPrivateKey(wrapKey, kp.Private)
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnwrapPrivateKey(wrapKey, wrapped)
		if err != nil || got != kp.Private {
			t.Fatalf("unwrap: %v", err)
		}
		// A wrapped private key must not open as a chunk (different AD).
		if _, err := DecryptChunk(wrapKey, wrapped, nil); !errors.Is(err, ErrDecrypt) {
			t.Error("wrapped key opened without its AD")
		}
	}
	parsed, err := ParseRecoveryKey(strings.ToLower(strings.ReplaceAll(printed, "-", " ")))
	if err != nil || parsed != rec {
		t.Fatalf("parse printed recovery key: %v", err)
	}
}

func TestDeriveKeyRejectsBadInput(t *testing.T) {
	if _, err := DeriveKey([]byte("p"), []byte("short"), fastKDF); err == nil {
		t.Error("short salt accepted")
	}
	if _, err := DeriveKey([]byte("p"), make([]byte, SaltSize), KDFParams{}); err == nil {
		t.Error("zero params accepted")
	}
}

func TestRecoveryKeyTypoDetected(t *testing.T) {
	_, printed, _ := NewRecoveryKey()
	// Change one character in the key body (position 0 is always data, never padding bits).
	c := printed[0]
	repl := byte('A')
	if c == 'A' {
		repl = 'B'
	}
	typo := string(repl) + printed[1:]
	if _, err := ParseRecoveryKey(typo); err == nil {
		t.Fatal("typo not detected")
	}
	for _, bad := range []string{"", "AAAA", printed + "-AAAA", "!!!!"} {
		if _, err := ParseRecoveryKey(bad); err == nil {
			t.Errorf("ParseRecoveryKey(%q) succeeded", bad)
		}
	}
}

func TestVaultKeySealing(t *testing.T) {
	alice, _ := GenerateKeyPair()
	bob, _ := GenerateKeyPair()
	vk := mustKey(t, NewVaultKey)
	sealed, err := SealVaultKey(alice.Public, vk)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := OpenVaultKey(alice, sealed); err != nil || got != vk {
		t.Fatalf("open: %v", err)
	}
	if _, err := OpenVaultKey(bob, sealed); !errors.Is(err, ErrDecrypt) {
		t.Error("other member opened the sealed key")
	}
}

func TestChunkIDIsKeyed(t *testing.T) {
	a, b := mustKey(t, NewVaultKey), mustKey(t, NewVaultKey)
	pt := []byte("same chunk")
	if first, second := ChunkID(a, pt), ChunkID(a, pt); first != second {
		t.Fatal("ChunkID not deterministic within a vault")
	}
	if ChunkID(a, pt) == ChunkID(b, pt) {
		t.Fatal("ChunkID equal across vaults")
	}
}

// hx is a []byte that marshals as hex, matching libsodium's to_hex/from_hex.
type hx []byte

func (h hx) MarshalText() ([]byte, error) { return []byte(hex.EncodeToString(h)), nil }
func (h *hx) UnmarshalText(b []byte) error {
	d, err := hex.DecodeString(string(b))
	*h = d
	return err
}

type aeadVector struct {
	Key       hx `json:"key"`
	AD        hx `json:"ad"`
	Plaintext hx `json:"plaintext"`
	Sealed    hx `json:"sealed"` // nonce(24) || ciphertext || tag
}

type boxVector struct {
	Public    hx `json:"public"`
	Private   hx `json:"private"`
	Plaintext hx `json:"plaintext"`
	Sealed    hx `json:"sealed"`
}

type vectors struct {
	KDF *struct {
		Passphrase string    `json:"passphrase"`
		Salt       hx        `json:"salt"`
		Params     KDFParams `json:"params"`
		Key        hx        `json:"key"`
	} `json:"kdf,omitempty"`
	Chunk      aeadVector `json:"chunk"`
	PrivateKey aeadVector `json:"private_key"`
	Box        boxVector  `json:"box"`
}

// goVectors builds testdata/interop.json from a fixed seed, using the unexported
// randomness-injecting helpers so the output is reproducible.
func goVectors(t *testing.T) vectors {
	t.Helper()
	r := rand.NewChaCha8([32]byte{'s', 'y', 'n', 'c', 'v', 'a', 'u', 'l', 't'})
	var v vectors
	salt := make([]byte, SaltSize)
	_, _ = r.Read(salt)
	kdfKey, err := DeriveKey([]byte("correct horse battery staple"), salt, fastKDF)
	if err != nil {
		t.Fatal(err)
	}
	v.KDF = &struct {
		Passphrase string    `json:"passphrase"`
		Salt       hx        `json:"salt"`
		Params     KDFParams `json:"params"`
		Key        hx        `json:"key"`
	}{"correct horse battery staple", salt, fastKDF, kdfKey[:]}

	var vk Key
	_, _ = r.Read(vk[:])
	ad, pt := []byte("0193f5a8-namespace-id"), []byte("a chunk of plaintext")
	sealed, err := seal(r, vk, pt, ad)
	if err != nil {
		t.Fatal(err)
	}
	v.Chunk = aeadVector{vk[:], ad, pt, sealed}

	kp, err := generateKeyPair(r)
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := seal(r, kdfKey, kp.Private[:], privateKeyAD)
	if err != nil {
		t.Fatal(err)
	}
	v.PrivateKey = aeadVector{kdfKey[:], privateKeyAD, kp.Private[:], wrapped}

	boxed, err := sealVaultKey(r, kp.Public, vk)
	if err != nil {
		t.Fatal(err)
	}
	v.Box = boxVector{kp.Public[:], kp.Private[:], vk[:], boxed}
	return v
}

func readVectors(t *testing.T, name string) vectors {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name) //nolint:gosec // fixed fixture names from this file
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func checkVectors(t *testing.T, v vectors) {
	t.Helper()
	for name, a := range map[string]aeadVector{"chunk": v.Chunk, "private_key": v.PrivateKey} {
		got, err := Decrypt(Key(a.Key), a.Sealed, a.AD)
		if err != nil || !bytes.Equal(got, a.Plaintext) {
			t.Errorf("%s: decrypt = %x, %v", name, got, err)
		}
	}
	kp := KeyPair{Public: Key(v.Box.Public), Private: Key(v.Box.Private)}
	got, err := OpenVaultKey(kp, v.Box.Sealed)
	if err != nil || !bytes.Equal(got[:], v.Box.Plaintext) {
		t.Errorf("box: open = %x, %v", got, err)
	}
}

// TestInteropVectors pins Go's output; web/src/crypto/interop.test.mjs checks libsodium reads it.
func TestInteropVectors(t *testing.T) {
	v := goVectors(t)
	if *update {
		b, _ := json.MarshalIndent(v, "", "  ")
		if err := os.WriteFile("testdata/interop.json", append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := readVectors(t, "interop.json")
	gotJSON, _ := json.Marshal(v)
	wantJSON, _ := json.Marshal(want)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatal("Go output drifted from testdata/interop.json; run with -update only if the format change is intended")
	}
	checkVectors(t, want)
}

// TestLibsodiumVectors decrypts output produced by libsodium-wrappers-sumo (UPDATE_LIBSODIUM=1 npm run test:crypto).
func TestLibsodiumVectors(t *testing.T) {
	checkVectors(t, readVectors(t, "libsodium.json"))
}

func TestSealChunkIsDeterministicAndOpens(t *testing.T) {
	vk := mustKey(t, NewVaultKey)
	ad, pt := []byte("ns-1"), []byte("deterministic chunk")
	a, b := SealChunk(vk, pt, ad), SealChunk(vk, pt, ad)
	if !bytes.Equal(a, b) {
		t.Fatal("SealChunk is not deterministic")
	}
	if len(a) != len(pt)+Overhead {
		t.Fatalf("len = %d, want %d", len(a), len(pt)+Overhead)
	}
	if got, err := DecryptChunk(vk, a, ad); err != nil || !bytes.Equal(got, pt) {
		t.Fatalf("decrypt: %q, %v", got, err)
	}
	if _, err := DecryptChunk(vk, a, []byte("ns-2")); !errors.Is(err, ErrDecrypt) {
		t.Error("opened under another namespace")
	}
	if bytes.Equal(a[:chunkNonceSize], SealChunk(vk, []byte("another"), ad)[:chunkNonceSize]) {
		t.Error("different chunks share a nonce")
	}
	if bytes.Contains(a, pt) {
		t.Error("ciphertext contains the plaintext")
	}
}

// TestChunkVector pins SealChunk and ChunkID for the browser, which must produce identical bytes
// (web/src/crypto/interop.test.mjs).
func TestChunkVector(t *testing.T) {
	var vk Key
	for i := range vk {
		vk[i] = byte(i)
	}
	ad, pt := []byte("0193f5a8-namespace-id"), []byte("a chunk of plaintext")
	got := map[string]string{
		"key": hex.EncodeToString(vk[:]), "ad": hex.EncodeToString(ad), "plaintext": hex.EncodeToString(pt),
		"id": ChunkID(vk, pt).String(), "sealed": hex.EncodeToString(SealChunk(vk, pt, ad)),
		"recovery_key": hex.EncodeToString(vk[:]), "recovery_printed": FormatRecoveryKey(vk),
	}
	b, _ := json.MarshalIndent(got, "", "  ")
	if *update {
		if err := os.WriteFile("testdata/chunk.json", append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/chunk.json")
	if err != nil || !bytes.Equal(bytes.TrimSpace(want), b) {
		t.Fatal("chunk vector drifted; run with -update only if the format change is intended")
	}
}
