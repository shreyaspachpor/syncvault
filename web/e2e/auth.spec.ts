import { expect, test } from '@playwright/test'
import {
  addVirtualAuthenticator,
  expectSignedIn,
  logIn,
  PASSWORD,
  signOut,
  signUpWithPassword,
  uniqueEmail,
} from './helpers'

test('password sign-up, passkey prompt, session restore and sign-out', async ({
  page,
}) => {
  await signUpWithPassword(page)
  const prompt = page.getByRole('button', { name: 'Add a passkey' })
  await expect(prompt).toBeVisible()
  await page.getByRole('button', { name: 'Not now' }).click()
  await expect(prompt).toBeHidden()

  await page.reload() // access token is in memory only: this proves the cookie refresh
  await expectSignedIn(page)

  await signOut(page)
  await page.reload()
  await expect(page).toHaveURL(/\/login$/)
})

test('password login rejects a wrong password', async ({ page }) => {
  const email = await signUpWithPassword(page)
  await signOut(page)

  await logIn(page, email, 'wrong password!')
  await expect(page.getByRole('alert')).toHaveText('Invalid email or password.')

  await logIn(page, email, PASSWORD)
  await expectSignedIn(page)
})

test('passkey sign-up and discoverable passkey sign-in', async ({ page }) => {
  await addVirtualAuthenticator(page)
  await page.goto('/signup')
  await page.getByLabel('Email').fill(uniqueEmail())
  await page.getByLabel('Display name').fill('Passkey User')
  await page
    .getByRole('button', { name: 'Create account with a passkey' })
    .click()
  await expectSignedIn(page)
  await expect(page.getByRole('button', { name: 'Add a passkey' })).toBeHidden()

  await signOut(page)
  await page.getByRole('button', { name: 'Sign in with a passkey' }).click()
  await expectSignedIn(page)
})

test('password user adds a passkey and signs in with it', async ({ page }) => {
  await addVirtualAuthenticator(page)
  await signUpWithPassword(page)
  await page.getByRole('button', { name: 'Add a passkey' }).click()
  await expect(page.getByRole('status')).toContainText('Passkey added')

  await signOut(page)
  await page.getByRole('button', { name: 'Sign in with a passkey' }).click()
  await expectSignedIn(page)
})

test('protected routes redirect to login when signed out', async ({ page }) => {
  await page.goto('/devices')
  await expect(page).toHaveURL(/\/login$/)
})

test('two tabs refreshing at once stay signed in', async ({
  page,
  context,
}) => {
  await signUpWithPassword(page)
  const other = await context.newPage()
  await other.goto('/')
  await expectSignedIn(other)

  // Both tabs rotate the same refresh cookie; without the cross-tab lock one would
  // replay a rotated token and the server would revoke the whole family.
  for (let i = 0; i < 3; i++) {
    await Promise.all([page.reload(), other.reload()])
    await Promise.all([expectSignedIn(page), expectSignedIn(other)])
  }
})

test('the tabs switch between sign-in and sign-up, keeping the return page', async ({
  page,
}) => {
  await page.goto('/devices')
  await expect(page).toHaveURL(/\/login$/)
  await page.getByRole('link', { name: 'Create an account' }).click()
  await expect(page).toHaveURL(/\/signup$/)
  await page.getByRole('link', { name: 'Sign in' }).click()
  await expect(page).toHaveURL(/\/login$/)
  await page.getByRole('link', { name: 'Create an account' }).click()
  await page.getByRole('button', { name: 'Use a password instead' }).click()
  await page.getByLabel('Email').fill(uniqueEmail())
  await page.getByLabel('Display name').fill('E2E User')
  await page.getByLabel('Password').fill(PASSWORD)
  await page
    .getByRole('button', { name: 'Create account', exact: true })
    .click()
  await expect(page).toHaveURL(/\/devices$/)
})
