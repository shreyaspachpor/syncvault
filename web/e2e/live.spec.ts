import { expect, test, type Page } from '@playwright/test'
import { logIn, PASSWORD, signUpWithPassword } from './helpers'

// CP5: another tab or device changing files shows up without a reload (spec: within 5 s).
const LIVE = { timeout: 5_000 }

const row = (page: Page, name: string) =>
  page.getByRole('row', { name, exact: true })

async function changeEverything(b: Page, watcher: Page) {
  await b.getByRole('button', { name: 'New folder' }).click()
  await b.getByLabel('Name', { exact: true }).fill('From B')
  await b.getByRole('button', { name: 'Create' }).click()
  await expect(row(watcher, 'From B')).toBeVisible(LIVE)

  await b.getByLabel('Upload files').setInputFiles({
    name: 'live.txt',
    mimeType: 'text/plain',
    buffer: Buffer.from('live bytes'),
  })
  await expect(row(watcher, 'live.txt')).toBeVisible(LIVE)

  await row(b, 'live.txt').getByLabel('Select live.txt').check()
  await b.getByRole('button', { name: 'Rename' }).click()
  await b.getByLabel('Name', { exact: true }).fill('renamed.txt')
  await b.getByRole('button', { name: 'Save' }).click()
  await expect(row(watcher, 'renamed.txt')).toBeVisible(LIVE)
  await expect(row(watcher, 'live.txt')).toBeHidden(LIVE)

  await row(b, 'renamed.txt').getByLabel('Select renamed.txt').check()
  await b.getByRole('button', { name: 'Delete', exact: true }).click()
  await b.getByRole('dialog').getByRole('button', { name: 'Delete' }).click()
  await expect(row(watcher, 'renamed.txt')).toBeHidden(LIVE)
}

test('another tab’s changes appear live', async ({ context, page }) => {
  await signUpWithPassword(page)
  await expect(page.getByText('Live', { exact: true })).toBeVisible()
  const tabB = await context.newPage()
  await tabB.goto('/')
  await expect(tabB.getByRole('heading', { name: 'Files' })).toBeVisible()
  await changeEverything(tabB, page)
})

test('another device’s changes appear live', async ({ browser, page }) => {
  const email = await signUpWithPassword(page)
  await expect(page.getByText('Live', { exact: true })).toBeVisible()
  const other = await browser.newContext()
  const deviceB = await other.newPage()
  await logIn(deviceB, email, PASSWORD)
  await expect(deviceB.getByRole('heading', { name: 'Files' })).toBeVisible()
  await changeEverything(deviceB, page)
  await other.close()
})
