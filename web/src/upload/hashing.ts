// The single binding between upload/download code and the WASM modules built from Go
// with TinyGo: the chunker (pkg/chunker) and zstd (pkg/compress).
import { loadChunker, type ChunkInfo } from '../chunker/chunker'
import { loadZstd } from '../chunker/zstd'

export type { ChunkInfo }

let chunker: ReturnType<typeof loadChunker> | undefined
let zstd: ReturnType<typeof loadZstd> | undefined
// Loaded on first use so pages without uploads never fetch the modules.
const get = () =>
  (chunker ??= loadChunker(`${import.meta.env.BASE_URL}chunker.wasm`))
const getZstd = () =>
  (zstd ??= loadZstd(`${import.meta.env.BASE_URL}zstd.wasm`))

/** The bytes to store for a chunk and their encoding (zstd only when it saves at least 5%). */
export async function encodeChunk(
  chunk: Uint8Array,
): Promise<{ stored: Uint8Array; encoding: 'raw' | 'zstd' }> {
  const z = (await getZstd()).encode(chunk)
  return z
    ? { stored: z, encoding: 'zstd' }
    : { stored: chunk, encoding: 'raw' }
}

/** Reverses encodeChunk for a downloaded object. */
export async function decodeChunk(
  data: Uint8Array,
  encoding: string,
): Promise<Uint8Array> {
  if (encoding === 'raw') return data
  if (encoding !== 'zstd') throw new Error(`unknown chunk encoding ${encoding}`)
  return (await getZstd()).decode(data)
}

/** Chunks and BLAKE3-hashes a file the same way the desktop client does; resolves to its content hash. */
export async function chunkFile(
  file: Blob,
  onChunk: (c: ChunkInfo) => void,
  vaultKey?: Uint8Array,
): Promise<string> {
  return (await get()).chunkFile(file, onChunk, vaultKey)
}

/** BLAKE3 of data keyed with a vault key (a vault chunk's ID is this over its plaintext). */
export async function keyedHash(
  key: Uint8Array,
  data: Uint8Array,
): Promise<Uint8Array> {
  return (await get()).keyedHash(key, data)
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
