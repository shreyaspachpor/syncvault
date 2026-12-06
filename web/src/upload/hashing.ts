// The single binding between upload/download code and the WASM chunker (pkg/chunker via TinyGo).
import { loadChunker, type ChunkInfo } from '../chunker/chunker'

export type { ChunkInfo }

let chunker: ReturnType<typeof loadChunker> | undefined
// Loaded on first use so pages without uploads never fetch the module.
const get = () =>
  (chunker ??= loadChunker(`${import.meta.env.BASE_URL}chunker.wasm`))

/** Chunks and BLAKE3-hashes a file the same way the desktop client does; resolves to its content hash. */
export async function chunkFile(
  file: Blob,
  onChunk: (c: ChunkInfo) => void,
): Promise<string> {
  return (await get()).chunkFile(file, onChunk)
}

/** BLAKE3 hex of bytes, to verify downloaded chunks. */
export async function blake3Hex(data: Uint8Array): Promise<string> {
  const ex = (await get()).exports
  // Synchronous from here on, so concurrent callers can't interleave on the shared buffer.
  const out = ex.alloc(32 + data.length)
  new Uint8Array(ex.memory.buffer).set(data, out + 32)
  ex.hash(out + 32, data.length, out)
  return Array.from(new Uint8Array(ex.memory.buffer, out, 32), (b) =>
    b.toString(16).padStart(2, '0'),
  ).join('')
}
