import { files } from '../api'
import { blake3Hex } from './hashing'
import { fetchRetry, pool } from './uploads'

/** Downloads a version of a file (0 = current), verifying every chunk's BLAKE3 hash, and saves it. */
export async function downloadFile(fileId: string, versionNo = 0n) {
  const plan = await files.getDownloadPlan({ fileId, versionNo })
  const parts: Uint8Array<ArrayBuffer>[] = new Array(plan.chunks.length)
  await pool(
    plan.chunks.map((c, i) => ({ c, i })),
    4,
    async ({ c, i }) => {
      if (c.encoding !== 'raw')
        throw new Error(`unsupported chunk encoding ${c.encoding}`) // zstd arrives in CP3
      const bytes = new Uint8Array(
        await (await fetchRetry(c.url, {})).arrayBuffer(),
      )
      if ((await blake3Hex(bytes)) !== c.hash)
        throw new Error('A downloaded chunk failed its integrity check.')
      parts[i] = bytes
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
