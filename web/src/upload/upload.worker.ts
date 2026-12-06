// Chunks, BLAKE3-hashes, compresses (zstd when it saves at least 5%) and SHA-256-checksums
// the stored bytes of a file off the main thread. The compressed bytes are not kept:
// uploads re-encode the chunks the server is missing (the encoder is deterministic).
// Out: {type:'chunk', chunk} per chunk, then {type:'done'} or {type:'error', message}.
import { chunkFile, encodeChunk, type ChunkInfo } from './hashing'

export type WorkerChunk = ChunkInfo & {
  encoding: 'raw' | 'zstd'
  storedSize: number
  /** Base64 SHA-256 of the stored bytes. */
  sha256: string
}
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
      const bytes = new Uint8Array(
        await file.slice(c.offset, c.offset + c.length).arrayBuffer(),
      )
      const { stored, encoding } = await encodeChunk(bytes)
      const digest = new Uint8Array(
        await crypto.subtle.digest(
          'SHA-256',
          stored as Uint8Array<ArrayBuffer>,
        ),
      )
      post({
        type: 'chunk',
        chunk: {
          ...c,
          encoding,
          storedSize: stored.length,
          sha256: btoa(String.fromCharCode(...digest)),
        },
      })
    }
    post({ type: 'done' })
  } catch (err) {
    post({ type: 'error', message: String(err) })
  }
}
