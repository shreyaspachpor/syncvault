// libsodium (the sumo build, for Argon2id) loads on first use, so pages that never touch a vault don't pay for it.
// Every format here matches pkg/crypto; src/crypto/interop.test.mjs and chunk.test.mjs pin that.
export async function getSodium() {
  const mod = await import('libsodium-wrappers-sumo')
  const sodium = mod.default
  await sodium.ready
  return sodium
}

export const NONCE_BYTES = 24
/** What encryption adds to a chunk: the nonce and the Poly1305 tag (crypto.Overhead in Go). */
export const OVERHEAD = 24 + 16

export const utf8 = (s: string) => new TextEncoder().encode(s)

export const hexToBytes = (h: string) =>
  Uint8Array.from(h.match(/../g) ?? [], (b) => parseInt(b, 16))

export function concat(...parts: Uint8Array[]): Uint8Array {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0))
  let at = 0
  for (const p of parts) {
    out.set(p, at)
    at += p.length
  }
  return out
}
