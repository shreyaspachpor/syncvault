package syncengine

import (
	"github.com/shreyaspachpor/syncvault/pkg/compress"
	"github.com/shreyaspachpor/syncvault/pkg/crypto"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
)

// Vault makes an engine sync an end-to-end encrypted namespace (ADR 0010): chunk IDs are keyed with the vault
// key, and chunks are encrypted before upload and decrypted after download. The server only ever sees
// ciphertext and keyed IDs.
type Vault struct {
	Key crypto.Key
	// Namespace is the vault's namespace ID; it is bound into every chunk as associated data.
	Namespace string
}

// chunkID is a chunk's ID: plain BLAKE3, or BLAKE3 keyed with the vault key.
func (e *Engine) chunkID(data []byte) hashing.Hash {
	if v := e.cfg.Vault; v != nil {
		return crypto.ChunkID(v.Key, data)
	}
	return hashing.Sum(data)
}

// encode returns the bytes to store for a chunk and their encoding. Vault chunks are never compressed (the
// ciphertext would not compress, and compressing first would leak sizes); the output depends only on the
// plaintext, so a chunk re-encoded for the upload is byte for byte what StartUpload checksummed.
func (e *Engine) encode(data []byte) ([]byte, string) {
	if v := e.cfg.Vault; v != nil {
		return crypto.SealChunk(v.Key, data, []byte(v.Namespace)), compress.Raw
	}
	return compress.Encode(data)
}

// decode reverses encode for a downloaded object.
func (e *Engine) decode(stored []byte, encoding string) ([]byte, error) {
	if v := e.cfg.Vault; v != nil {
		return crypto.DecryptChunk(v.Key, stored, []byte(v.Namespace))
	}
	return compress.Decode(stored, encoding)
}
