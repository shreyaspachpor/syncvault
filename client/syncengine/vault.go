package syncengine

import (
	"context"
	"errors"
	"sync"

	"github.com/shreyaspachpor/syncvault/pkg/compress"
	"github.com/shreyaspachpor/syncvault/pkg/crypto"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
)

// VaultKeyset is every key of a vault the user holds: Epoch is the current generation, Keys has all the
// generations they can open (ADR 0012). Old chunks stay readable with their epoch's key; new ones use Epoch.
type VaultKeyset struct {
	Epoch uint32
	Keys  map[uint32]crypto.Key
	// RotationRequired is set when a member left the vault and nobody has rotated the key yet: uploads are
	// refused until a member's client rotates (ADR 0012).
	RotationRequired bool
}

// Vault makes an engine sync an end-to-end encrypted namespace (ADR 0010): chunk IDs are keyed with the vault
// key, and chunks are encrypted before upload and decrypted after download. The server only ever sees
// ciphertext and keyed IDs.
type Vault struct {
	// Namespace is the vault's namespace ID; it is bound into every chunk as associated data.
	Namespace string
	// Refresh fetches the keys again after a key rotation (ADR 0012); nil for a vault that never rotates.
	Refresh func(ctx context.Context) (VaultKeyset, error)
	// Rotate starts a new key epoch when one is owed after a member left; nil when this client cannot (read-only
	// share, or no key access). It must return nil when someone else already rotated.
	Rotate func(ctx context.Context) error

	mu  sync.RWMutex
	set VaultKeyset
}

// NewVault returns a Vault holding set.
func NewVault(namespace string, set VaultKeyset, refresh func(ctx context.Context) (VaultKeyset, error)) *Vault {
	return &Vault{Namespace: namespace, Refresh: refresh, set: set}
}

func (v *Vault) snapshot() VaultKeyset {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.set
}

// refresh loads the keys again and reports whether the current epoch moved (or an epoch appeared).
func (v *Vault) refresh(ctx context.Context) (bool, error) {
	if v.Refresh == nil {
		return false, nil
	}
	set, err := v.Refresh(ctx)
	if err != nil {
		return false, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	changed := set.Epoch != v.set.Epoch || len(set.Keys) != len(v.set.Keys)
	v.set = set
	return changed, nil
}

// hasID reports whether data is the chunk with ID want under any epoch's key.
func (e *Engine) hasID(data []byte, want hashing.Hash) bool {
	v := e.cfg.Vault
	if v == nil {
		return hashing.Sum(data) == want
	}
	for _, k := range v.snapshot().Keys {
		if crypto.ChunkID(k, data) == want {
			return true
		}
	}
	return false
}

// encode returns the bytes to store for a chunk and their encoding. Vault chunks are never compressed (the
// ciphertext would not compress, and compressing first would leak sizes); the output depends only on the
// plaintext and the epoch, so a chunk re-encoded for the upload is byte for byte what StartUpload checksummed.
func (e *Engine) encode(data []byte, epoch uint32) ([]byte, string) {
	if v := e.cfg.Vault; v != nil {
		return crypto.SealChunk(v.snapshot().Keys[epoch], data, []byte(v.Namespace)), compress.Raw
	}
	return compress.Encode(data)
}

// idAt is chunkID under a given epoch's key.
func (e *Engine) idAt(data []byte, epoch uint32) hashing.Hash {
	if v := e.cfg.Vault; v != nil {
		return crypto.ChunkID(v.snapshot().Keys[epoch], data)
	}
	return hashing.Sum(data)
}

// decode reverses encode for a downloaded object. A vault chunk may be under any epoch: the AEAD tag says which
// key fits, and when none does the keys are fetched again (a rotation we have not heard of yet).
func (e *Engine) decode(ctx context.Context, stored []byte, encoding string) ([]byte, error) {
	v := e.cfg.Vault
	if v == nil {
		return compress.Decode(stored, encoding)
	}
	try := func() ([]byte, error) {
		set := v.snapshot()
		for ep := set.Epoch; ep >= 1; ep-- { // newest first
			if k, ok := set.Keys[ep]; ok {
				if plain, err := crypto.DecryptChunk(k, stored, []byte(v.Namespace)); err == nil {
					return plain, nil
				}
			}
		}
		return nil, errors.New("no vault key opens this chunk")
	}
	plain, err := try()
	if err != nil {
		if _, rerr := v.refresh(ctx); rerr == nil { // another goroutine may have refreshed already: try again either way
			return try()
		}
	}
	return plain, err
}
