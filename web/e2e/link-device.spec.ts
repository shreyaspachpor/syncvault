import { expect, test } from '@playwright/test'
import { createServer, type Server } from 'node:http'
import type { AddressInfo } from 'node:net'
import { PASSWORD, signUpWithPassword } from './helpers'

const STATE = 'e2e-state-0123456789abcdefghij'

/** Stands in for the desktop app's one-shot listener on 127.0.0.1. */
function listener() {
  let resolve: (f: URLSearchParams) => void
  const got = new Promise<URLSearchParams>((r) => (resolve = r))
  const server: Server = createServer((req, res) => {
    let body = ''
    req.on('data', (c) => (body += c))
    req.on('end', () => {
      if (req.method === 'POST' && req.url === '/callback')
        resolve(new URLSearchParams(body))
      res
        .writeHead(200, { 'Content-Type': 'text/html' })
        .end('<h1>This computer is linked</h1>')
    })
  })
  return new Promise<{
    port: number
    got: Promise<URLSearchParams>
    close: () => void
  }>((ok) =>
    server.listen(0, '127.0.0.1', () =>
      ok({
        port: (server.address() as AddressInfo).port,
        got,
        close: () => server.close(),
      }),
    ),
  )
}

function linkUrl(port: number | string) {
  return `/link-device?${new URLSearchParams({ port: String(port), state: STATE, name: 'E2E desktop', platform: 'linux' })}`
}

test('the desktop app gets a device session posted to its loopback listener', async ({
  page,
}) => {
  const app = await listener()
  try {
    await signUpWithPassword(page)
    await page.goto(linkUrl(app.port))
    await expect(page.getByText('E2E desktop')).toBeVisible()
    await page.getByRole('button', { name: 'Link computer' }).click()
    const form = await app.got
    expect(form.get('state')).toBe(STATE)
    for (const k of ['device_id', 'access_token', 'refresh_token', 'user_id']) {
      expect(form.get(k), k).toBeTruthy()
    }
    await expect(
      page.getByRole('heading', { name: 'This computer is linked' }),
    ).toBeVisible()
    expect(new URL(page.url()).host).toBe(`127.0.0.1:${app.port}`)

    // The new device shows up in the account's device list.
    await page.goto('/devices')
    await expect(page.getByText('E2E desktop')).toBeVisible()
  } finally {
    app.close()
  }
})

test('a signed-out user comes back to the link page after signing in', async ({
  page,
  browser,
}) => {
  const email = await signUpWithPassword(page)
  const fresh = await browser.newContext({
    baseURL: test.info().project.use.baseURL,
  })
  const p = await fresh.newPage()
  await p.goto(linkUrl(4567))
  await expect(p).toHaveURL(/\/login$/)
  await p.getByLabel('Email').fill(email)
  await p.getByLabel('Password').fill(PASSWORD)
  await p.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(
    p.getByRole('heading', { name: 'Link this computer?' }),
  ).toBeVisible()
  await fresh.close()
})

for (const port of ['80', '1023', '65536', 'abc', '8080@evil.example', '']) {
  test(`rejects port ${JSON.stringify(port)}`, async ({ page }) => {
    await signUpWithPassword(page)
    await page.goto(linkUrl(port))
    await expect(
      page.getByRole('heading', { name: 'Invalid link request' }),
    ).toBeVisible()
    await expect(
      page.getByRole('button', { name: 'Link computer' }),
    ).toHaveCount(0)
  })
}
