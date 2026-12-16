// Vault chunk encryption, byte for byte what pkg/crypto's ChunkID and SealChunk produce (ADR 0010).
import { keyedHash } from '../upload/hashing'
import { concat, getSodium, hexToBytes, NONCE_BYTES, utf8 } from './sodium'

const NONCE_DOMAIN = utf8('syncvault/v1/chunk-nonce\0')

/** The chunk's ID: BLAKE3 keyed with the vault key, as lowercase hex. */
export async function chunkId(key: Uint8Array, plain: Uint8Array) {
  return Array.from(await keyedHash(key, plain), (b) =>
    b.toString(16).padStart(2, '0'),
  ).join('')
}

/**
 * Encrypts a chunk under the vault key with the synthetic nonce SealChunk derives from the namespace and the chunk
 * ID, so re-encrypting later gives the same bytes the upload's SHA-256 was computed over. Output is
 * nonce || ciphertext || tag, with the namespace ID as associated data.
 */
export async function sealChunk(
  key: Uint8Array,
  namespaceId: string,
  plain: Uint8Array,
  id: string,
): Promise<Uint8Array> {
  const sodium = await getSodium()
  const ad = utf8(namespaceId)
  const nonce = (
    await keyedHash(key, concat(NONCE_DOMAIN, ad, hexToBytes(id)))
  ).slice(0, NONCE_BYTES)
  const ct = sodium.crypto_aead_xchacha20poly1305_ietf_encrypt(
    plain,
    ad,
    null,
    nonce,
    key,
  )
  return concat(nonce, ct)
}

/** Decrypts a stored vault chunk and checks it against the ID the server listed for it. */
export async function openChunk(
  key: Uint8Array,
  namespaceId: string,
  stored: Uint8Array,
  id: string,
): Promise<Uint8Array> {
  const sodium = await getSodium()
  let plain: Uint8Array
  try {
    plain = sodium.crypto_aead_xchacha20poly1305_ietf_decrypt(
      null,
      stored.subarray(NONCE_BYTES),
      utf8(namespaceId),
      stored.subarray(0, NONCE_BYTES),
      key,
    )
  } catch {
    throw new Error('A vault chunk failed decryption (wrong key or tampered).')
  }
  if ((await chunkId(key, plain)) !== id)
    throw new Error('A decrypted vault chunk failed its integrity check.')
  return plain
}
