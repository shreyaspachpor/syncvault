// Golden vectors: the TinyGo WASM chunker must reproduce pkg/chunker/testdata/golden.json
// exactly, through the same streaming code the browser uses. Run: npm run test:wasm
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { loadChunker } from './chunker.ts'

const root = new URL('../../../', import.meta.url)
const wasm = readFileSync(new URL('web/public/chunker.wasm', root))
// Seeds are uint64: read them from the JSON source text so they keep full precision.
const vectors = JSON.parse(
  readFileSync(new URL('pkg/chunker/testdata/golden.json', root), 'utf8'),
  (key, value, ctx) => (key === 'seed' ? BigInt(ctx.source) : value),
)

for (const v of vectors) {
  test(`golden ${v.name}`, async () => {
    const c = await loadChunker(wasm)
    const ex = c.exports
    const p = ex.alloc(v.size)
    ex.golden_input(
      Number(v.seed & 0xffffffffn),
      Number(v.seed >> 32n),
      v.size,
      p,
    )
    const input = new Uint8Array(ex.memory.buffer).slice(p, p + v.size)

    // Feed odd-sized pieces so window refills happen mid-chunk, as with real files.
    const piece = (3 << 20) + 7
    let pos = 0
    const chunks = []
    const contentHash = await c.chunkStream(
      async () => {
        if (pos >= input.length) return null
        const b = input.subarray(pos, pos + piece)
        pos += b.length
        return b
      },
      (ch) => chunks.push(ch),
    )
    assert.deepEqual(chunks, v.chunks)
    assert.equal(contentHash, v.content_hash)
  })
}
