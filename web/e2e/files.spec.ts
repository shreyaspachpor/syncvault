import { expect, test, type Page } from '@playwright/test'
import { randomBytes } from 'node:crypto'
import { readFile } from 'node:fs/promises'
import { signUpWithPassword } from './helpers'

const row = (page: Page, name: string) =>
  page.getByRole('row', { name, exact: true })

async function select(page: Page, name: string) {
  await row(page, name).getByLabel(`Select ${name}`).check()
}

async function newFolder(page: Page, name: string) {
  await page.getByRole('button', { name: 'New folder' }).click()
  await page.getByLabel('Name', { exact: true }).fill(name)
  await page.getByRole('button', { name: 'Create' }).click()
}

async function upload(
  page: Page,
  ...files: { name: string; buffer: Buffer }[]
) {
  await page
    .getByLabel('Upload files')
    .setInputFiles(
      files.map((f) => ({ ...f, mimeType: 'application/octet-stream' })),
    )
  for (const f of files) await expect(row(page, f.name)).toBeVisible()
}

test('folders: create, breadcrumbs, case-only clash, move, rename, delete', async ({
  page,
}) => {
  await signUpWithPassword(page)
  await newFolder(page, 'Docs')
  await expect(row(page, 'Docs')).toBeVisible()

  await newFolder(page, 'docs')
  await expect(page.getByRole('dialog').getByRole('alert')).toContainText(
    'already here',
  )
  await page.getByRole('button', { name: 'Cancel' }).click()

  await row(page, 'Docs').getByRole('link', { name: 'Docs' }).click()
  const crumbs = page.getByRole('navigation', { name: 'Breadcrumb' })
  await expect(crumbs.getByText('Docs')).toHaveAttribute('aria-current', 'page')
  await expect(page.getByText('This folder is empty')).toBeVisible()
  await crumbs.getByRole('link', { name: 'My files' }).click()
  // Wait for the root to render, so the upload goes to its input, not the old page's.
  await expect(page.getByText('This folder is empty')).toBeHidden()
  await expect(row(page, 'Docs')).toBeVisible()

  await upload(page, { name: 'a.txt', buffer: Buffer.from('hello') })
  await select(page, 'a.txt')
  await page.getByRole('button', { name: 'Move', exact: true }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByRole('button', { name: /Docs/ }).click()
  await dialog.getByRole('button', { name: 'Move here' }).click()
  await expect(row(page, 'a.txt')).toBeHidden()

  await row(page, 'Docs').getByRole('link', { name: 'Docs' }).click()
  await select(page, 'a.txt')
  await page.getByRole('button', { name: 'Rename' }).click()
  await page.getByLabel('Name', { exact: true }).fill('b.txt')
  await page.getByRole('button', { name: 'Save' }).click()
  await expect(row(page, 'b.txt')).toBeVisible()

  await select(page, 'b.txt')
  await page.getByRole('button', { name: 'Delete', exact: true }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Delete' }).click()
  await expect(page.getByText('This folder is empty')).toBeVisible()
})

test('upload via picker and drag-and-drop, then download matches', async ({
  page,
}) => {
  await signUpWithPassword(page)
  const big = randomBytes(5 * 1024 * 1024 + 123) // more than one 4 MiB max chunk
  await upload(
    page,
    { name: 'big.bin', buffer: big },
    { name: 'two.txt', buffer: Buffer.from('second file') },
  )

  const dt = await page.evaluateHandle(() => {
    const d = new DataTransfer()
    d.items.add(
      new File(['dropped bytes'], 'dropped.txt', { type: 'text/plain' }),
    )
    return d
  })
  await page.dispatchEvent('body', 'drop', { dataTransfer: dt })
  await expect(row(page, 'dropped.txt')).toBeVisible()

  await select(page, 'big.bin')
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    page.getByRole('button', { name: 'Download' }).click(),
  ])
  expect(download.suggestedFilename()).toBe('big.bin')
  const got = await readFile(await download.path())
  expect(got.equals(big)).toBe(true)
})

test('uploading a name that is taken saves a conflicted copy', async ({
  page,
}) => {
  await signUpWithPassword(page)
  await upload(page, { name: 'same.txt', buffer: Buffer.from('first') })
  await page.getByLabel('Upload files').setInputFiles({
    name: 'same.txt',
    mimeType: 'text/plain',
    buffer: Buffer.from('second'),
  })
  await expect(page.getByText(/saved as “same \(conflicted copy/)).toBeVisible()
  await expect(
    page.getByRole('row', { name: /^same \(conflicted copy/ }),
  ).toBeVisible()
  await expect(row(page, 'same.txt')).toBeVisible()
})
