import { expect, test, type Page } from '@playwright/test'
import { createHash, randomBytes } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { PASSWORD, signUpWithPassword } from './helpers'

// CP11: end-to-end encrypted vaults on the web: key setup, recovery, upload, download, sharing.
const CANARY = 'E2E-VAULT-CANARY-9d41c7-top-secret-contents'
const PASSPHRASE = 'a long vault passphrase'

const row = (page: Page, name: string) =>
  page.getByRole('row', { name, exact: true })

async function setUpEncryption(page: Page) {
  await page.goto('/settings')
  const card = page.getByRole('region', { name: 'Encryption' })
  await card.getByLabel('Passphrase', { exact: true }).fill(PASSPHRASE)
  await card.getByLabel('Repeat passphrase').fill(PASSPHRASE)
  await card.getByRole('button', { name: 'Set up encryption' }).click()
  const dialog = page.getByRole('dialog', { name: 'Save your recovery key' })
  await expect(dialog.getByText(/cannot be recovered by anyone/)).toBeVisible()
  const recovery = (await dialog.getByTestId('recovery-key').textContent())!
  expect(recovery).toMatch(/^([A-Z2-7]{4}-){13}[A-Z2-7]{1,4}$/)
  await expect(dialog.getByRole('button', { name: 'Done' })).toBeDisabled()
  await dialog.getByLabel('I have saved my recovery key').check()
  await dialog.getByRole('button', { name: 'Done' }).click()
  await expect(card.getByText(/unlocked in this tab/)).toBeVisible()
  return recovery
}

test('the browser produces the same chunk IDs, ciphertext and recovery keys as Go', async ({
  page,
}) => {
  const v = JSON.parse(
    readFileSync(
      new URL('../../pkg/crypto/testdata/chunk.json', import.meta.url),
      'utf8',
    ),
  )
  await page.goto('/login')
  const got = await page.evaluate(async (v) => {
    const hex = (b: Uint8Array) =>
      Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('')
    const unhex = (h: string) =>
      Uint8Array.from(h.match(/../g) ?? [], (x) => parseInt(x, 16))
    const chunk = await import('/src/crypto/chunk.ts')
    const keys = await import('/src/crypto/keys.ts')
    const key = unhex(v.key)
    const plain = unhex(v.plaintext)
    const id = await chunk.chunkId(key, plain)
    const sealed = await chunk.sealChunk(
      key,
      new TextDecoder().decode(unhex(v.ad)),
      plain,
      id,
    )
    const opened = await chunk.openChunk(
      key,
      new TextDecoder().decode(unhex(v.ad)),
      unhex(v.sealed),
      v.id,
    )
    return {
      id,
      sealed: hex(sealed),
      opened: hex(opened),
      printed: await keys.formatRecoveryKey(unhex(v.recovery_key)),
      parsed: hex(
        (await keys.parseRecoveryKey(v.recovery_printed.toLowerCase())) ??
          new Uint8Array(),
      ),
    }
  }, v)
  expect(got.id).toBe(v.id)
  expect(got.sealed).toBe(v.sealed)
  expect(got.opened).toBe(v.plaintext)
  expect(got.printed).toBe(v.recovery_printed)
  expect(got.parsed).toBe(v.recovery_key)
})

test('create a vault, upload and download encrypted, recover, and share it', async ({
  browser,
  page: owner,
}) => {
  await signUpWithPassword(owner)
  const memberContext = await browser.newContext()
  const member = await memberContext.newPage()
  const memberEmail = await signUpWithPassword(member)

  // Chunk PUTs must never carry the plaintext.
  const puts: Buffer[] = []
  owner.on('request', (r) => {
    if (r.method() === 'PUT' && r.postDataBuffer())
      puts.push(r.postDataBuffer()!)
  })

  // A vault needs keys first; the dialog says so plainly.
  await owner.goto('/')
  await owner.getByRole('button', { name: 'New vault' }).click()
  await expect(owner.getByText('Encryption is not set up yet')).toBeVisible()
  await owner.keyboard.press('Escape')

  const recovery = await setUpEncryption(owner)
  await setUpEncryption(member)

  await owner.goto('/')
  await owner.getByRole('button', { name: 'New vault' }).click()
  await owner.getByLabel('Vault name').fill('Secrets')
  await owner.getByRole('button', { name: 'Create vault' }).click()
  await expect(row(owner, 'Secrets').getByText('🔒 Vault')).toBeVisible()
  await row(owner, 'Secrets').getByRole('link', { name: 'Secrets' }).click()
  await expect(owner.getByText(/End-to-end encrypted vault/)).toBeVisible()

  const body = `${CANARY}\n` + 'x'.repeat(300_000)
  await owner.getByLabel('Upload files').setInputFiles({
    name: 'plan.txt',
    mimeType: 'text/plain',
    buffer: Buffer.from(body),
  })
  await expect(row(owner, 'plan.txt')).toBeVisible({ timeout: 20_000 })
  expect(puts.length).toBeGreaterThan(0)
  for (const p of puts) expect(p.includes(CANARY)).toBe(false)

  const download = async (page: Page, name: string) => {
    await row(page, name).getByLabel(`Select ${name}`).check()
    const [dl] = await Promise.all([
      page.waitForEvent('download'),
      page.getByRole('button', { name: 'Download' }).click(),
    ])
    return readFileSync((await dl.path())!, 'utf8')
  }
  expect(await download(owner, 'plan.txt')).toBe(body)

  // No public links for vault files.
  await expect(owner.getByRole('button', { name: 'Get link' })).toBeHidden()

  // Lock, then unlock again with the recovery key (and choose a new passphrase).
  await owner.goto('/settings')
  const card = owner.getByRole('region', { name: 'Encryption' })
  await card.getByRole('button', { name: 'Lock now' }).click()
  await card.getByLabel('Passphrase or recovery key').fill('not the passphrase')
  await card.getByRole('button', { name: 'Unlock' }).click()
  await expect(
    card.getByText('Wrong passphrase or recovery key.'),
  ).toBeVisible()
  await card
    .getByLabel('Passphrase or recovery key')
    .fill(recovery.toLowerCase())
  await card.getByRole('button', { name: 'Unlock' }).click()
  await card.getByLabel('New passphrase').fill('another long passphrase')
  await card.getByRole('button', { name: 'Change passphrase' }).click()
  await expect(card.getByText(/Passphrase changed/)).toBeVisible()

  // Share the vault: the key is sealed to the member in the owner's browser.
  await owner.goto('/')
  await row(owner, 'Secrets').getByLabel('Select Secrets').check()
  await owner.getByRole('button', { name: 'Share', exact: true }).click()
  const dialog = owner.getByRole('dialog')
  await expect(dialog.getByText(/encrypted vault/)).toBeVisible()
  await dialog.getByLabel('Email').fill(memberEmail)
  await dialog.getByLabel('Role').selectOption('editor')
  await dialog.getByRole('button', { name: 'Invite' }).click()
  await expect(
    dialog.getByRole('listitem', { name: memberEmail }),
  ).toBeVisible()
  await dialog.getByRole('button', { name: 'Done' }).click()

  await member.goto('/shared')
  await member.getByRole('link', { name: 'Secrets' }).click()
  await expect(row(member, 'plan.txt')).toBeVisible()
  expect(await download(member, 'plan.txt')).toBe(body)

  // The member (an editor) adds a file the owner can read.
  await member.getByLabel('Upload files').setInputFiles({
    name: 'reply.txt',
    mimeType: 'text/plain',
    buffer: Buffer.from('reply from the member'),
  })
  await expect(row(member, 'reply.txt')).toBeVisible({ timeout: 20_000 })
  await owner.goto('/')
  await row(owner, 'Secrets').getByRole('link', { name: 'Secrets' }).click()
  expect(await download(owner, 'reply.txt')).toBe('reply from the member')

  // Locked, the vault lists names but refuses to open files.
  await owner.goto('/settings')
  await owner.getByRole('button', { name: 'Lock now' }).click()
  await owner.goto('/')
  await row(owner, 'Secrets').getByRole('link', { name: 'Secrets' }).click()
  await expect(owner.getByText('It is locked.')).toBeVisible()
  await owner
    .getByRole('button', { name: 'Unlock to upload or download' })
    .click()
  await owner
    .getByRole('dialog')
    .getByLabel('Passphrase or recovery key')
    .fill('another long passphrase')
  await owner
    .getByRole('dialog')
    .getByRole('button', { name: 'Unlock' })
    .click()
  await expect(owner.getByText('It is locked.')).toBeHidden()
  void PASSWORD
})

// Key rotation (ADR 0012): rotate on demand, keep uploading from a tab that has not heard of it, then remove a
// member, which rotates again.
test('rotate a vault key, upload from a stale tab, and remove a member', async ({
  browser,
  page: owner,
}) => {
  test.setTimeout(120_000) // two sign-ups, two Argon2id setups and a dozen transfers
  await signUpWithPassword(owner)
  const memberContext = await browser.newContext()
  const member = await memberContext.newPage()
  const memberEmail = await signUpWithPassword(member)
  await setUpEncryption(owner)
  await setUpEncryption(member)

  await owner.goto('/')
  await owner.getByRole('button', { name: 'New vault' }).click()
  await owner.getByLabel('Vault name').fill('Rotating')
  await owner.getByRole('button', { name: 'Create vault' }).click()
  await expect(row(owner, 'Rotating').getByText('🔒 Vault')).toBeVisible()
  await row(owner, 'Rotating').getByRole('link', { name: 'Rotating' }).click()
  await expect(owner.getByText(/End-to-end encrypted vault/)).toBeVisible()
  const upload = async (page: Page, name: string, text: string) => {
    await page.getByLabel('Upload files').setInputFiles({
      name,
      mimeType: 'text/plain',
      buffer: Buffer.from(text),
    })
    await expect(row(page, name)).toBeVisible({ timeout: 20_000 })
  }
  const download = async (page: Page, name: string) => {
    await row(page, name).getByLabel(`Select ${name}`).check()
    const [dl] = await Promise.all([
      page.waitForEvent('download'),
      page.getByRole('button', { name: 'Download' }).click(),
    ])
    await row(page, name).getByLabel(`Select ${name}`).dispatchEvent('click')
    return readFileSync((await dl.path())!, 'utf8')
  }
  await upload(owner, 'old.txt', `${CANARY} epoch one`)

  await owner.goto('/')
  await row(owner, 'Rotating').getByLabel('Select Rotating').check()
  await owner.getByRole('button', { name: 'Share', exact: true }).click()
  const dialog = owner.getByRole('dialog')
  await dialog.getByLabel('Email').fill(memberEmail)
  await dialog.getByLabel('Role').selectOption('editor')
  await dialog.getByRole('button', { name: 'Invite' }).click()
  await expect(
    dialog.getByRole('listitem', { name: memberEmail }),
  ).toBeVisible()

  // The member opens the vault, which caches the epoch-1 key in that tab.
  await member.goto('/shared')
  await member.getByRole('link', { name: 'Rotating' }).click()
  expect(await download(member, 'old.txt')).toBe(`${CANARY} epoch one`)

  // The owner rotates on demand.
  await dialog.getByRole('button', { name: 'Rotate key' }).click()
  await expect(dialog.getByText(/Key rotated/)).toBeVisible()

  // The member's tab still holds epoch 1: the upload is refused once, then redone under the new key.
  const puts: Buffer[] = []
  member.on('request', (r) => {
    if (r.method() === 'PUT' && r.postDataBuffer())
      puts.push(r.postDataBuffer()!)
  })
  await upload(member, 'fresh.txt', `${CANARY} epoch two`)
  expect(puts.length).toBeGreaterThan(0)
  for (const p of puts) expect(p.includes(CANARY)).toBe(false)
  expect(await download(member, 'old.txt')).toBe(`${CANARY} epoch one`)
  expect(await download(member, 'fresh.txt')).toBe(`${CANARY} epoch two`)

  // The owner (who rotated, so is current) reads both; a reload of the owner's tab gets every epoch's key.
  await owner.goto('/')
  await row(owner, 'Rotating').getByRole('link', { name: 'Rotating' }).click()
  expect(await download(owner, 'old.txt')).toBe(`${CANARY} epoch one`)
  expect(await download(owner, 'fresh.txt')).toBe(`${CANARY} epoch two`)

  // Removing the member rotates again; the owner keeps working and the member loses the vault.
  await owner.goto('/')
  await row(owner, 'Rotating').getByLabel('Select Rotating').check()
  await owner.getByRole('button', { name: 'Share', exact: true }).click()
  await owner
    .getByRole('dialog')
    .getByRole('button', { name: `Remove ${memberEmail}` })
    .click()
  await expect(
    owner.getByRole('dialog').getByRole('listitem', { name: memberEmail }),
  ).toBeHidden()
  await owner.getByRole('dialog').getByRole('button', { name: 'Done' }).click()
  await owner.goto('/')
  await row(owner, 'Rotating').getByRole('link', { name: 'Rotating' }).click()
  await expect(owner.getByText(/End-to-end encrypted vault/)).toBeVisible()
  await expect(row(owner, 'old.txt')).toBeVisible()
  await upload(owner, 'after.txt', `${CANARY} epoch three`)
  expect(await download(owner, 'after.txt')).toBe(`${CANARY} epoch three`)
  expect(await download(owner, 'old.txt')).toBe(`${CANARY} epoch one`)
  await member.goto('/shared')
  await expect(member.getByRole('link', { name: 'Rotating' })).toBeHidden()

  // Invite the member again, then remove them from another session without rotating (as a crashed client or
  // a member leaving would): the server refuses uploads until someone rotates, and the web app does it itself.
  await owner.goto('/')
  await row(owner, 'Rotating').getByLabel('Select Rotating').check()
  await owner.getByRole('button', { name: 'Share', exact: true }).click()
  const again = owner.getByRole('dialog')
  await again.getByLabel('Email').fill(memberEmail)
  await again.getByLabel('Role').selectOption('editor')
  await again.getByRole('button', { name: 'Invite' }).click()
  await expect(again.getByRole('listitem', { name: memberEmail })).toBeVisible()
  await again.getByRole('button', { name: 'Done' }).click()
  await owner.goto('/')
  await row(owner, 'Rotating').getByRole('link', { name: 'Rotating' }).click()
  await expect(owner.getByText(/End-to-end encrypted vault/)).toBeVisible()
  await expect(row(owner, 'old.txt')).toBeVisible()

  const other = await owner.context().newPage()
  await other.goto('/')
  await expect(row(other, 'Rotating')).toBeVisible()
  const ns = await other.evaluate(async (memberEmail) => {
    const api = await import('/src/api.ts')
    const folder = (await api.shares.listSharedWithMe({})).folders.find(
      (f) => f.mountName === 'Rotating',
    )!
    const m = (
      await api.shares.listMembers({ namespaceId: folder.namespaceId })
    ).members.find((m) => m.email === memberEmail)!
    await api.shares.removeMember({
      namespaceId: folder.namespaceId,
      userId: m.userId,
    })
    return folder.namespaceId
  }, memberEmail)
  await other.close()

  await upload(owner, 'auto.txt', `${CANARY} epoch five`)
  expect(await download(owner, 'auto.txt')).toBe(`${CANARY} epoch five`)
  const state = await owner.evaluate(async (ns) => {
    const api = await import('/src/api.ts')
    const k = await api.keys.getNamespaceKey({ namespaceId: ns })
    return { epoch: k.keyEpoch, required: k.rotationRequired }
  }, ns)
  expect(state).toEqual({ epoch: 4, required: false })
})

// CP11 gap: big vault files stream to a file chosen with showSaveFilePicker instead of being held in memory.
// Playwright cannot drive the native picker, so a stand-in handle records what the page writes; the decrypt
// pipeline, ordering and integrity checks are the real ones. The picker UI itself is not covered.
test('a multi-chunk vault file streams to a picked file, byte-identical', async ({
  page,
}) => {
  test.setTimeout(120_000)
  await signUpWithPassword(page)
  await setUpEncryption(page)
  await page.goto('/')
  await page.getByRole('button', { name: 'New vault' }).click()
  await page.getByLabel('Vault name').fill('Big')
  await page.getByRole('button', { name: 'Create vault' }).click()
  await row(page, 'Big').getByRole('link', { name: 'Big' }).click()
  // Wait for the vault page itself, or the file can land on the outgoing page's input and be dropped.
  await expect(page.getByText(/End-to-end encrypted vault/)).toBeVisible()

  const big = randomBytes(9 << 20) // several chunks
  await page.getByLabel('Upload files').setInputFiles({
    name: 'big.bin',
    mimeType: 'application/octet-stream',
    buffer: big,
  })
  await expect(row(page, 'big.bin')).toBeVisible({ timeout: 60_000 })

  await page.evaluate(async () => {
    const dl = await import('/src/upload/download.ts')
    dl.limits.streamMin = 1 // stream every vault file
    const w = window as unknown as Record<string, unknown>
    w.__saved = { name: '', sizes: [] as number[], closed: false, hash: null }
    const hasher: Uint8Array[] = []
    w.showSaveFilePicker = async ({
      suggestedName,
    }: {
      suggestedName: string
    }) => {
      const saved = w.__saved as {
        name: string
        sizes: number[]
        closed: boolean
      }
      saved.name = suggestedName
      return {
        createWritable: async () => ({
          write: async (d: Uint8Array) => {
            saved.sizes.push(d.length)
            hasher.push(d.slice())
          },
          close: async () => {
            saved.closed = true
            const all = new Blob(hasher as BlobPart[])
            const digest = await crypto.subtle.digest(
              'SHA-256',
              await all.arrayBuffer(),
            )
            ;(saved as Record<string, unknown>).hash = Array.from(
              new Uint8Array(digest),
              (b) => b.toString(16).padStart(2, '0'),
            ).join('')
          },
          abort: async () => {},
        }),
      }
    }
  })

  await row(page, 'big.bin').getByLabel('Select big.bin').check()
  await page.getByRole('button', { name: 'Download' }).click()
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (window as unknown as { __saved: { closed: boolean } }).__saved
            .closed,
      ),
    )
    .toBe(true)
  const saved = await page.evaluate(
    () =>
      (
        window as unknown as {
          __saved: { name: string; sizes: number[]; hash: string }
        }
      ).__saved,
  )
  expect(saved.name).toBe('big.bin')
  expect(saved.sizes.length).toBeGreaterThan(1)
  expect(saved.sizes.reduce((a, b) => a + b, 0)).toBe(big.length)
  expect(saved.hash).toBe(createHash('sha256').update(big).digest('hex'))
})
