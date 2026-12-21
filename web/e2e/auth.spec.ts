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

// Drawn without a graphics card the glass freezes the page for seconds, so the plain card must stay.
test('sign-in stays responsive without a graphics card', async ({ page }) => {
  await page.goto('/login')
  const software = await page.evaluate(() => {
    const gl = document.createElement('canvas').getContext('webgl2')
    const info = gl?.getExtension('WEBGL_debug_renderer_info')
    return (
      !gl ||
      /swiftshader|llvmpipe/i.test(
        String(gl.getParameter(info?.UNMASKED_RENDERER_WEBGL ?? gl.RENDERER)),
      )
    )
  })
  test.skip(!software, 'this machine has a graphics card')
  await page.waitForLoadState('networkidle')
  await expect(page.locator('canvas')).toHaveCount(0)
})

test('a slow computer drops the glass and keeps what was typed', async ({
  page,
}) => {
  await page.addInitScript(() => {
    // Pretend to have a graphics card, but one that draws about 10 frames a second.
    const real = WebGL2RenderingContext.prototype.getParameter
    WebGL2RenderingContext.prototype.getParameter = function (name) {
      return name === 0x9246 ? 'Old card' : real.call(this, name)
    }
    Object.defineProperty(navigator, 'hardwareConcurrency', { value: 8 })
    window.requestAnimationFrame = (f) =>
      window.setTimeout(() => f(performance.now()), 100)
    window.cancelAnimationFrame = (id) => window.clearTimeout(id)
  })
  await page.goto('/login')
  await expect(page.locator('canvas')).not.toHaveCount(0)
  await page.getByLabel('Email').fill('typed@example.com')
  await expect(page.locator('canvas')).toHaveCount(0, { timeout: 20_000 })
  await expect(page.getByLabel('Email')).toHaveValue('typed@example.com')
  await expect(page.getByLabel('Email')).toBeFocused()
})
