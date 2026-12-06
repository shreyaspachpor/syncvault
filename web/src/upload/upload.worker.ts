// Chunks, BLAKE3-hashes and SHA-256-checksums a file off the main thread.
// Out: {type:'chunk', chunk} per chunk, then {type:'done'} or {type:'error', message}.
import { chunkFile, type ChunkInfo } from './hashing'

export type WorkerChunk = ChunkInfo & { sha256: string }
export type WorkerOut =
  | { type: 'chunk'; chunk: WorkerChunk }
  | { type: 'done' }
  | { type: 'error'; message: string }

const post = (m: WorkerOut) => self.postMessage(m)

self.onmessage = async (e: MessageEvent<{ file: Blob }>) => {
  const file = e.data.file
  try {
    const chunks: ChunkInfo[] = []
    await chunkFile(file, (c) => chunks.push(c))
    for (const c of chunks) {
      const bytes = await file
        .slice(c.offset, c.offset + c.length)
        .arrayBuffer()
      const digest = new Uint8Array(
        await crypto.subtle.digest('SHA-256', bytes),
      )
      post({
        type: 'chunk',
        chunk: { ...c, sha256: btoa(String.fromCharCode(...digest)) },
      })
    }
    post({ type: 'done' })
  } catch (err) {
    post({ type: 'error', message: String(err) })
  }
}
