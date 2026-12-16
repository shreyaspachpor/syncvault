import { useSyncExternalStore } from 'react'
import { errorText, queryClient, reasonOf, uploads } from '../api'
import { sealChunk } from '../crypto/chunk'
import { ErrorReason } from '../gen/syncvault/v1/errors_pb'
import { keyring, rotateVault } from '../crypto/keys'
import { encodeChunk } from './hashing'
import { dropPending, savePending, type Pending } from './pending'
import type { WorkerChunk, WorkerIn, WorkerOut } from './upload.worker'

export type Job = {
  id: string
  name: string
  size: number
  sent: number
  status:
    'hashing' | 'uploading' | 'committing' | 'done' | 'error' | 'cancelled'
  error?: string
  /** Set when the server saved the upload as a conflicted copy under this name. */
  savedAs?: string
}

let jobs: Job[] = []
const listeners = new Set<() => void>()
const controllers = new Map<string, AbortController>()
/** Upload sessions this tab is working on, so they aren't offered for resuming. */
export const activeSessions = new Set<string>()

function update(id: string, patch: Partial<Job>) {
  jobs = jobs.map((j) => (j.id === id ? { ...j, ...patch } : j))
  listeners.forEach((l) => l())
}

export function useUploads() {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l)
      return () => {
        listeners.delete(l)
      }
    },
    () => jobs,
  )
}

export function clearFinished() {
  jobs = jobs.filter((j) => !['done', 'error', 'cancelled'].includes(j.status))
  listeners.forEach((l) => l())
}

export function cancelUpload(id: string) {
  controllers.get(id)?.abort()
}

/** Runs fn over items with at most n in flight. */
export async function pool<T>(
  items: T[],
  n: number,
  fn: (item: T) => Promise<void>,
) {
  const queue = [...items]
  await Promise.all(
    Array.from({ length: Math.min(n, queue.length) }, async () => {
      for (let item = queue.shift(); item !== undefined; item = queue.shift())
        await fn(item)
    }),
  )
}

/** fetch with 3 tries and exponential backoff on network errors and 5xx. */
export async function fetchRetry(url: string, init: RequestInit) {
  for (let attempt = 0; ; attempt++) {
    try {
      const res = await fetch(url, init)
      if (res.ok) return res
      if (res.status < 500 || attempt === 2)
        throw new Error(`storage responded ${res.status}`)
    } catch (e) {
      if (init.signal?.aborted || attempt === 2) throw e
    }
    await new Promise((r) => setTimeout(r, 500 * 2 ** attempt))
  }
}

/** A vault's current key, its epoch and namespace, which turn on encryption for an upload. */
type Vault = NonNullable<WorkerIn['vault']> & { epoch: number }

/** The vault an upload into namespace ns goes to, if ns is a vault (throws while it is locked). */
async function vaultOf(ns: string): Promise<Vault | undefined> {
  let ring = await keyring(ns)
  if (ring?.rotationRequired) {
    // A member left: rotate now (needs owner or editor; a viewer cannot upload anyway).
    await rotateVault(ns, true).catch(() => {})
    ring = await keyring(ns, true)
  }
  const key = ring?.keys.get(ring.epoch)
  return ring && key ? { key, namespaceId: ns, epoch: ring.epoch } : undefined
}

function hashInWorker(file: File, signal: AbortSignal, vault?: Vault) {
  return new Promise<WorkerChunk[]>((resolve, reject) => {
    const worker = new Worker(new URL('./upload.worker.ts', import.meta.url), {
      type: 'module',
    })
    const chunks: WorkerChunk[] = []
    const stop = () => worker.terminate()
    signal.addEventListener('abort', () => {
      stop()
      reject(new DOMException('cancelled', 'AbortError'))
    })
    worker.onmessage = (e: MessageEvent<WorkerOut>) => {
      if (e.data.type === 'chunk') return void chunks.push(e.data.chunk)
      stop()
      if (e.data.type === 'done') resolve(chunks)
      else reject(new Error(e.data.message))
    }
    worker.onerror = (e) => {
      stop()
      reject(new Error(e.message))
    }
    worker.postMessage({ file, vault } satisfies WorkerIn)
  })
}

type Missing = { hash: string; url: string; headers: Record<string, string> }

/** PUTs the missing chunks (4 at a time) and commits. Shared by new and resumed uploads. */
async function sendAndCommit(
  job: Job,
  file: File,
  chunks: WorkerChunk[],
  sessionId: string,
  missing: Missing[],
  signal: AbortSignal,
  vault?: Vault,
) {
  const byHash = new Map(chunks.map((c) => [c.hash, c]))
  const missingBytes = missing.reduce(
    (n, m) => n + (byHash.get(m.hash)?.length ?? 0),
    0,
  )
  let sent = file.size - missingBytes // chunks the server already has count as sent
  update(job.id, { status: 'uploading', sent })
  await pool(missing, 4, async (m) => {
    const c = byHash.get(m.hash)
    if (!c) throw new Error('server asked for a chunk this file does not have')
    let body: Blob | Uint8Array<ArrayBuffer> = file.slice(
      c.offset,
      c.offset + c.length,
    )
    if (vault) {
      // Encryption is deterministic (src/crypto/chunk.ts), so this is the object the checksum covers.
      const stored = await sealChunk(
        vault.key,
        vault.namespaceId,
        new Uint8Array(await body.arrayBuffer()),
        c.hash,
      )
      if (stored.length !== c.storedSize)
        throw new Error('encrypting a chunk gave a different result')
      body = stored as Uint8Array<ArrayBuffer>
    } else if (c.encoding === 'zstd') {
      const { stored } = await encodeChunk(
        new Uint8Array(await body.arrayBuffer()),
      )
      // The checksum the server signed was computed over these bytes in the worker.
      if (stored.length !== c.storedSize)
        throw new Error('compressing a chunk gave a different result')
      body = stored as Uint8Array<ArrayBuffer>
    }
    await fetchRetry(m.url, { method: 'PUT', headers: m.headers, body, signal })
    sent += c.length
    update(job.id, { sent })
  })
  update(job.id, { status: 'committing' })
  const res = await uploads.commitUpload({ sessionId }, { signal })
  await dropPending(sessionId)
  update(job.id, {
    status: 'done',
    sent: file.size,
    savedAs: res.conflictedCopy ? res.file?.name : undefined,
  })
}

/** Runs one job with cancel and error handling; body returns the session id once known. */
async function runJob(
  job: Job,
  body: (
    signal: AbortSignal,
    setSession: (id: string) => void,
  ) => Promise<void>,
) {
  const ctl = new AbortController()
  controllers.set(job.id, ctl)
  let sessionId = ''
  try {
    await body(ctl.signal, (id) => {
      sessionId = id
      activeSessions.add(id)
    })
  } catch (e) {
    if (ctl.signal.aborted) {
      update(job.id, { status: 'cancelled' })
      if (sessionId) {
        uploads.abortUpload({ sessionId }).catch(() => {})
        dropPending(sessionId)
      }
    } else {
      // The pending record stays, so a network failure can be resumed later.
      update(job.id, { status: 'error', error: errorText(e) ?? String(e) })
    }
  } finally {
    controllers.delete(job.id)
    activeSessions.delete(sessionId)
    queryClient.invalidateQueries({ queryKey: ['folder'] })
    listeners.forEach((l) => l()) // lets the resume banner re-check what is pending
  }
}

function addJob(file: File): Job {
  const job: Job = {
    id: crypto.randomUUID(),
    name: file.name,
    size: file.size,
    sent: 0,
    status: 'hashing',
  }
  jobs = [...jobs, job]
  listeners.forEach((l) => l())
  return job
}

/** Uploading a new version of an existing file instead of creating one. */
export type VersionTarget = { fileId: string; baseVersion: bigint }

function uploadOne(
  job: Job,
  file: File,
  parentId: string,
  target?: VersionTarget,
  namespaceId = '',
) {
  return runJob(job, async (signal, setSession) => {
    // After a key rotation the server refuses the old epoch: fetch the new keys and encrypt again. After a member
    // left it refuses every upload until the key is rotated: rotate (we are an owner or editor) and go again.
    for (let attempt = 0; ; attempt++) {
      let session = ''
      try {
        return await uploadAttempt(
          job,
          file,
          parentId,
          target,
          namespaceId,
          signal,
          (id) => setSession((session = id)),
        )
      } catch (e) {
        const reason = reasonOf(e)
        if (
          attempt >= 3 ||
          (reason !== ErrorReason.STALE_KEY_EPOCH &&
            reason !== ErrorReason.ROTATION_REQUIRED)
        )
          throw e
        if (session) {
          uploads.abortUpload({ sessionId: session }).catch(() => {})
          await dropPending(session)
        }
        if (reason === ErrorReason.ROTATION_REQUIRED)
          await rotateVault(namespaceId, true)
        await keyring(namespaceId, true)
        update(job.id, { status: 'hashing' })
      }
    }
  })
}

async function uploadAttempt(
  job: Job,
  file: File,
  parentId: string,
  target: VersionTarget | undefined,
  namespaceId: string,
  signal: AbortSignal,
  setSession: (id: string) => void,
) {
  const vault = await vaultOf(namespaceId)
  const chunks = await hashInWorker(file, signal, vault)
  const start = await uploads.startUpload(
    {
      namespaceId,
      parentId,
      name: file.name,
      ...target,
      size: BigInt(file.size),
      chunks: chunks.map((c) => ({
        hash: c.hash,
        size: BigInt(c.length),
        encoding: c.encoding,
        storedSize: BigInt(c.storedSize),
        checksumSha256: c.sha256,
      })),
      keyEpoch: vault?.epoch ?? 0,
      idempotencyKey: crypto.randomUUID(),
    },
    { signal },
  )
  setSession(start.sessionId)
  await savePending({
    sessionId: start.sessionId,
    name: file.name,
    size: file.size,
    lastModified: file.lastModified,
    parentId,
    namespaceId,
    chunks,
    expiresAt: Number(start.expiresAt?.seconds ?? 0n) * 1000,
  })
  await sendAndCommit(
    job,
    file,
    chunks,
    start.sessionId,
    start.missing,
    signal,
    vault,
  )
}

/** Uploads files one after another into parentId ('' = root of namespaceId, '' = the caller's own), or as a new version of target. */
export async function startUploads(
  files: File[],
  parentId: string,
  target?: VersionTarget,
  namespaceId = '',
) {
  const added = files.map((f) => ({ job: addJob(f), file: f }))
  for (const { job, file } of added) {
    await uploadOne(job, file, parentId, target, namespaceId)
    queryClient.invalidateQueries({ queryKey: ['versions'] })
  }
}

/**
 * Resumes an interrupted upload with the file the user picked again: it must be the same
 * file (size, modification time and every chunk hash), then only missing chunks are sent.
 */
export async function resumeUpload(p: Pending, file: File) {
  const job = addJob(file)
  await runJob(job, async (signal, setSession) => {
    setSession(p.sessionId)
    if (file.size !== p.size || file.lastModified !== p.lastModified)
      throw new Error(`That isn't the same file as “${p.name}”.`)
    const vault = await vaultOf(p.namespaceId ?? '')
    const chunks = await hashInWorker(file, signal, vault)
    if (
      chunks.length !== p.chunks.length ||
      chunks.some((c, i) => c.hash !== p.chunks[i].hash)
    )
      throw new Error(`That file changed since “${p.name}” started uploading.`)
    const s = await uploads.getUploadSession(
      { sessionId: p.sessionId },
      { signal },
    )
    if (s.status !== 'open') {
      await dropPending(p.sessionId)
      if (s.status === 'committed')
        return update(job.id, { status: 'done', sent: file.size })
      throw new Error('That upload expired; upload the file again.')
    }
    await sendAndCommit(
      job,
      file,
      chunks,
      p.sessionId,
      s.missing,
      signal,
      vault,
    )
  })
}
