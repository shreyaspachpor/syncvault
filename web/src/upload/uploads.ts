import { useSyncExternalStore } from 'react'
import { errorText, queryClient, uploads } from '../api'
import type { WorkerChunk, WorkerOut } from './upload.worker'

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

function hashInWorker(file: File, signal: AbortSignal) {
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
    worker.postMessage({ file })
  })
}

/** Uploading a new version of an existing file instead of creating one. */
export type VersionTarget = { fileId: string; baseVersion: bigint }

async function uploadOne(
  job: Job,
  file: File,
  parentId: string,
  target?: VersionTarget,
) {
  const ctl = new AbortController()
  controllers.set(job.id, ctl)
  const { signal } = ctl
  let sessionId = ''
  try {
    const chunks = await hashInWorker(file, signal)
    const start = await uploads.startUpload(
      {
        parentId,
        name: file.name,
        ...target,
        size: BigInt(file.size),
        chunks: chunks.map((c) => ({
          hash: c.hash,
          size: BigInt(c.length),
          encoding: 'raw', // zstd per chunk arrives in CP3
          storedSize: BigInt(c.length),
          checksumSha256: c.sha256,
        })),
        idempotencyKey: crypto.randomUUID(),
      },
      { signal },
    )
    sessionId = start.sessionId
    const byHash = new Map(chunks.map((c) => [c.hash, c]))
    const missingBytes = start.missing.reduce(
      (n, m) => n + (byHash.get(m.hash)?.length ?? 0),
      0,
    )
    let sent = file.size - missingBytes // chunks the server already has count as sent
    update(job.id, { status: 'uploading', sent })
    await pool(start.missing, 4, async (m) => {
      const c = byHash.get(m.hash)
      if (!c)
        throw new Error('server asked for a chunk this file does not have')
      await fetchRetry(m.url, {
        method: 'PUT',
        headers: m.headers,
        body: file.slice(c.offset, c.offset + c.length),
        signal,
      })
      sent += c.length
      update(job.id, { sent })
    })
    update(job.id, { status: 'committing' })
    const res = await uploads.commitUpload({ sessionId }, { signal })
    update(job.id, {
      status: 'done',
      sent: file.size,
      savedAs: res.conflictedCopy ? res.file?.name : undefined,
    })
  } catch (e) {
    if (signal.aborted) {
      update(job.id, { status: 'cancelled' })
      if (sessionId) uploads.abortUpload({ sessionId }).catch(() => {})
    } else {
      update(job.id, { status: 'error', error: errorText(e) ?? String(e) })
    }
  } finally {
    controllers.delete(job.id)
  }
}

/** Uploads files one after another into parentId ('' = root of the caller's namespace), or as a new version of target. */
export async function startUploads(
  files: File[],
  parentId: string,
  target?: VersionTarget,
) {
  const added = files.map((f) => ({
    job: {
      id: crypto.randomUUID(),
      name: f.name,
      size: f.size,
      sent: 0,
      status: 'hashing' as const,
    },
    file: f,
  }))
  jobs = [...jobs, ...added.map((a) => a.job)]
  listeners.forEach((l) => l())
  for (const { job, file } of added) {
    await uploadOne(job, file, parentId, target)
    queryClient.invalidateQueries({ queryKey: ['folder'] })
    queryClient.invalidateQueries({ queryKey: ['versions'] })
  }
}
