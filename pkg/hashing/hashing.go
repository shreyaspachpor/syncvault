// Package hashing defines SyncVault's content hash: BLAKE3-256, hex-encoded on the wire.
package hashing

import (
	"encoding/hex"
	"fmt"

	"github.com/zeebo/blake3"
)

// Size is the length of a Hash in bytes.
const Size = 32

// Hash is a BLAKE3-256 digest.
type Hash [Size]byte

// Sum returns the BLAKE3-256 hash of b.
func Sum(b []byte) Hash { return blake3.Sum256(b) }

// Keyed returns BLAKE3-256 of b keyed with key. Encrypted namespaces use it for chunk IDs
// so the server never learns plaintext hashes.
func Keyed(key *[32]byte, b []byte) Hash {
	h, err := blake3.NewKeyed(key[:])
	if err != nil {
		panic(err) // unreachable: the key is always 32 bytes
	}
	_, _ = h.Write(b)
	var out Hash
	h.Sum(out[:0])
	return out
}

// String returns the lowercase hex encoding.
func (h Hash) String() string { return hex.EncodeToString(h[:]) }

// Parse decodes a 64-character lowercase hex hash.
func Parse(s string) (Hash, error) {
	var h Hash
	if len(s) != 2*Size {
		return h, fmt.Errorf("hashing: want %d hex chars, got %d", 2*Size, len(s))
	}
	if _, err := hex.Decode(h[:], []byte(s)); err != nil {
		return h, fmt.Errorf("hashing: %w", err)
	}
	if h.String() != s {
		return h, fmt.Errorf("hashing: hash must be lowercase hex")
	}
	return h, nil
}
