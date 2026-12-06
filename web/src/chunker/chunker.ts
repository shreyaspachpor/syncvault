// Browser/Node wrapper around the TinyGo build of pkg/chunker (pkg/wasm). Chunk
// boundaries and hashes come from Go, so they match the desktop client byte for byte.

export type ChunkInfo = { offset: number; length: number; hash: string }

type Exports = {
  memory: WebAssembly.Memory
  _initialize(): void
  alloc(size: number): number
  max_size(): number
  cut(ptr: number, n: number): number
  hash(ptr: number, n: number, out: number): void
  content_hash(ptr: number, count: number, out: number): void
  golden_input(seedLo: number, seedHi: number, size: number, out: number): void
}

const HASH = 32
const READ_BLOCK = 8 << 20

const hex = (b: Uint8Array) =>
  Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('')

function concat(a: Uint8Array, b: Uint8Array): Uint8Array {
  if (a.length === 0) return b
  const c = new Uint8Array(a.length + b.length)
  c.set(a)
  c.set(b, a.length)
  return c
}

export async function loadChunker(wasm: BufferSource | URL | string) {
  const { instance } =
    typeof wasm === 'string' || wasm instanceof URL
      ? await WebAssembly.instantiateStreaming(fetch(wasm), {})
      : await WebAssembly.instantiate(wasm, {})
  const ex = instance.exports as unknown as Exports
  ex._initialize()
  const max = ex.max_size()
  const mem = () => new Uint8Array(ex.memory.buffer)

  /** Chunks the stream returned by read (null = end) and resolves to the content hash. */
  async function chunkStream(
    read: () => Promise<Uint8Array | null>,
    onChunk: (c: ChunkInfo) => void,
  ): Promise<string> {
    const out = ex.alloc(HASH + max) // [32-byte hash output][MaxSize window]
    const win = out + HASH
    const hashes: Uint8Array[] = []
    let pending: Uint8Array = new Uint8Array(0)
    let eof = false
    let offset = 0
    for (;;) {
      // chunker.Cut needs MaxSize bytes (or everything left) to cut where Go's Split does.
      while (!eof && pending.length < max) {
        const next = await read()
        if (next === null) eof = true
        else pending = concat(pending, next)
      }
      if (pending.length === 0) break
      const n0 = Math.min(pending.length, max)
      mem().set(pending.subarray(0, n0), win)
      const n = ex.cut(win, n0)
      ex.hash(win, n, out)
      const h = mem().slice(out, out + HASH)
      hashes.push(h)
      onChunk({ offset, length: n, hash: hex(h) })
      offset += n
      pending = pending.subarray(n)
    }
    const p = ex.alloc(HASH + hashes.length * HASH)
    const m = mem()
    hashes.forEach((h, i) => m.set(h, p + HASH + i * HASH))
    ex.content_hash(p + HASH, hashes.length, p)
    return hex(mem().slice(p, p + HASH))
  }

  /** Chunks a File or Blob without loading it into memory at once. */
  function chunkFile(file: Blob, onChunk: (c: ChunkInfo) => void) {
    let pos = 0
    return chunkStream(async () => {
      if (pos >= file.size) return null
      const block = new Uint8Array(
        await file.slice(pos, pos + READ_BLOCK).arrayBuffer(),
      )
      pos += block.length
      return block
    }, onChunk)
  }

  return { maxSize: max, chunkStream, chunkFile, exports: ex }
}
