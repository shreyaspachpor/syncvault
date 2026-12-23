import { expect, test } from '@playwright/test'
import { signOut, signUpWithPassword } from './helpers'

test('a signed-out visitor gets the home page', async ({ page }) => {
  await page.goto('/')
  await expect(page).toHaveURL(/\/home$/)
  await expect(
    page.getByRole('heading', { level: 1, name: /Put a file in/ }),
  ).toBeVisible()

  await page.getByRole('link', { name: 'Create an account' }).first().click()
  await expect(page).toHaveURL(/\/signup$/)
  await page.goto('/home')
  await page.getByRole('link', { name: 'Sign in' }).first().click()
  await expect(page).toHaveURL(/\/login$/)
})

test('the demo adds, changes, deletes and restores a file', async ({
  page,
}) => {
  await page.goto('/home')
  const demo = page.getByRole('region', { name: 'Try SyncVault' })
  const row = demo.getByRole('listitem').filter({ hasText: 'launch-photo.jpg' })

  await demo.getByRole('button', { name: 'launch-photo.jpg' }).click()
  await expect(row).toBeVisible()
  await expect(
    demo.getByText('launch-photo.jpg is on the phone too.'),
  ).toBeVisible()

  await demo.getByRole('button', { name: 'Change launch-photo.jpg' }).click()
  await expect(demo.getByText('1 of 24 blocks was sent.')).toBeVisible()

  await demo.getByRole('button', { name: 'Delete launch-photo.jpg' }).click()
  await expect(row).toBeHidden()
  await demo.getByRole('button', { name: 'Trash', exact: true }).click()
  await demo.getByRole('button', { name: 'Restore launch-photo.jpg' }).click()
  await demo.getByRole('button', { name: 'Files', exact: true }).click()
  await expect(row).toBeVisible()
})

test('signed in, / shows Files and signing out lands on sign-in', async ({
  page,
}) => {
  await signUpWithPassword(page)
  await page.goto('/')
  await expect(page.getByRole('heading', { name: 'Files' })).toBeVisible()
  await signOut(page)
})
