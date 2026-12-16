import { files } from '../api'
import { openChunk } from '../crypto/chunk'
import { vaultKey } from '../crypto/keys'
import { blake3Hex, decodeChunk } from './hashing'
import { fetchRetry, pool } from './uploads'

/** Downloads a version of a file (0 = current), verifying every chunk's BLAKE3 hash (decrypting vault chunks), and saves it. */
export async function downloadFile(fileId: string, versionNo = 0n) {
  const plan = await files.getDownloadPlan({ fileId, versionNo })
  const ns = plan.file?.namespaceId ?? ''
  const key = await vaultKey(ns) // undefined unless the file is in a vault
  const parts: Uint8Array<ArrayBuffer>[] = new Array(plan.chunks.length)
  await pool(
    plan.chunks.map((c, i) => ({ c, i })),
    4,
    async ({ c, i }) => {
      const res = await fetchRetry(c.url, {})
      if (key) {
        parts[i] = (await openChunk(
          key,
          ns,
          new Uint8Array(await res.arrayBuffer()),
          c.hash,
        )) as Uint8Array<ArrayBuffer>
        return
      }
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
