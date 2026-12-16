import { timestampDate } from '@bufbuild/protobuf/wkt'
import {
  Code,
  ConnectError,
  createClient,
  type Interceptor,
} from '@connectrpc/connect'
import { createConnectTransport } from '@connectrpc/connect-web'
import { QueryClient } from '@tanstack/react-query'
import { useSyncExternalStore } from 'react'
import { AccountService } from './gen/syncvault/v1/account_pb'
import { AuthService, type Session } from './gen/syncvault/v1/auth_pb'
import { DeviceService } from './gen/syncvault/v1/device_pb'
import { ErrorDetailSchema, ErrorReason } from './gen/syncvault/v1/errors_pb'
import { FileService } from './gen/syncvault/v1/files_pb'
import { KeyService } from './gen/syncvault/v1/key_pb'
import { LinkService } from './gen/syncvault/v1/link_pb'
import { ShareService } from './gen/syncvault/v1/share_pb'
import { SyncService } from './gen/syncvault/v1/sync_pb'
import { UploadService } from './gen/syncvault/v1/upload_pb'

// Access token lives in memory only; the refresh token is an HttpOnly cookie.
let accessToken: string | undefined
let accessExpiresAt = 0

type SessionState =
  | { status: 'loading' | 'signedOut' }
  | { status: 'signedIn'; userId: string; deviceId: string }
let state: SessionState = { status: 'loading' }
const listeners = new Set<() => void>()
function setState(s: SessionState) {
  state = s
  listeners.forEach((l) => l())
}

export function useSession() {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l)
      return () => {
        listeners.delete(l)
      }
    },
    () => state,
  )
}

export const queryClient = new QueryClient({
  defaultOptions: { queries: { retry: 1 } },
})

const authFree = new Set([
  'Register',
  'Login',
  'BeginPasskeyLogin',
  'FinishPasskeyLogin',
  'Refresh',
  'Logout',
])
// Passkey registration is unauthenticated for sign-up, authenticated for adding a passkey.
const authOptional = new Set([
  'BeginPasskeyRegistration',
  'FinishPasskeyRegistration',
])

const authInterceptor: Interceptor = (next) => async (req) => {
  const isAuth = req.service.typeName === AuthService.typeName
  if (isAuth && authFree.has(req.method.name)) return next(req)
  if (isAuth && authOptional.has(req.method.name) && !accessToken)
    return next(req)
  if (!accessToken || accessExpiresAt - Date.now() < 30_000) await refresh()
  req.header.set('Authorization', `Bearer ${accessToken}`)
  try {
    return await next(req)
  } catch (e) {
    if (ConnectError.from(e).code !== Code.Unauthenticated) throw e
    await refresh()
    req.header.set('Authorization', `Bearer ${accessToken}`)
    return next(req)
  }
}

const transport = createConnectTransport({
  baseUrl: window.location.origin,
  interceptors: [authInterceptor],
})
export const auth = createClient(AuthService, transport)
export const devices = createClient(DeviceService, transport)
export const files = createClient(FileService, transport)
export const uploads = createClient(UploadService, transport)
export const sync = createClient(SyncService, transport)
export const shares = createClient(ShareService, transport)
export const links = createClient(LinkService, transport)
export const account = createClient(AccountService, transport)
export const keys = createClient(KeyService, transport)

/** Run on sign-out so key material never outlives the session (src/crypto/keys.ts registers lock). */
export const sessionClearHooks = new Set<() => void>()

/** Shares the caller belongs to, its own included (role "owner"); used to spot mounts. */
export const sharedQuery = {
  queryKey: ['shared'],
  queryFn: () => shares.listSharedWithMe({}),
}

/** The machine-readable reason a Connect error carries, if any. */
export function reasonOf(e: unknown): ErrorReason | undefined {
  return ConnectError.from(e).findDetails(ErrorDetailSchema)[0]?.reason
}

function setSession(s: Session | undefined) {
  if (!s) throw new Error('server returned no session')
  accessToken = s.accessToken
  accessExpiresAt = s.accessExpiresAt
    ? timestampDate(s.accessExpiresAt).getTime()
    : 0
  localStorage.setItem('sv.device_id', s.deviceId)
  setState({ status: 'signedIn', userId: s.userId, deviceId: s.deviceId })
}

/** Call after a successful sign-in; password sign-ins get offered a passkey. */
export function signedIn(s: Session | undefined, viaPassword = false) {
  if (viaPassword) sessionStorage.setItem('sv.offer_passkey', '1')
  setSession(s)
}

export function clearSession(forgetDevice = false) {
  accessToken = undefined
  accessExpiresAt = 0
  if (forgetDevice) localStorage.removeItem('sv.device_id')
  sessionStorage.removeItem('sv.offer_passkey')
  sessionStorage.removeItem('sv.e2ee.private-key') // see src/crypto/keys.ts
  sessionClearHooks.forEach((h) => h())
  queryClient.clear()
  setState({ status: 'signedOut' })
}

let inflight: Promise<void> | null = null
/** Rotates the refresh cookie. Serialised across tabs: reusing a rotated token revokes the whole family. */
export function refresh(): Promise<void> {
  const run = async () => setSession((await auth.refresh({})).session)
  inflight ??= (
    navigator.locks ? navigator.locks.request('sv-refresh', run) : run()
  )
    .catch((e: unknown) => {
      clearSession()
      throw e
    })
    .finally(() => {
      inflight = null
    })
  return inflight
}

/** Restores the session from the refresh cookie on page load. */
export function restore() {
  refresh().catch(() => {})
}

export async function signOut() {
  await auth.logout({}).catch(() => {})
  clearSession()
}

function deviceName() {
  const ua = navigator.userAgent
  const browser = /Edg\//.test(ua)
    ? 'Edge'
    : /Firefox\//.test(ua)
      ? 'Firefox'
      : /Chrome\//.test(ua)
        ? 'Chrome'
        : /Safari\//.test(ua)
          ? 'Safari'
          : 'Browser'
  const os = /Windows/.test(ua)
    ? 'Windows'
    : /Android/.test(ua)
      ? 'Android'
      : /iPhone|iPad/.test(ua)
        ? 'iOS'
        : /Mac OS X/.test(ua)
          ? 'macOS'
          : /Linux/.test(ua)
            ? 'Linux'
            : 'unknown OS'
  return `${browser} on ${os}`
}

export function deviceInfo() {
  return {
    name: deviceName(),
    platform: 'web',
    clientVersion: 'dev',
    deviceId: localStorage.getItem('sv.device_id') ?? '',
  }
}

export const passkeysSupported =
  typeof PublicKeyCredential !== 'undefined' &&
  'parseCreationOptionsFromJSON' in PublicKeyCredential &&
  'parseRequestOptionsFromJSON' in PublicKeyCredential

export async function createPasskey(optionsJson: string) {
  const publicKey = PublicKeyCredential.parseCreationOptionsFromJSON(
    JSON.parse(optionsJson),
  )
  const cred = (await navigator.credentials.create({
    publicKey,
  })) as PublicKeyCredential
  return JSON.stringify(cred.toJSON())
}

/** Adds a passkey to the signed-in account. */
export async function addPasskey() {
  const begin = await auth.beginPasskeyRegistration({})
  const credentialJson = await createPasskey(begin.optionsJson)
  await auth.finishPasskeyRegistration({
    challengeId: begin.challengeId,
    credentialJson,
    passkeyName: deviceInfo().name,
  })
}

export async function getPasskey(optionsJson: string) {
  const publicKey = PublicKeyCredential.parseRequestOptionsFromJSON(
    JSON.parse(optionsJson),
  )
  const cred = (await navigator.credentials.get({
    publicKey,
  })) as PublicKeyCredential
  return JSON.stringify(cred.toJSON())
}

/** Human message for an error, or null when the user just cancelled a passkey prompt. */
export function errorText(
  e: unknown,
  byCode: Partial<Record<Code, string>> = {},
): string | null {
  if (e instanceof DOMException) {
    if (e.name === 'NotAllowedError' || e.name === 'AbortError') return null
    if (e.name === 'InvalidStateError')
      return 'This authenticator already has a passkey for this account.'
    return e.message
  }
  if (reasonOf(e) === ErrorReason.QUOTA_EXCEEDED)
    return 'Storage full. Delete files or empty the trash to make room.'
  const err = ConnectError.from(e)
  return byCode[err.code] ?? (err.rawMessage || 'Something went wrong')
}
