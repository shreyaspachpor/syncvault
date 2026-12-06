import { expect, test } from '@playwright/test'
import { expectSignedIn, logIn, signUpWithPassword } from './helpers'

test('rename a device, then revoke it from a second device', async ({
  page,
  browser,
}) => {
  const email = await signUpWithPassword(page)
  await page.getByRole('link', { name: 'Devices' }).click()
  await expect(page.getByText('This device')).toBeVisible()

  await page.getByRole('button', { name: /^Rename / }).click()
  await page.getByLabel('Device name').fill('E2E laptop')
  await page.getByRole('button', { name: 'Save' }).click()
  await expect(page.getByText('E2E laptop')).toBeVisible()
  await page.reload()
  await expect(page.getByText('E2E laptop')).toBeVisible()

  // A second browser context is a second device of the same account.
  const second = await browser.newContext({
    baseURL: test.info().project.use.baseURL,
  })
  const other = await second.newPage()
  await logIn(other, email)
  await expectSignedIn(other)
  await other.getByRole('link', { name: 'Devices' }).click()
  await other.getByRole('button', { name: 'Revoke E2E laptop' }).click()
  await other.getByRole('button', { name: 'Revoke device' }).click()
  // exact: the dialog heading "Revoke E2E laptop?" also contains the name
  await expect(other.getByText('E2E laptop', { exact: true })).toBeHidden()
  await expect(other.getByText('This device')).toBeVisible()

  // The revoked device's refresh cookie no longer works.
  await page.reload()
  await expect(page).toHaveURL(/\/login$/)
  await second.close()
})
