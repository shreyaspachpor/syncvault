import { expect, test, type Page } from '@playwright/test'
import { readFile } from 'node:fs/promises'
import { signUpWithPassword } from './helpers'

const row = (page: Page, name: string) =>
  page.getByRole('row', { name, exact: true })

async function select(page: Page, name: string) {
  await row(page, name).getByLabel(`Select ${name}`).check()
}

const uploadsDone = (page: Page, n: number) =>
  expect(
    page.getByRole('status').filter({ hasText: /^Uploaded$/ }),
  ).toHaveCount(n)

test('version history: new version, restore v1, download matches v1', async ({
  page,
}) => {
  await signUpWithPassword(page)
  await page.getByLabel('Upload files').setInputFiles({
    name: 'notes.txt',
    mimeType: 'text/plain',
    buffer: Buffer.from('version one'),
  })
  await expect(row(page, 'notes.txt')).toBeVisible()
  await uploadsDone(page, 1)

  await select(page, 'notes.txt')
  const [chooser] = await Promise.all([
    page.waitForEvent('filechooser'),
    page.getByRole('button', { name: 'Upload new version' }).click(),
  ])
  await chooser.setFiles({
    name: 'notes-edited.txt',
    mimeType: 'text/plain',
    buffer: Buffer.from('version two, longer'),
  })
  await uploadsDone(page, 2)
  // A new version keeps the file's name; no conflicted copy appears.
  await expect(page.getByRole('row')).toHaveCount(1)

  await page.getByRole('button', { name: 'Version history' }).click()
  const panel = page.getByRole('dialog', { name: 'Version history: notes.txt' })
  const versions = panel
    .getByRole('list', { name: 'Versions' })
    .getByRole('listitem')
  await expect(versions).toHaveCount(2)
  await expect(versions.first()).toContainText('Version 2')
  await expect(versions.first()).toContainText('Current')

  await panel.getByRole('button', { name: 'Restore version 1' }).click()
  await panel.getByRole('button', { name: 'Confirm restore' }).click()
  await expect(versions).toHaveCount(3)
  await expect(versions.first()).toContainText('Version 3')
  await expect(versions.first()).toContainText('Restored')

  const [download] = await Promise.all([
    page.waitForEvent('download'),
    panel.getByRole('button', { name: 'Download version 3' }).click(),
  ])
  const got = await readFile(await download.path())
  expect(got.toString()).toBe('version one')
})

test('trash: restore a folder with its child, then delete it forever', async ({
  page,
}) => {
  await signUpWithPassword(page)
  await page.getByRole('button', { name: 'New folder' }).click()
  await page.getByLabel('Name', { exact: true }).fill('Box')
  await page.getByRole('button', { name: 'Create' }).click()
  await row(page, 'Box').getByRole('link', { name: 'Box' }).click()
  await expect(page.getByText('This folder is empty')).toBeVisible()
  await page.getByLabel('Upload files').setInputFiles({
    name: 'inner.txt',
    mimeType: 'text/plain',
    buffer: Buffer.from('inside'),
  })
  await expect(row(page, 'inner.txt')).toBeVisible()
  await page.getByRole('link', { name: 'My files' }).click()

  const deleteBox = async () => {
    await select(page, 'Box')
    await page.getByRole('button', { name: 'Delete', exact: true }).click()
    await page
      .getByRole('dialog')
      .getByRole('button', { name: 'Delete' })
      .click()
    await expect(row(page, 'Box')).toBeHidden()
  }
  await deleteBox()

  await page.getByRole('link', { name: 'Trash' }).click()
  const trash = page.getByRole('list', { name: 'Deleted items' })
  // Only the top-level item is listed, not the file deleted with it.
  await expect(trash.getByRole('listitem')).toHaveCount(1)
  await expect(trash.getByRole('listitem', { name: 'Box' })).toContainText(
    '30 days left',
  )
  await page.getByRole('button', { name: 'Restore Box' }).click()
  await expect(page.getByText('Trash is empty.')).toBeVisible()

  await page.getByRole('link', { name: 'Files', exact: true }).click()
  await row(page, 'Box').getByRole('link', { name: 'Box' }).click()
  await expect(row(page, 'inner.txt')).toBeVisible()
  await page.getByRole('link', { name: 'My files' }).click()
  await deleteBox()

  await page.getByRole('link', { name: 'Trash' }).click()
  await page.getByRole('button', { name: 'Delete Box forever' }).click()
  await page
    .getByRole('dialog')
    .getByRole('button', { name: 'Delete forever' })
    .click()
  await expect(page.getByText('Trash is empty.')).toBeVisible()
})
