// Records the README demo: sign up, upload a file, create a public link, open it as a visitor.
// Usage: E2E_BASE_URL=https://localhost:8443 node scripts/record-demo.mjs <out-dir>
// Then docs/media/make-gif.sh turns the video into docs/media/demo.gif.
import { chromium } from '@playwright/test'

const base = process.env.E2E_BASE_URL ?? 'http://localhost:5173'
const out = process.argv[2] ?? 'demo-video'
const size = { width: 1100, height: 640 }
const pause = (page, ms = 1200) => page.waitForTimeout(ms)

const browser = await chromium.launch()
const ctx = await browser.newContext({
  baseURL: base,
  ignoreHTTPSErrors: true,
  viewport: size,
  recordVideo: { dir: out, size },
})
const page = await ctx.newPage()

await page.goto('/signup')
await pause(page)
await page.getByRole('button', { name: 'Use a password instead' }).click()
await page
  .getByLabel('Email')
  .pressSequentially(`demo-${Date.now()}@example.com`, { delay: 40 })
await page
  .getByLabel('Display name')
  .pressSequentially('Ada Lovelace', { delay: 40 })
await page
  .getByLabel('Password')
  .pressSequentially('correct horse battery', { delay: 40 })
await page.getByRole('button', { name: 'Create account', exact: true }).click()
await page.getByRole('heading', { name: 'Files' }).waitFor()
await pause(page)

const notes = 'SyncVault demo\n'.repeat(2000)
await page.getByLabel('Upload files').setInputFiles({
  name: 'project-notes.txt',
  mimeType: 'text/plain',
  buffer: Buffer.from(notes),
})
await page.getByRole('row', { name: /project-notes\.txt/ }).waitFor()
await pause(page)

await page.getByLabel('Select project-notes.txt').check()
await pause(page, 600)
await page.getByRole('button', { name: 'Get link' }).click()
const dialog = page.getByRole('dialog')
await pause(page, 800)
await dialog
  .getByLabel('Password (optional)')
  .pressSequentially('open sesame', { delay: 60 })
await dialog.getByRole('button', { name: 'Create link' }).click()
const url = await dialog
  .getByRole('textbox', { name: 'Public link URL' })
  .inputValue()
await pause(page, 2000)

const visitor = await ctx.newPage()
await visitor.goto(url)
await pause(visitor, 1000)
await visitor
  .getByLabel(/password/i)
  .pressSequentially('open sesame', { delay: 60 })
await pause(visitor, 1800)

await ctx.close()
await browser.close()
