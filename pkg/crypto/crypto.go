// Package crypto holds the end-to-end encryption primitives for vaults (encrypted namespaces).
//
// Every format matches libsodium so the web app (libsodium-wrappers-sumo) interoperates:
//   - DeriveKey     == crypto_pwhash, ALG_ARGON2ID13 (parallelism 1)
//   - Seal/Open     == crypto_box_seal / crypto_box_seal_open
//   - Encrypt/...   == crypto_aead_xchacha20poly1305_ietf_*, wire format nonce(24) || ciphertext || tag(16)
package crypto

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/nacl/box"

	"github.com/shreyaspachpor/syncvault/pkg/hashing"
)

// Key is a 256-bit symmetric key or an X25519 key.
type Key [32]byte

// KeyPair is a user's X25519 key pair.
type KeyPair struct {
	Public  Key
	Private Key
}

// KDFParams are the Argon2id costs, stored as JSON in user_keys.kdf_params.
type KDFParams struct {
	Time      uint32 `json:"t"`
	MemoryKiB uint32 `json:"m_kib"`
}

// DefaultKDFParams is 64 MiB with 3 passes. libsodium's MODERATE (256 MiB) is too heavy for
// phone browsers running WASM; 64 MiB/t=3 stays above OWASP's Argon2id minimum.
var DefaultKDFParams = KDFParams{Time: 3, MemoryKiB: 64 * 1024}

// SaltSize is crypto_pwhash_SALTBYTES.
const SaltSize = 16

// ErrDecrypt is returned for any authentication failure: wrong key, tampering, wrong AD or bad length.
var ErrDecrypt = errors.New("crypto: decryption failed")

// privateKeyAD binds wrapped private keys to their purpose, so a chunk ciphertext can't be swapped in.
var privateKeyAD = []byte("syncvault/v1/private-key")

// NewSalt returns a random KDF salt.
func NewSalt() ([]byte, error) {
	s := make([]byte, SaltSize)
	_, err := io.ReadFull(rand.Reader, s)
	return s, err
}

// DeriveKey turns a passphrase into the key that wraps the user's private key.
func DeriveKey(passphrase, salt []byte, p KDFParams) (Key, error) {
	var k Key
	if len(salt) != SaltSize {
		return k, fmt.Errorf("crypto: salt must be %d bytes", SaltSize)
	}
	if p.Time < 1 || p.MemoryKiB < 8 { // libsodium's argon2id minimums
		return k, fmt.Errorf("crypto: KDF params below minimum: %+v", p)
	}
	copy(k[:], argon2.IDKey(passphrase, salt, p.Time, p.MemoryKiB, 1, 32))
	return k, nil
}

// GenerateKeyPair creates a user's X25519 key pair.
func GenerateKeyPair() (KeyPair, error) { return generateKeyPair(rand.Reader) }

// GenerateKeyPairFrom derives a key pair from r, so tests and the simulator can replay a run exactly.
func GenerateKeyPairFrom(r io.Reader) (KeyPair, error) { return generateKeyPair(r) }

func generateKeyPair(r io.Reader) (KeyPair, error) {
	pub, priv, err := box.GenerateKey(r)
	if err != nil {
		return KeyPair{}, err
	}
	return KeyPair{Public: *pub, Private: *priv}, nil
}

// NewVaultKey returns a random 256-bit vault key.
func NewVaultKey() (Key, error) {
	var k Key
	_, err := io.ReadFull(rand.Reader, k[:])
	return k, err
}

// WrapPrivateKey encrypts a private key under a passphrase-derived key or a recovery key.
func WrapPrivateKey(wrapKey, priv Key) ([]byte, error) {
	return seal(rand.Reader, wrapKey, priv[:], privateKeyAD)
}

// UnwrapPrivateKey reverses WrapPrivateKey.
func UnwrapPrivateKey(wrapKey Key, wrapped []byte) (Key, error) {
	var k Key
	pt, err := Decrypt(wrapKey, wrapped, privateKeyAD)
	if err != nil {
		return k, err
	}
	if len(pt) != len(k) {
		return k, ErrDecrypt
	}
	copy(k[:], pt)
	return k, nil
}

// SealVaultKey seals a vault key to a member's public key (stored in namespace_keys.wrapped_key).
func SealVaultKey(memberPublic, vaultKey Key) ([]byte, error) {
	return sealVaultKey(rand.Reader, memberPublic, vaultKey)
}

func sealVaultKey(r io.Reader, memberPublic, vaultKey Key) ([]byte, error) {
	pub := [32]byte(memberPublic)
	return box.SealAnonymous(nil, vaultKey[:], &pub, r)
}

// OpenVaultKey opens a sealed vault key with the member's key pair.
func OpenVaultKey(kp KeyPair, sealed []byte) (Key, error) {
	var k Key
	pub, priv := [32]byte(kp.Public), [32]byte(kp.Private)
	pt, ok := box.OpenAnonymous(nil, sealed, &pub, &priv)
	if !ok || len(pt) != len(k) {
		return k, ErrDecrypt
	}
	copy(k[:], pt)
	return k, nil
}

// EncryptChunk encrypts a chunk under the vault key with a random nonce. ad must be the
// chunk's namespace ID (as bytes) so ciphertext can't be replayed into another vault.
func EncryptChunk(vaultKey Key, plaintext, ad []byte) ([]byte, error) {
	return seal(rand.Reader, vaultKey, plaintext, ad)
}

// Decrypt opens anything sealed by EncryptChunk (with the same ad) or WrapPrivateKey.
func Decrypt(key Key, sealed, ad []byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize()+aead.Overhead() {
		return nil, ErrDecrypt
	}
	nonce, ct := sealed[:aead.NonceSize()], sealed[aead.NonceSize():]
	pt, err := aead.Open(nil, nonce, ct, ad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}

// DecryptChunk opens a chunk produced by EncryptChunk.
func DecryptChunk(vaultKey Key, sealed, ad []byte) ([]byte, error) {
	return Decrypt(vaultKey, sealed, ad)
}

func seal(r io.Reader, key Key, plaintext, ad []byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize(), aead.NonceSize()+len(plaintext)+aead.Overhead())
	if _, err := io.ReadFull(r, nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, plaintext, ad), nil
}

// ChunkID is the chunk's ID inside a vault: BLAKE3 keyed with the vault key, so the server
// never learns plaintext hashes while dedup still works within the vault.
func ChunkID(vaultKey Key, plaintext []byte) hashing.Hash {
	k := [32]byte(vaultKey)
	return hashing.Keyed(&k, plaintext)
}

// Recovery keys are 32 random bytes plus a 2-byte BLAKE3 checksum, shown as base32 in dashed groups of 4.
var recoveryEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

const recoveryChecksumSize = 2

// NewRecoveryKey returns a random recovery key and its printable form (shown to the user once).
func NewRecoveryKey() (Key, string, error) {
	var k Key
	if _, err := io.ReadFull(rand.Reader, k[:]); err != nil {
		return k, "", err
	}
	return k, FormatRecoveryKey(k), nil
}

// FormatRecoveryKey renders k as e.g. "ABCD-EFGH-…".
func FormatRecoveryKey(k Key) string {
	sum := hashing.Sum(k[:])
	s := recoveryEncoding.EncodeToString(append(k[:], sum[:recoveryChecksumSize]...))
	var b strings.Builder
	for i := 0; i < len(s); i += 4 {
		if i > 0 {
			b.WriteByte('-')
		}
		b.WriteString(s[i:min(i+4, len(s))])
	}
	return b.String()
}

// ParseRecoveryKey accepts the printed form, ignoring case, dashes and spaces, and rejects typos.
func ParseRecoveryKey(s string) (Key, error) {
	var k Key
	clean := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(s))
	raw, err := recoveryEncoding.DecodeString(clean)
	if err != nil || len(raw) != len(k)+recoveryChecksumSize {
		return k, errors.New("crypto: recovery key is malformed")
	}
	copy(k[:], raw)
	sum := hashing.Sum(k[:])
	if string(sum[:recoveryChecksumSize]) != string(raw[len(k):]) {
		return k, errors.New("crypto: recovery key has a typo")
	}
	return k, nil
}

// Overhead is what encryption adds to a chunk: the nonce plus the Poly1305 tag.
const Overhead = chunkNonceSize + 16

const chunkNonceSize = 24

// chunkNonceDomain separates nonce derivation from ChunkID, which is also keyed BLAKE3 under the vault key.
const chunkNonceDomain = "syncvault/v1/chunk-nonce\x00"

// ChunkNonce derives the nonce SealChunk uses: keyed BLAKE3 over a domain tag, the namespace ID and the chunk's ID.
func ChunkNonce(vaultKey Key, ad []byte, id hashing.Hash) []byte {
	k := [32]byte(vaultKey)
	in := append(append([]byte(chunkNonceDomain), ad...), id[:]...)
	n := hashing.Keyed(&k, in)
	return n[:chunkNonceSize]
}

// SealChunk encrypts a chunk under the vault key with a synthetic nonce (SIV style): the nonce is a PRF of
// the namespace ID and the chunk's keyed ID, so the same plaintext in the same vault always yields the same
// ciphertext. Clients need that to re-encrypt a chunk later and get the bytes whose SHA-256 they already
// sent in StartUpload. It reveals nothing beyond what the chunk ID already does (equal plaintext, equal ID),
// and distinct plaintexts never share a nonce except with negligible probability. The wire format is the same
// as EncryptChunk's, so DecryptChunk and libsodium open it. ad must be the namespace ID as bytes.
func SealChunk(vaultKey Key, plaintext, ad []byte) []byte {
	aead, err := chacha20poly1305.NewX(vaultKey[:])
	if err != nil {
		panic(err) // unreachable: the key is always 32 bytes
	}
	nonce := ChunkNonce(vaultKey, ad, ChunkID(vaultKey, plaintext))
	return aead.Seal(append([]byte(nil), nonce...), nonce, plaintext, ad)
}
