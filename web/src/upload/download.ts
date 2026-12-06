import { files } from '../api'
import { blake3Hex, decodeChunk } from './hashing'
import { fetchRetry, pool } from './uploads'

/** Downloads the current version of a file, verifying every chunk's BLAKE3 hash, and saves it. */
export async function downloadFile(fileId: string) {
  const plan = await files.getDownloadPlan({ fileId })
  const parts: Uint8Array<ArrayBuffer>[] = new Array(plan.chunks.length)
  await pool(
    plan.chunks.map((c, i) => ({ c, i })),
    4,
    async ({ c, i }) => {
      const res = await fetchRetry(c.url, {})
      // The object's own header is authoritative: it was set by whichever client stored it.
      const enc = res.headers.get('x-amz-meta-enc') ?? c.encoding
      const bytes = await decodeChunk(
        new Uint8Array(await res.arrayBuffer()),
        enc,
      )
      if ((await blake3Hex(bytes)) !== c.hash)
        throw new Error('A downloaded chunk failed its integrity check.')
      parts[i] = bytes as Uint8Array<ArrayBuffer>
    },
  )
  // shortcut: assembles the whole file in memory; stream to disk (File System Access API / service worker) for very large files later
  const url = URL.createObjectURL(new Blob(parts))
  const a = document.createElement('a')
  a.href = url
  a.download = plan.file?.name ?? 'download'
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 60_000)
}
