import { expect, type Page } from '@playwright/test'

export const PASSWORD = 'correct horse battery'

export function uniqueEmail() {
  return `e2e-${Date.now()}-${Math.random().toString(36).slice(2, 8)}@example.test`
}

/** A platform authenticator with user verification, so passkey prompts resolve without UI. */
export async function addVirtualAuthenticator(page: Page) {
  const cdp = await page.context().newCDPSession(page)
  await cdp.send('WebAuthn.enable')
  await cdp.send('WebAuthn.addVirtualAuthenticator', {
    options: {
      protocol: 'ctap2',
      transport: 'internal',
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  })
}

export async function expectSignedIn(page: Page) {
  await expect(page.getByRole('heading', { name: 'Files' })).toBeVisible()
}

export async function signUpWithPassword(page: Page, email = uniqueEmail()) {
  await page.goto('/signup')
  // With passkeys supported the password form is behind this link.
  await page.getByRole('button', { name: 'Use a password instead' }).click()
  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Display name').fill('E2E User')
  await page.getByLabel('Password').fill(PASSWORD)
  await page
    .getByRole('button', { name: 'Create account', exact: true })
    .click()
  await expectSignedIn(page)
  return email
}

export async function logIn(page: Page, email: string, password = PASSWORD) {
  await page.goto('/login')
  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Password').fill(password)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
}

export async function signOut(page: Page) {
  await page.getByRole('button', { name: 'Sign out' }).click()
  await expect(page).toHaveURL(/\/login$/)
}
