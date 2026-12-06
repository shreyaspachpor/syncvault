// Browser/Node wrapper around the TinyGo build of pkg/compress (pkg/wasm/zstd), so the
// web app compresses and decompresses chunks with exactly the Go rules: zstd only when
// it saves at least 5%, decoded output bounded to chunker.MaxSize.

type Exports = {
  memory: WebAssembly.Memory
  _initialize(): void
  alloc(size: number): number
  out_ptr(): number
  encode(ptr: number, n: number): number
  decode(ptr: number, n: number): number
}

const FAILED = 0xffffffff
// The module is built with -gc=leaking (TinyGo's conservative GC paused for seconds on
// klauspost's per-call allocations), so a fresh instance replaces it past this size.
const RECYCLE_BYTES = 256 << 20

export async function loadZstd(wasm: BufferSource | URL | string) {
  const module =
    typeof wasm === 'string' || wasm instanceof URL
      ? await WebAssembly.compileStreaming(fetch(wasm))
      : await WebAssembly.compile(wasm)
  let ex: Exports | undefined

  function instance(): Exports {
    if (!ex || ex.memory.buffer.byteLength > RECYCLE_BYTES) {
      ex = new WebAssembly.Instance(module, {}).exports as unknown as Exports
      ex._initialize()
    }
    return ex
  }

  function run(op: 'encode' | 'decode', data: Uint8Array): Uint8Array | null {
    const e = instance()
    const p = e.alloc(data.length)
    new Uint8Array(e.memory.buffer).set(data, p)
    const n = e[op](p, data.length) >>> 0
    if (op === 'encode' && n === 0) return null
    if (n === FAILED)
      throw new Error('zstd: corrupt chunk or larger than 4 MiB')
    const out = e.out_ptr()
    return new Uint8Array(e.memory.buffer).slice(out, out + n)
  }

  return {
    /** The zstd bytes when they save at least 5%, else null (store the chunk raw). */
    encode: (chunk: Uint8Array) => run('encode', chunk),
    /** Decompresses a zstd chunk; throws on corrupt data or output over 4 MiB. */
    decode: (data: Uint8Array) => run('decode', data) as Uint8Array,
  }
}
