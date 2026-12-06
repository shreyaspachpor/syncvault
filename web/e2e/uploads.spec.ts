import { expect, test, type Page, type Request } from '@playwright/test'
import { randomBytes } from 'node:crypto'
import { readFile, writeFile } from 'node:fs/promises'
import { signUpWithPassword } from './helpers'

const row = (page: Page, name: string) =>
  page.getByRole('row', { name, exact: true })

const isChunkPut = (r: Request) =>
  r.method() === 'PUT' && r.url().includes('/syncvault-chunks/')

async function downloadBytes(page: Page, name: string) {
  await row(page, name).getByLabel(`Select ${name}`).check()
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    page.getByRole('button', { name: 'Download' }).click(),
  ])
  return readFile(await download.path())
}

test('a compressible file is stored zstd and downloads byte-identical', async ({
  page,
}) => {
  await signUpWithPassword(page)
  const text = Buffer.from('syncvault keeps folders in sync. '.repeat(100_000))
  const puts: Request[] = []
  page.on('request', (r) => isChunkPut(r) && puts.push(r))

  await page.getByLabel('Upload files').setInputFiles({
    name: 'notes.txt',
    mimeType: 'text/plain',
    buffer: text,
  })
  await expect(row(page, 'notes.txt')).toBeVisible()

  expect(puts.length).toBeGreaterThan(0)
  for (const r of puts) expect(r.headers()['x-amz-meta-enc']).toBe('zstd')
  const stored = puts.reduce((n, r) => n + (r.postDataBuffer()?.length ?? 0), 0)
  expect(stored).toBeLessThan(text.length / 10)

  expect((await downloadBytes(page, 'notes.txt')).equals(text)).toBe(true)
})

test('an upload interrupted by a reload resumes with only the missing chunks', async ({
  page,
}, testInfo) => {
  await signUpWithPassword(page)
  const data = randomBytes(10 * 1024 * 1024) // incompressible: several raw chunks
  const path = testInfo.outputPath('resume.bin')
  await writeFile(path, data)

  // Let two chunk PUTs through, then hold the rest so the reload interrupts the upload.
  // The route stays installed through the reload: the navigation cancels the held
  // requests (unrouting first would release them to the server).
  const ALLOWED = 2
  let letThrough = 0
  let finished = 0
  let reloaded = false
  page.on('requestfinished', (r) => isChunkPut(r) && finished++)
  await page.route('**/syncvault-chunks/**', (route) => {
    if (reloaded || route.request().method() !== 'PUT') return route.continue()
    if (letThrough < ALLOWED) {
      letThrough++
      return route.continue()
    }
    // Never answered: the request stays pending until the page reloads.
  })
  const started = page.waitForResponse((r) =>
    r.url().endsWith('/syncvault.v1.UploadService/StartUpload'),
  )
  await page.getByLabel('Upload files').setInputFiles(path)
  const total: number = (await (await started).json()).missing.length
  expect(total).toBeGreaterThan(ALLOWED + 1)
  await expect.poll(() => finished).toBe(ALLOWED)

  await page.reload()
  reloaded = true
  const banner = page.getByRole('region', { name: 'Interrupted uploads' })
  await expect(banner).toContainText('Resume 1 interrupted upload')

  const resumed: Request[] = []
  page.on('request', (r) => isChunkPut(r) && resumed.push(r))
  await banner.getByLabel('Choose resume.bin to resume').setInputFiles(path)
  await expect(row(page, 'resume.bin')).toBeVisible()
  await expect(banner).toBeHidden()
  expect(resumed.length).toBe(total - ALLOWED)

  expect((await downloadBytes(page, 'resume.bin')).equals(data)).toBe(true)
})
