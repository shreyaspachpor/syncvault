import { expect, test, type Page } from '@playwright/test'
import { readFile } from 'node:fs/promises'
import { PASSWORD, signUpWithPassword } from './helpers'

// CP8: folder sharing with roles, public links, usage.
const LIVE = { timeout: 5_000 }

const row = (page: Page, name: string) =>
  page.getByRole('row', { name, exact: true })

async function select(page: Page, name: string) {
  await row(page, name).getByLabel(`Select ${name}`).check()
}

async function upload(page: Page, name: string, body: string) {
  await page.getByLabel('Upload files').setInputFiles({
    name,
    mimeType: 'text/plain',
    buffer: Buffer.from(body),
  })
  await expect(row(page, name)).toBeVisible()
}

async function newFolder(page: Page, name: string) {
  await page.getByRole('button', { name: 'New folder' }).click()
  await page.getByLabel('Name', { exact: true }).fill(name)
  await page.getByRole('button', { name: 'Create' }).click()
  await expect(row(page, name)).toBeVisible()
}

test('share a folder as viewer, then editor, then leave', async ({
  browser,
  page: owner,
}) => {
  await signUpWithPassword(owner)
  const otherContext = await browser.newContext()
  const member = await otherContext.newPage()
  const memberEmail = await signUpWithPassword(member)

  await newFolder(owner, 'Team')
  await row(owner, 'Team').getByRole('link', { name: 'Team' }).click()
  await expect(owner.getByText('This folder is empty')).toBeVisible()
  await upload(owner, 'plan.txt', 'the plan')
  await owner.goto('/')

  await select(owner, 'Team')
  await owner.getByRole('button', { name: 'Share', exact: true }).click()
  const dialog = owner.getByRole('dialog')
  await dialog.getByLabel('Email').fill(memberEmail)
  await dialog.getByLabel('Role').selectOption('viewer')
  await dialog.getByRole('button', { name: 'Invite' }).click()
  await expect(
    dialog.getByRole('listitem', { name: memberEmail }),
  ).toBeVisible()
  await dialog.getByRole('button', { name: 'Done' }).click()
  await expect(row(owner, 'Team').getByText('Shared')).toBeVisible()

  // The member finds it under Shared with me, can read but not write.
  await member.getByRole('link', { name: 'Shared', exact: true }).click()
  await member.getByRole('link', { name: 'Team' }).click()
  await expect(row(member, 'plan.txt')).toBeVisible()
  await expect(member.getByText(/you can view and download/)).toBeVisible()
  await expect(
    member.getByRole('button', { name: 'Upload', exact: true }),
  ).toBeHidden()
  await expect(member.getByRole('button', { name: 'New folder' })).toBeHidden()
  await select(member, 'plan.txt')
  await expect(member.getByRole('button', { name: 'Download' })).toBeVisible()
  await expect(member.getByRole('button', { name: 'Delete' })).toBeHidden()
  await expect(member.getByRole('button', { name: 'Rename' })).toBeHidden()

  // Promote to editor: the member can now add files, and the owner sees them live.
  await select(owner, 'Team')
  await owner.getByRole('button', { name: 'Share', exact: true }).click()
  await dialog.getByLabel(`Role for ${memberEmail}`).selectOption('editor')
  await expect(dialog.getByLabel(`Role for ${memberEmail}`)).toHaveValue(
    'editor',
  )
  await dialog.getByRole('button', { name: 'Done' }).click()
  await row(owner, 'Team').getByRole('link', { name: 'Team' }).click()
  await expect(row(owner, 'plan.txt')).toBeVisible()

  // Until the share list arrives the page cannot know where an upload belongs, so Upload waits for it.
  await member.route('**/ListSharedWithMe*', async (route) => {
    await new Promise((r) => setTimeout(r, 1000))
    await route.continue()
  })
  await member.reload()
  const uploadButton = member.getByRole('button', {
    name: 'Upload',
    exact: true,
  })
  await expect(uploadButton).toBeDisabled()
  await expect(uploadButton).toBeEnabled()
  await member.unroute('**/ListSharedWithMe*')
  await upload(member, 'notes.txt', 'from the member')
  await expect(row(owner, 'notes.txt')).toBeVisible(LIVE)

  // Leaving removes the mount from the member's files.
  await member.getByRole('link', { name: 'Shared', exact: true }).click()
  await member
    .getByRole('listitem', { name: 'Team' })
    .getByRole('button', { name: 'Leave' })
    .click()
  await expect(
    member.getByText('Nothing has been shared with you'),
  ).toBeVisible()
  await member.getByRole('link', { name: 'Files', exact: true }).click()
  await expect(member.getByText('This folder is empty')).toBeVisible()
  await otherContext.close()
})

test('public link with a password and a download limit; revoked links 404', async ({
  browser,
  page,
  request,
}) => {
  await signUpWithPassword(page)
  await upload(page, 'public.txt', 'hello from a public link')
  await select(page, 'public.txt')
  await page.getByRole('button', { name: 'Get link' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('Password (optional)').fill('open sesame')
  await dialog.getByLabel('Download limit (optional)').fill('1')
  await dialog.getByRole('button', { name: 'Create link' }).click()
  const url = await dialog
    .getByRole('textbox', { name: 'Public link URL' })
    .inputValue()
  expect(url).toMatch(/\/s\/[\w-]+$/)
  await expect(dialog.getByText(/Password · 0 of 1 downloads/)).toBeVisible()

  // Anyone with the link (no session) gets a password prompt, then the file.
  const anon = await browser.newContext()
  const visitor = await anon.newPage()
  await visitor.goto(url)
  await visitor.getByLabel(/password/i).fill('open sesame')
  const [download] = await Promise.all([
    visitor.waitForEvent('download'),
    visitor.getByRole('button').first().click(),
  ])
  expect(download.suggestedFilename()).toBe('public.txt')
  expect(await readFile(await download.path(), 'utf8')).toBe(
    'hello from a public link',
  )
  await anon.close()

  // The single allowed download is used up.
  const spent = await request.get(url)
  expect(spent.status()).toBeGreaterThanOrEqual(400)

  // A second link works until it is revoked.
  await dialog.getByRole('button', { name: 'Create another link' }).click()
  await dialog.getByLabel('Password (optional)').fill('')
  await dialog.getByRole('button', { name: 'Create link' }).click()
  const second = await dialog
    .getByRole('textbox', { name: 'Public link URL' })
    .inputValue()
  expect((await request.get(second)).status()).toBe(200)
  const items = dialog.getByRole('region', { name: 'Active links' })
  await dialog
    .getByRole('listitem')
    .filter({ hasText: 'No password' })
    .getByRole('button', { name: 'Revoke' })
    .click()
  await expect(items.getByText('No password')).toBeHidden()
  expect((await request.get(second)).status()).toBe(404)
})

test('settings shows storage used and savings', async ({ page }) => {
  await signUpWithPassword(page)
  const body = 'same bytes '.repeat(50_000)
  await upload(page, 'one.txt', body)
  await upload(page, 'two.txt', body)
  // The meter beside the files keeps up without a reload (phones do not show it).
  await expect(page.locator('aside').getByText(/ of .* used/)).not.toHaveText(
    /^0 B /,
    LIVE,
  )
  await page.getByRole('link', { name: 'Settings' }).click()
  const storage = page.getByRole('region', { name: 'Storage' })
  await expect(
    storage.getByRole('progressbar', { name: 'Storage used' }),
  ).toBeVisible()
  await expect(storage.getByText(/ of .* used/)).toBeVisible()
  // Two identical files: the second is stored once, so dedup saved something.
  const saved = page
    .getByText('Saved by skipping duplicates')
    .locator('xpath=following-sibling::dd[1]')
  await expect(saved).not.toHaveText(/^0 B$/)

  await page.getByLabel('Display name').fill('Renamed User')
  await page.getByRole('button', { name: 'Save' }).click()
  await expect(page.getByText('Saved as Renamed User')).toBeVisible()
})

test('the chosen theme beats the device setting and survives a reload', async ({
  page,
}) => {
  await page.emulateMedia({ colorScheme: 'light' })
  await signUpWithPassword(page)
  await page.getByRole('link', { name: 'Settings' }).click()
  const background = () =>
    page.evaluate(() => getComputedStyle(document.body).backgroundColor)
  const light = await background()
  await page.getByLabel('Dark', { exact: true }).check()
  const dark = await background()
  expect(dark).not.toBe(light)
  await page.reload()
  await expect(page.getByLabel('Dark', { exact: true })).toBeChecked()
  expect(await background()).toBe(dark)
  await page.getByLabel('Automatic', { exact: true }).check()
  expect(await background()).toBe(light)
})

test('delete account signs out and the account is gone', async ({ page }) => {
  const email = await signUpWithPassword(page)
  await page.getByRole('link', { name: 'Settings' }).click()
  await page.getByRole('button', { name: 'Delete account…' }).click()
  await page.getByLabel('Current password').fill(PASSWORD)
  await page.getByRole('button', { name: 'Delete my account' }).click()
  await expect(page).toHaveURL(/\/login$/)
  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Password').fill(PASSWORD)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(page.getByRole('alert')).not.toBeEmpty()
})
