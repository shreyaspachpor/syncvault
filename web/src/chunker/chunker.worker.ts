// Web Worker that chunks and hashes a file off the main thread.
// Messages out: {type:'chunk', chunk}, then {type:'done', contentHash} or {type:'error', message}.
import { loadChunker } from './chunker.ts'

const ready = loadChunker(`${import.meta.env.BASE_URL}chunker.wasm`)

self.onmessage = async (e: MessageEvent<{ file: Blob }>) => {
  try {
    const chunker = await ready
    const contentHash = await chunker.chunkFile(e.data.file, (chunk) =>
      self.postMessage({ type: 'chunk', chunk }),
    )
    self.postMessage({ type: 'done', contentHash })
  } catch (err) {
    self.postMessage({ type: 'error', message: String(err) })
  }
}
