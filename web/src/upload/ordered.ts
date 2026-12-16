/** Yields fn's results in input order with at most n calls in flight, so memory stays at about n results. */
export async function* orderedMap<T, R>(
  items: T[],
  n: number,
  fn: (item: T, index: number) => Promise<R>,
): AsyncGenerator<R> {
  const inflight: Promise<R>[] = []
  let next = 0
  while (next < items.length || inflight.length > 0) {
    while (next < items.length && inflight.length < n) {
      const p = fn(items[next], next)
      p.catch(() => {}) // a failure is reported when its turn comes; later ones must not go unhandled
      inflight.push(p)
      next++
    }
    yield await inflight.shift()!
  }
}

/** The part of FileSystemWritableFileStream that streamTo uses. */
export interface Sink {
  write(data: Uint8Array<ArrayBuffer>): Promise<void>
  close(): Promise<void>
  abort(): Promise<void>
}

/** Writes every part to sink in order, then closes it; on any failure aborts it (nothing partial is kept) and rethrows. */
export async function streamTo(
  sink: Sink,
  parts: AsyncIterable<Uint8Array<ArrayBuffer>>,
) {
  try {
    for await (const part of parts) await sink.write(part)
    await sink.close()
  } catch (e) {
    await sink.abort().catch(() => {})
    throw e
  }
}
