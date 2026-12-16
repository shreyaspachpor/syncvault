// Chunks, BLAKE3-hashes, compresses (zstd when it saves at least 5%) and SHA-256-checksums
// the stored bytes of a file off the main thread. For a vault (a key and namespace ID are sent with the file),
// chunk IDs are keyed with the vault key and the stored bytes are the encrypted chunk (src/crypto/chunk.ts). The compressed bytes are not kept:
// uploads re-encode the chunks the server is missing (the encoder is deterministic).
// Out: {type:'chunk', chunk} per chunk, then {type:'done'} or {type:'error', message}.
import { sealChunk } from '../crypto/chunk'
import { OVERHEAD } from '../crypto/sodium'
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

export type WorkerIn = {
  file: Blob
  vault?: { key: Uint8Array; namespaceId: string }
}

self.onmessage = async (e: MessageEvent<WorkerIn>) => {
  const { file, vault } = e.data
  try {
    const chunks: ChunkInfo[] = []
    await chunkFile(file, (c) => chunks.push(c), vault?.key)
    for (const c of chunks) {
      const bytes = new Uint8Array(
        await file.slice(c.offset, c.offset + c.length).arrayBuffer(),
      )
      const { stored, encoding } = vault
        ? {
            stored: await sealChunk(
              vault.key,
              vault.namespaceId,
              bytes,
              c.hash,
            ),
            encoding: 'raw' as const,
          }
        : await encodeChunk(bytes)
      if (vault && stored.length !== bytes.length + OVERHEAD)
        throw new Error('encryption produced an unexpected size')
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
