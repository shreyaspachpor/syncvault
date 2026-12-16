// End-to-end encryption on the web: key setup with a passphrase and a recovery key, unlocking, and opening and
// sharing vault keys. The server only ever sees public keys and secrets wrapped here (ADR 0010). Formats match
// pkg/crypto; the private key stays in this tab's sessionStorage while unlocked and is wiped on sign-out.
import { Code, ConnectError } from '@connectrpc/connect'
import {
  keys as keyApi,
  queryClient,
  reasonOf,
  sessionClearHooks,
  shares,
  sharedQuery,
} from '../api'
import { ErrorReason } from '../gen/syncvault/v1/errors_pb'
import { openChunk } from './chunk'
import { blake3Hex } from '../upload/hashing'
import { concat, getSodium, hexToBytes, NONCE_BYTES, utf8 } from './sodium'

/** Argon2id cost for new passphrases: 64 MiB, 3 passes (pkg/crypto DefaultKDFParams). */
const KDF = { t: 3, m_kib: 64 * 1024 }
const PRIVATE_KEY_AD = utf8('syncvault/v1/private-key')
const STORE = 'sv.e2ee.private-key'

export class VaultLockedError extends Error {
  constructor() {
    super('This vault is locked. Unlock encryption with your passphrase first.')
  }
}

// --- the unlocked private key ---

const b64 = (b: Uint8Array) => btoa(String.fromCharCode(...b))
const unb64 = (s: string) => Uint8Array.from(atob(s), (c) => c.charCodeAt(0))

export function isUnlocked() {
  return sessionStorage.getItem(STORE) !== null
}

const listeners = new Set<() => void>()
/** For useSyncExternalStore: lock state changes. */
export function subscribeLock(l: () => void) {
  listeners.add(l)
  return () => {
    listeners.delete(l)
  }
}
const changed = () => listeners.forEach((l) => l())

/** A vault's keys: the current epoch and the key of every epoch this user can open (ADR 0012). */
export type Keyring = {
  epoch: number
  keys: Map<number, Uint8Array>
  /** A member left and nobody has rotated yet: uploads are refused until someone does. */
  rotationRequired: boolean
}
const rings = new Map<string, Keyring>()

export function lock() {
  sessionStorage.removeItem(STORE)
  rings.clear()
  changed()
}
sessionClearHooks.add(lock)

async function keyPair() {
  const stored = sessionStorage.getItem(STORE)
  if (stored === null) throw new VaultLockedError()
  const sodium = await getSodium()
  const privateKey = unb64(stored)
  return { privateKey, publicKey: sodium.crypto_scalarmult_base(privateKey) }
}

// --- wrapping ---

async function wrap(key: Uint8Array, secret: Uint8Array) {
  const sodium = await getSodium()
  const nonce = sodium.randombytes_buf(NONCE_BYTES)
  return concat(
    nonce,
    sodium.crypto_aead_xchacha20poly1305_ietf_encrypt(
      secret,
      PRIVATE_KEY_AD,
      null,
      nonce,
      key,
    ),
  )
}

async function unwrap(key: Uint8Array, sealed: Uint8Array) {
  const sodium = await getSodium()
  return sodium.crypto_aead_xchacha20poly1305_ietf_decrypt(
    null,
    sealed.subarray(NONCE_BYTES),
    PRIVATE_KEY_AD,
    sealed.subarray(0, NONCE_BYTES),
    key,
  )
}

async function derive(passphrase: string, salt: Uint8Array, p: typeof KDF) {
  const sodium = await getSodium()
  return sodium.crypto_pwhash(
    32,
    passphrase,
    salt,
    p.t,
    p.m_kib * 1024,
    sodium.crypto_pwhash_ALG_ARGON2ID13,
  )
}

// --- recovery keys: 32 random bytes + 2 checksum bytes, base32, dashed groups of 4 (pkg/crypto FormatRecoveryKey) ---

const B32 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'

function base32(b: Uint8Array) {
  let bits = 0
  let acc = 0
  let out = ''
  for (const byte of b) {
    acc = (acc << 8) | byte
    bits += 8
    while (bits >= 5) {
      out += B32[(acc >>> (bits - 5)) & 31]
      bits -= 5
    }
  }
  if (bits > 0) out += B32[(acc << (5 - bits)) & 31]
  return out
}

function unbase32(s: string) {
  const out: number[] = []
  let bits = 0
  let acc = 0
  for (const ch of s) {
    const v = B32.indexOf(ch)
    if (v < 0) return null
    acc = (acc << 5) | v
    bits += 5
    if (bits >= 8) {
      out.push((acc >>> (bits - 8)) & 255)
      bits -= 8
    }
  }
  return Uint8Array.from(out)
}

export async function formatRecoveryKey(key: Uint8Array) {
  const sum = hexToBytes((await blake3Hex(key)).slice(0, 4))
  return base32(concat(key, sum))
    .match(/.{1,4}/g)!
    .join('-')
}

/** The key behind a printed recovery key, or null when s is not one (a passphrase, say) or has a typo. */
export async function parseRecoveryKey(s: string) {
  const raw = unbase32(s.toUpperCase().replace(/[-\s]/g, ''))
  if (!raw || raw.length !== 34) return null
  const key = raw.slice(0, 32)
  const want = (await blake3Hex(key)).slice(0, 4)
  const got = Array.from(raw.slice(32), (b) =>
    b.toString(16).padStart(2, '0'),
  ).join('')
  return want === got ? key : null
}

// --- setup, unlock, change ---

/** The user's stored key material, or null before setup. */
export async function myKeys() {
  try {
    return await keyApi.getMyKeys({})
  } catch (e) {
    if (ConnectError.from(e).code === Code.NotFound) return null
    throw e
  }
}

const tooShort = 'The passphrase must be at least 8 characters.'

/** Creates the key pair and returns the recovery key, to be shown once. Leaves encryption unlocked in this tab. */
export async function setupKeys(passphrase: string) {
  if (passphrase.length < 8) throw new Error(tooShort)
  const sodium = await getSodium()
  const kp = sodium.crypto_box_keypair()
  const salt = sodium.randombytes_buf(16)
  const recovery = sodium.randombytes_buf(32)
  await keyApi.setupKeys({
    publicKey: kp.publicKey,
    encryptedPrivateKey: await wrap(
      await derive(passphrase, salt, KDF),
      kp.privateKey,
    ),
    kdfSalt: salt,
    kdfParams: JSON.stringify(KDF),
    recoveryEncryptedPrivateKey: await wrap(recovery, kp.privateKey),
  })
  sessionStorage.setItem(STORE, b64(kp.privateKey))
  changed()
  return formatRecoveryKey(recovery)
}

/** Opens the private key with the passphrase or the recovery key. Returns whether the recovery key was used. */
export async function unlock(secret: string) {
  const k = await myKeys()
  if (!k) throw new Error('Encryption is not set up yet.')
  const recovery = await parseRecoveryKey(secret)
  let priv: Uint8Array
  try {
    priv = recovery
      ? await unwrap(recovery, k.recoveryEncryptedPrivateKey)
      : await unwrap(
          await derive(secret, k.kdfSalt, JSON.parse(k.kdfParams)),
          k.encryptedPrivateKey,
        )
  } catch {
    throw new Error('Wrong passphrase or recovery key.')
  }
  sessionStorage.setItem(STORE, b64(priv))
  changed()
  return recovery !== null
}

/** Re-wraps the unlocked private key under a new passphrase (the way back in after a recovery). */
export async function changePassphrase(passphrase: string) {
  if (passphrase.length < 8) throw new Error(tooShort)
  const { privateKey } = await keyPair()
  const sodium = await getSodium()
  const salt = sodium.randombytes_buf(16)
  await keyApi.changePassphrase({
    encryptedPrivateKey: await wrap(
      await derive(passphrase, salt, KDF),
      privateKey,
    ),
    kdfSalt: salt,
    kdfParams: JSON.stringify(KDF),
  })
}

// --- vault keys ---

/** Whether ns is a vault, from the (cached) list of shares. */
export async function isVault(ns: string) {
  if (!ns) return false
  const shared = await queryClient.fetchQuery({
    ...sharedQuery,
    staleTime: 30_000,
  })
  return shared.folders.some((f) => f.namespaceId === ns && f.encrypted)
}

/**
 * The keys of vault ns, or undefined when ns is not a vault. Throws VaultLockedError while locked. refresh asks
 * the server again, after a rotation.
 */
export async function keyring(ns: string, refresh = false) {
  if (!(await isVault(ns))) return undefined
  const cached = rings.get(ns)
  if (cached && !refresh) return cached
  const { privateKey, publicKey } = await keyPair()
  const sodium = await getSodium()
  const res = await keyApi.getNamespaceKey({ namespaceId: ns })
  const ring: Keyring = {
    epoch: res.keyEpoch,
    keys: new Map(),
    rotationRequired: res.rotationRequired,
  }
  for (const k of res.keys)
    ring.keys.set(
      k.epoch,
      sodium.crypto_box_seal_open(k.wrappedKey, publicKey, privateKey),
    )
  if (!ring.keys.has(ring.epoch))
    throw new Error('The server has no key for the vault current epoch.')
  rings.set(ns, ring)
  return ring
}

/** Decrypts a vault chunk under whichever epoch's key fits, fetching the keys again once if none does. */
export async function openVaultChunk(
  ns: string,
  ring: Keyring,
  stored: Uint8Array,
  id: string,
) {
  const attempt = async (r: Keyring) => {
    let last: unknown
    for (let ep = r.epoch; ep >= 1; ep--) {
      const key = r.keys.get(ep)
      if (!key) continue
      try {
        return await openChunk(key, ns, stored, id)
      } catch (e) {
        last = e
      }
    }
    throw last
  }
  try {
    return await attempt(ring)
  } catch {
    return attempt((await keyring(ns, true)) ?? ring)
  }
}

/** Creates a vault named name in the user's root. */
export async function createVault(name: string) {
  const { publicKey } = await keyPair()
  const sodium = await getSodium()
  const key = sodium.randombytes_buf(32)
  return keyApi.createVault({
    name,
    wrappedKey: sodium.crypto_box_seal(key, publicKey),
    idempotencyKey: crypto.randomUUID(),
  })
}

/** Seals every epoch's key of vault ns to the person with this email so the owner can invite them. */
export async function grantAccess(ns: string, email: string) {
  const ring = await keyring(ns, true)
  if (!ring) throw new Error('This folder is not a vault.')
  const sodium = await getSodium()
  const pk = await keyApi.getPublicKey({ email })
  await keyApi.putNamespaceKeys({
    namespaceId: ns,
    keys: [...ring.keys].map(([epoch, key]) => ({
      userId: pk.userId,
      epoch,
      wrappedKey: sodium.crypto_box_seal(key, pk.publicKey),
    })),
  })
}

/**
 * Starts a new key epoch for vault ns: a fresh random key sealed here to every current member, so uploads from now
 * on are encrypted under a key a removed member never had. Older files stay readable (lazy rotation, ADR 0012).
 * Retries when the member list changes or someone rotates at the same moment. Owner or editor only.
 */
export async function rotateVault(ns: string, onlyIfRequired = false) {
  await keyPair() // locked: fail before touching the server
  const sodium = await getSodium()
  for (let attempt = 0; ; attempt++) {
    const { keyEpoch, members, rotationRequired } =
      await keyApi.listVaultMembers({ namespaceId: ns })
    if (onlyIfRequired && !rotationRequired) break // someone else rotated already
    const key = sodium.randombytes_buf(32)
    try {
      await keyApi.rotateNamespaceKey({
        namespaceId: ns,
        newEpoch: keyEpoch + 1,
        keys: members.map((m) => ({
          userId: m.userId,
          epoch: keyEpoch + 1,
          wrappedKey: sodium.crypto_box_seal(key, m.publicKey),
        })),
      })
      break
    } catch (e) {
      const retry =
        reasonOf(e) === ErrorReason.STALE_KEY_EPOCH ||
        ConnectError.from(e).code === Code.FailedPrecondition
      if (!retry || attempt >= 3) throw e
    }
  }
  rings.delete(ns)
}

/** Removes a member of vault ns (owner only) and rotates the key, so they cannot decrypt anything uploaded later. */
export async function removeVaultMember(ns: string, userId: string) {
  await keyPair() // do not remove someone if we cannot rotate afterwards
  await shares.removeMember({ namespaceId: ns, userId })
  await rotateVault(ns)
}
