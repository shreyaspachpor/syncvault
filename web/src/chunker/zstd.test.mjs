// Cross-check: the TinyGo zstd module must store exactly the bytes Go's pkg/compress
// stores (pinned in pkg/compress/testdata/vectors.json), so either side decodes the
// other's chunks, and it must decode them back. Run: npm run test:wasm
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { loadChunker } from './chunker.ts'
import { loadZstd } from './zstd.ts'

const root = new URL('../../../', import.meta.url)
const read = (p) => readFileSync(new URL(p, root))
const vectors = JSON.parse(
  read('pkg/compress/testdata/vectors.json'),
  (key, value, ctx) => (key === 'seed' ? BigInt(ctx.source) : value),
)

const chunker = await loadChunker(read('web/public/chunker.wasm'))
const zstd = await loadZstd(read('web/public/zstd.wasm'))
const ex = chunker.exports

function input(v) {
  if (v.text) {
    const t = new TextEncoder().encode(v.text)
    return Uint8Array.from({ length: v.size }, (_, i) => t[i % t.length])
  }
  const p = ex.alloc(v.size)
  ex.golden_input(
    Number(v.seed & 0xffffffffn),
    Number(v.seed >> 32n),
    v.size,
    p,
  )
  return new Uint8Array(ex.memory.buffer)
    .slice(p, p + v.size)
    .map((b) => b & v.mask)
}

function blake3(data) {
  const out = ex.alloc(32 + data.length)
  new Uint8Array(ex.memory.buffer).set(data, out + 32)
  ex.hash(out + 32, data.length, out)
  return Buffer.from(new Uint8Array(ex.memory.buffer, out, 32)).toString('hex')
}

for (const v of vectors) {
  test(`zstd ${v.name}`, () => {
    const plain = input(v)
    const z = zstd.encode(plain)
    const stored = z ?? plain
    assert.equal(z ? 'zstd' : 'raw', v.encoding)
    assert.equal(stored.length, v.stored_size)
    assert.equal(blake3(stored), v.stored_hash)
    if (z) assert.deepEqual(zstd.decode(z), plain)
  })
}

test('zstd rejects corrupt data', () => {
  assert.throws(() => zstd.decode(new Uint8Array([1, 2, 3, 4, 5])))
})

test('zstd stays usable across instance recycling', () => {
  const plain = input(vectors.find((v) => v.name === 'max-size'))
  for (let i = 0; i < 40; i++)
    assert.deepEqual(zstd.decode(zstd.encode(plain)), plain)
})
