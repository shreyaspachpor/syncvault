import {
  expect,
  test,
  type APIRequestContext,
  type Page,
} from '@playwright/test'
import { PASSWORD, signUpWithPassword } from './helpers'

// The server must run with this DEMO_EMAIL (CI sets it for the server and for the tests).
const email = process.env.DEMO_EMAIL ?? 'demo@example.com'

/** Creates the demo account if the server has none yet, and says whether it now offers a demo. */
async function ensureDemo(request: APIRequestContext) {
  const rpc = (method: string, data: object, token?: string) =>
    request.post(`/syncvault.v1.${method}`, {
      data,
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    })
  const offered = () => rpc('AuthService/StartDemo', { checkOnly: true })
  if ((await offered()).ok()) return true
  // Fails if another worker got there first, which is as good.
  const made = await rpc('AuthService/Register', {
    email,
    password: PASSWORD,
    displayName: 'Demo account',
    device: { name: 'E2E', platform: 'web', clientVersion: 'dev' },
  })
  if (made.ok())
    await rpc(
      'FileService/CreateFolder',
      { name: 'Contracts', idempotencyKey: crypto.randomUUID() },
      (await made.json()).session.accessToken,
    )
  return (await offered()).ok()
}

/** Clicks "Explore the demo" on the home page the tab is on and returns the demo's access token. */
async function explore(page: Page) {
  const started = page.waitForResponse(
    (r) =>
      r.url().endsWith('AuthService/StartDemo') &&
      !r.request().postData()?.includes('checkOnly'),
  )
  await page.getByRole('button', { name: 'Explore the demo' }).first().click()
  const { session } = await (await started).json()
  await expect(page.getByRole('heading', { name: 'My files' })).toBeVisible()
  return session.accessToken as string
}

// One test, because StartDemo is limited to 30 a minute per address.
test('the demo is look-only and leaves a real session alone', async ({
  page,
  context,
}) => {
  const has = await ensureDemo(page.request)
  test.skip(
    !has && !process.env.CI,
    `start the server with DEMO_EMAIL=${email}`,
  )
  expect(has, 'the server offers no demo').toBe(true)

  const calls: string[] = []
  const refused: string[] = []
  page.on('request', (r) => calls.push(r.url().split('.v1.')[1] ?? ''))
  page.on('response', (r) => {
    if (r.status() === 403) refused.push(r.url())
  })
  const noChangeButtons = () =>
    expect(
      page.getByRole('button', {
        name: /^(Upload|New folder|New vault|Choose files|Rename|Revoke|Restore|Delete|Leave$|Save|Add a passkey)/,
      }),
    ).toHaveCount(0)

  await page.goto('/home')
  const token = await explore(page)
  await expect(page.getByText('You are looking around a demo.')).toBeVisible()
  await expect(page.getByLabel('Upload files')).toHaveCount(0)

  for (const name of ['Files', 'Shared', 'Trash', 'Devices', 'Settings']) {
    await page.getByRole('link', { name, exact: true }).click()
    await page
      .waitForLoadState('networkidle', { timeout: 2000 })
      .catch(() => {})
    await expect(page.getByText('Loading…')).toHaveCount(0)
    await noChangeButtons()
  }
  await expect(page.getByRole('radio', { name: 'Dark' })).toBeEnabled()

  const write = await page.request.post(
    '/syncvault.v1.FileService/CreateFolder',
    {
      data: { name: 'nope', idempotencyKey: crypto.randomUUID() },
      headers: { Authorization: `Bearer ${token}` },
    },
  )
  expect((await write.json()).code).toBe('permission_denied')

  // A reload stays in the demo, and an expired token starts a new one instead of using Refresh.
  await page.goto('/')
  await expect(page.getByText('You are looking around a demo.')).toBeVisible()
  calls.length = 0
  await page.route(
    '**/*FileService/ListTrash',
    (r) => r.fulfill({ status: 401, json: { code: 'unauthenticated' } }),
    { times: 1 },
  )
  await page.getByRole('link', { name: 'Trash', exact: true }).click()
  await expect
    .poll(() => calls.filter((c) => c === 'AuthService/StartDemo').length)
    .toBe(1)
  await expect(page.getByRole('heading', { name: 'Trash' })).toBeVisible()
  expect(calls).not.toContain('AuthService/Refresh')
  expect(await page.evaluate(() => localStorage.getItem('sv.device_id'))).toBe(
    null,
  )
  expect(refused).toEqual([])

  await page.getByRole('button', { name: 'Create an account' }).click()
  await expect(page).toHaveURL(/\/signup$/)

  // A real sign-in in another tab must survive a demo opened and left in this one.
  await page.goto('/home')
  await expect(
    page.getByRole('button', { name: 'Explore the demo' }).first(),
  ).toBeVisible()
  const real = await context.newPage()
  await signUpWithPassword(real)
  const device = await real.evaluate(() => localStorage.getItem('sv.device_id'))

  calls.length = 0
  await explore(page)
  await page.getByRole('button', { name: 'Leave demo' }).click()
  await expect(page).toHaveURL(/\/home$/)
  expect(calls).not.toContain('AuthService/Logout')

  await real.reload()
  await expect(real.getByRole('heading', { name: 'My files' })).toBeVisible()
  await expect(real.getByRole('button', { name: 'Sign out' })).toBeVisible()
  expect(await real.evaluate(() => localStorage.getItem('sv.device_id'))).toBe(
    device,
  )
})
