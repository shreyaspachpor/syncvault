// The streaming-download pipeline: ordered output, bounded concurrency, abort on failure. Run: npm run test:stream
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { orderedMap, streamTo } from './ordered.ts'

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

test('results come out in order with at most n in flight', async () => {
  let live = 0
  let peak = 0
  const items = Array.from({ length: 20 }, (_, i) => i)
  const out = []
  for await (const v of orderedMap(items, 4, async (i) => {
    peak = Math.max(peak, ++live)
    await sleep(((i * 7) % 5) * 3) // finish out of order
    live--
    return i * 2
  }))
    out.push(v)
  assert.deepEqual(
    out,
    items.map((i) => i * 2),
  )
  assert.equal(peak, 4)
})

function sink() {
  const s = { got: [], closed: false, aborted: false }
  s.write = async (d) => void s.got.push(d)
  s.close = async () => void (s.closed = true)
  s.abort = async () => void (s.aborted = true)
  return s
}

test('streamTo writes every part in order and closes', async () => {
  const s = sink()
  const parts = orderedMap([3, 1, 2], 2, async (i) => {
    await sleep(i * 5)
    return Uint8Array.of(i)
  })
  await streamTo(s, parts)
  assert.deepEqual(
    s.got.map((p) => p[0]),
    [3, 1, 2],
  )
  assert.ok(s.closed && !s.aborted)
})

test('a failing chunk aborts the sink and rethrows', async () => {
  const s = sink()
  const parts = orderedMap([1, 2, 3], 3, async (i) => {
    if (i === 2) throw new Error('chunk 2 failed')
    return Uint8Array.of(i)
  })
  await assert.rejects(streamTo(s, parts), /chunk 2 failed/)
  assert.ok(s.aborted && !s.closed)
  assert.equal(s.got.length, 1)
})
