import { Code, ConnectError } from '@connectrpc/connect'
import { useSyncExternalStore } from 'react'
import { queryClient, reasonOf, refresh, sync } from './api'
import { ErrorReason } from './gen/syncvault/v1/errors_pb'

// One WatchChanges stream per tab. Events say "namespace N reached seq S"; we read the change
// log from our cursor to learn which files changed, then invalidate the affected queries.

export type LiveStatus = 'connecting' | 'live' | 'reconnecting'
let status: LiveStatus = 'connecting'
const listeners = new Set<() => void>()
function setStatus(s: LiveStatus) {
  if (s === status) return
  status = s
  listeners.forEach((l) => l())
}

export function useLiveStatus() {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l)
      return () => {
        listeners.delete(l)
      }
    },
    () => status,
  )
}

const STALE_MS = 60_000 // server heartbeats every 25 s
const POLL_MS = 60_000 // spec: poll while the stream is down
const HIDDEN_PAUSE_MS = 5 * 60_000

const cursors = new Map<string, bigint>()

function invalidateAll() {
  for (const key of [
    'folder',
    'trash',
    'versions',
    'shared',
    'members',
    'usage',
  ])
    queryClient.invalidateQueries({ queryKey: [key] })
}

/** Reads the change log after our cursor for ns. With no cursor yet, refreshes everything. */
async function catchUp(ns: string, seq?: bigint) {
  const since = cursors.get(ns)
  if (since === undefined) {
    if (seq !== undefined) cursors.set(ns, seq)
    invalidateAll()
    return
  }
  if (seq !== undefined && seq <= since) return
  try {
    const changed = new Set<string>()
    let cursor = since
    for (let more = true; more;) {
      const r = await sync.listChanges({ namespaceId: ns, sinceSeq: cursor })
      r.changes.forEach((c) => changed.add(c.fileId))
      cursor = r.lastSeq
      more = r.hasMore
    }
    cursors.set(ns, cursor)
    if (!changed.size) return
    // Listings aren't keyed by namespace and only mounted ones refetch, so this stays cheap.
    queryClient.invalidateQueries({ queryKey: ['folder'] })
    queryClient.invalidateQueries({ queryKey: ['trash'] })
    queryClient.invalidateQueries({ queryKey: ['usage'] })
    changed.forEach((id) =>
      queryClient.invalidateQueries({ queryKey: ['versions', id] }),
    )
  } catch (e) {
    if (reasonOf(e) === ErrorReason.CURSOR_EXPIRED) cursors.delete(ns)
    if (seq !== undefined) cursors.set(ns, seq)
    invalidateAll()
  }
}

// Serialise catch-ups so concurrent events never move a cursor backwards.
let chain: Promise<void> = Promise.resolve()
function enqueue(job: () => Promise<void>) {
  chain = chain.then(job).catch(() => {})
}
function catchUpEverything() {
  if (!cursors.size) enqueue(async () => invalidateAll())
  for (const ns of cursors.keys()) enqueue(() => catchUp(ns))
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))
const backoff = (attempt: number) =>
  Math.min(30_000, 1000 * 2 ** attempt) * (0.5 + Math.random() / 2)

/** Starts live updates for the signed-in user; returns the stop function. */
export function startLive(): () => void {
  let stopped = false
  let ctrl: AbortController | undefined
  let paused = false
  let resume: (() => void) | undefined
  let hiddenTimer: ReturnType<typeof setTimeout> | undefined

  const onVisibility = () => {
    if (document.hidden) {
      hiddenTimer = setTimeout(() => {
        paused = true
        ctrl?.abort()
      }, HIDDEN_PAUSE_MS)
    } else {
      clearTimeout(hiddenTimer)
      if (paused) {
        paused = false
        resume?.()
      }
    }
  }
  document.addEventListener('visibilitychange', onVisibility)

  const poll = setInterval(() => {
    if (status !== 'live' && !paused) catchUpEverything()
  }, POLL_MS)

  void (async () => {
    for (let attempt = 0; !stopped;) {
      if (paused) {
        await new Promise<void>((r) => (resume = r))
        catchUpEverything() // whatever happened while we were away
        continue
      }
      ctrl = new AbortController()
      const c = ctrl
      let stale = setTimeout(() => c.abort(), STALE_MS)
      const connected = () => {
        if (status === 'reconnecting') catchUpEverything()
        setStatus('live')
        attempt = 0
      }
      try {
        for await (const ev of sync.watchChanges(
          {},
          { signal: c.signal, onHeader: connected },
        )) {
          clearTimeout(stale)
          stale = setTimeout(() => c.abort(), STALE_MS)
          connected()
          if (!ev.heartbeat) {
            const { namespaceId, seq } = ev
            enqueue(() => catchUp(namespaceId, seq))
          }
        }
      } catch (e) {
        if (ConnectError.from(e).code === Code.Unauthenticated)
          // A failed refresh signs the user out, which stops us.
          await refresh().catch(() => {})
      } finally {
        clearTimeout(stale)
      }
      if (stopped || paused) continue
      setStatus('reconnecting')
      await sleep(backoff(attempt++))
    }
  })()

  return () => {
    stopped = true
    ctrl?.abort()
    resume?.()
    clearInterval(poll)
    clearTimeout(hiddenTimer)
    document.removeEventListener('visibilitychange', onVisibility)
    cursors.clear()
    setStatus('connecting')
  }
}
