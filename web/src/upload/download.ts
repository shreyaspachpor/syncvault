import { files } from '../api'
import { keyring, openVaultChunk } from '../crypto/keys'
import { blake3Hex, decodeChunk } from './hashing'
import { orderedMap, streamTo, type Sink } from './ordered'
import { fetchRetry, pool } from './uploads'

/**
 * Vault files of at least streamMin bytes are decrypted chunk by chunk straight into a file the user picks
 * (File System Access API), so memory stays at a few chunks. Where that API is missing, a vault file is held
 * in memory for a normal browser download, up to blobMax; larger ones are refused. Non-vault files keep the
 * plain in-memory path. (A mutable object so tests can lower the threshold.)
 */
export const limits = { streamMin: 64 << 20, blobMax: 1 << 30 }

type Picker = (o: { suggestedName: string }) => Promise<{
  createWritable(): Promise<Sink>
}>

const TOO_BIG =
  'This browser cannot save a file this large without holding it in memory. Use the SyncVault desktop client, or a Chromium-based browser, to download it.'

/** Downloads a version of a file (0 = current), verifying every chunk's BLAKE3 hash (decrypting vault chunks), and saves it. */
export async function downloadFile(fileId: string, versionNo = 0n) {
  const plan = await files.getDownloadPlan({ fileId, versionNo })
  const ns = plan.file?.namespaceId ?? ''
  const name = plan.file?.name ?? 'download'
  const ring = await keyring(ns) // undefined unless the file is in a vault

  const chunkBytes = async (c: (typeof plan.chunks)[number]) => {
    const res = await fetchRetry(c.url, {})
    if (ring) {
      return (await openVaultChunk(
        ns,
        ring,
        new Uint8Array(await res.arrayBuffer()),
        c.hash,
      )) as Uint8Array<ArrayBuffer>
    }
    // The object's own header is authoritative: it was set by whichever client stored it.
    const enc = res.headers.get('x-amz-meta-enc') ?? c.encoding
    const bytes = await decodeChunk(
      new Uint8Array(await res.arrayBuffer()),
      enc,
    )
    if ((await blake3Hex(bytes)) !== c.hash)
      throw new Error('A downloaded chunk failed its integrity check.')
    return bytes as Uint8Array<ArrayBuffer>
  }

  if (ring) {
    const size = plan.chunks.reduce((s, c) => s + Number(c.length), 0)
    if (size >= limits.streamMin) {
      const pick = (window as unknown as { showSaveFilePicker?: Picker })
        .showSaveFilePicker
      let handle: Awaited<ReturnType<Picker>> | undefined
      if (pick) {
        try {
          handle = await pick.call(window, { suggestedName: name })
        } catch (e) {
          if (e instanceof DOMException && e.name === 'AbortError') return // the user cancelled
          // Otherwise (e.g. the click's permission to open the picker ran out) fall back below.
        }
      }
      if (handle) {
        await streamTo(
          await handle.createWritable(),
          orderedMap(plan.chunks, 4, chunkBytes),
        )
        return
      }
      if (size > limits.blobMax) throw new Error(TOO_BIG)
    }
  }

  const parts: Uint8Array<ArrayBuffer>[] = new Array(plan.chunks.length)
  await pool(
    plan.chunks.map((c, i) => ({ c, i })),
    4,
    async ({ c, i }) => {
      parts[i] = await chunkBytes(c)
    },
  )
  const url = URL.createObjectURL(new Blob(parts))
  const a = document.createElement('a')
  a.href = url
  a.download = name
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 60_000)
}
