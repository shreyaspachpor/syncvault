// Upload sessions in flight, kept in IndexedDB so an upload interrupted by a reload or a
// crash can resume: the user picks the same file again and only missing chunks are sent.
import type { WorkerChunk } from './upload.worker'

export type Pending = {
  sessionId: string
  name: string
  size: number
  lastModified: number
  parentId: string
  /** The namespace the upload goes to ('' = the user's root); absent in records from before vaults. */
  namespaceId?: string
  chunks: WorkerChunk[]
  /** Epoch ms; the server drops the session after this. */
  expiresAt: number
}

const STORE = 'uploads'

function db() {
  return new Promise<IDBDatabase>((resolve, reject) => {
    const req = indexedDB.open('syncvault', 1)
    req.onupgradeneeded = () =>
      req.result.createObjectStore(STORE, { keyPath: 'sessionId' })
    req.onsuccess = () => resolve(req.result)
    req.onerror = () => reject(req.error)
  })
}

async function tx<T>(
  mode: IDBTransactionMode,
  fn: (s: IDBObjectStore) => IDBRequest<T>,
): Promise<T> {
  const d = await db()
  return new Promise<T>((resolve, reject) => {
    const req = fn(d.transaction(STORE, mode).objectStore(STORE))
    req.onsuccess = () => resolve(req.result)
    req.onerror = () => reject(req.error)
  }).finally(() => d.close())
}

export const savePending = (p: Pending) =>
  tx('readwrite', (s) => s.put(p)).catch(() => {}) // resuming is a convenience; never fail an upload over it

export const dropPending = (sessionId: string) =>
  tx('readwrite', (s) => s.delete(sessionId)).catch(() => {})

/** Unexpired pending uploads; expired ones are removed. */
export async function listPending(): Promise<Pending[]> {
  const all = await tx<Pending[]>('readonly', (s) => s.getAll()).catch(
    () => [] as Pending[],
  )
  const now = Date.now()
  for (const p of all) if (p.expiresAt <= now) await dropPending(p.sessionId)
  return all.filter((p) => p.expiresAt > now)
}
