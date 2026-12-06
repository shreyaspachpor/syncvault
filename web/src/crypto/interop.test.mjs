// Interop between pkg/crypto (Go) and libsodium-wrappers-sumo (web).
// Run: npm run test:crypto. UPDATE_LIBSODIUM=1 rewrites testdata/libsodium.json for the Go side.
import assert from 'node:assert/strict'
import { readFileSync, writeFileSync } from 'node:fs'
import { test } from 'node:test'
import _sodium from 'libsodium-wrappers-sumo'

await _sodium.ready
const sodium = _sodium
const testdata = new URL('../../../pkg/crypto/testdata/', import.meta.url)
const go = JSON.parse(readFileSync(new URL('interop.json', testdata), 'utf8'))
const NONCE = sodium.crypto_aead_xchacha20poly1305_ietf_NPUBBYTES
const hex = (s) => sodium.from_hex(s)

function aeadOpen({ key, ad, sealed }) {
  const s = hex(sealed)
  return sodium.crypto_aead_xchacha20poly1305_ietf_decrypt(
    null,
    s.subarray(NONCE),
    hex(ad),
    s.subarray(0, NONCE),
    hex(key),
  )
}

function aeadSeal(key, ad, plaintext) {
  const nonce = sodium.randombytes_buf(NONCE)
  const ct = sodium.crypto_aead_xchacha20poly1305_ietf_encrypt(
    plaintext,
    ad,
    null,
    nonce,
    key,
  )
  const sealed = new Uint8Array(NONCE + ct.length)
  sealed.set(nonce)
  sealed.set(ct, NONCE)
  return {
    key: sodium.to_hex(key),
    ad: sodium.to_hex(ad),
    plaintext: sodium.to_hex(plaintext),
    sealed: sodium.to_hex(sealed),
  }
}

test('Argon2id key matches Go DeriveKey', () => {
  const { passphrase, salt, params, key } = go.kdf
  const got = sodium.crypto_pwhash(
    32,
    passphrase,
    hex(salt),
    params.t,
    params.m_kib * 1024,
    sodium.crypto_pwhash_ALG_ARGON2ID13,
  )
  assert.equal(sodium.to_hex(got), key)
})

test('decrypts a Go chunk and a Go-wrapped private key', () => {
  for (const v of [go.chunk, go.private_key]) {
    assert.equal(sodium.to_hex(aeadOpen(v)), v.plaintext)
  }
})

test('rejects a tampered Go chunk', () => {
  const s = hex(go.chunk.sealed)
  s[s.length - 1] ^= 1
  assert.throws(() => aeadOpen({ ...go.chunk, sealed: sodium.to_hex(s) }))
})

test('opens a Go sealed vault key', () => {
  const { public: pub, private: priv, plaintext, sealed } = go.box
  assert.equal(
    sodium.to_hex(
      sodium.crypto_box_seal_open(hex(sealed), hex(pub), hex(priv)),
    ),
    plaintext,
  )
})

test(
  'writes libsodium vectors for the Go test',
  { skip: !process.env.UPDATE_LIBSODIUM },
  () => {
    const kp = sodium.crypto_box_keypair()
    const vaultKey = sodium.randombytes_buf(32)
    const wrapKey = sodium.randombytes_buf(32)
    const out = {
      chunk: aeadSeal(
        vaultKey,
        sodium.from_string('0193f5a8-namespace-id'),
        sodium.from_string('libsodium chunk'),
      ),
      private_key: aeadSeal(wrapKey, hex(go.private_key.ad), kp.privateKey),
      box: {
        public: sodium.to_hex(kp.publicKey),
        private: sodium.to_hex(kp.privateKey),
        plaintext: sodium.to_hex(vaultKey),
        sealed: sodium.to_hex(sodium.crypto_box_seal(vaultKey, kp.publicKey)),
      },
    }
    writeFileSync(
      new URL('libsodium.json', testdata),
      JSON.stringify(out, null, 2) + '\n',
    )
  },
)
