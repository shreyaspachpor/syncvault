// Fills the demo account (the server's DEMO_EMAIL) with sample files, through the web app.
// Usage (in web/): DEMO_EMAIL=… DEMO_PASSWORD=… node scripts/seed-demo.mjs
// E2E_BASE_URL picks the deployment (default http://localhost:5173). Safe to run again: what is there is kept.
// Everything in the account is public, so every name and figure below is made up.
import { chromium, expect } from '@playwright/test'
import assert from 'node:assert/strict'
import { crc32 } from 'node:zlib'

const base = process.env.E2E_BASE_URL ?? 'http://localhost:5173'
const { DEMO_EMAIL: email, DEMO_PASSWORD: password } = process.env
assert(email && password, 'set DEMO_EMAIL and DEMO_PASSWORD')

const DEVICE = 'Work laptop'
const text = (name, lines, mimeType = 'text/plain') => ({
  name,
  mimeType,
  buffer: Buffer.from(lines.join('\n') + '\n'),
})

/** A one-page A4 PDF of plain lines (ASCII, no brackets). */
function pdf(name, [title, ...lines]) {
  const content = [
    'BT /F1 20 Tf 72 770 Td',
    `(${title}) Tj /F1 11 Tf 0 -36 Td`,
    ...lines.map((l) => `(${l}) Tj 0 -18 Td`),
    'ET',
  ].join('\n')
  const objects = [
    '<< /Type /Catalog /Pages 2 0 R >>',
    '<< /Type /Pages /Kids [3 0 R] /Count 1 >>',
    '<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>',
    `<< /Length ${content.length} >>\nstream\n${content}\nendstream`,
    '<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>',
  ]
  let out = '%PDF-1.4\n'
  const offsets = objects.map((o, i) => {
    const at = out.length
    out += `${i + 1} 0 obj\n${o}\nendobj\n`
    return String(at).padStart(10, '0')
  })
  const xref = out.length
  out += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n`
  out += offsets.map((o) => `${o} 00000 n \n`).join('')
  out += `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`
  return { name, mimeType: 'application/pdf', buffer: Buffer.from(out) }
}

/** An uncompressed zip of the given files. */
function zip(name, entries) {
  const parts = []
  const central = []
  let offset = 0
  for (const e of entries) {
    const n = Buffer.from(e.name)
    // version, flags, method, time, date, crc, both sizes, name length, extra length
    const meta = Buffer.alloc(26)
    meta.writeUInt16LE(20, 0)
    meta.writeUInt16LE(0x21, 8) // 1980-01-01
    meta.writeUInt32LE(crc32(e.buffer), 10)
    meta.writeUInt32LE(e.buffer.length, 14)
    meta.writeUInt32LE(e.buffer.length, 18)
    meta.writeUInt16LE(n.length, 22)
    const local = Buffer.concat([Buffer.from('PK\x03\x04'), meta, n, e.buffer])
    // comment length, disk, attributes, then where the local header starts
    const tail = Buffer.alloc(14)
    tail.writeUInt32LE(offset, 10)
    central.push(
      Buffer.concat([Buffer.from('PK\x01\x02\x14\x00'), meta, tail, n]),
    )
    parts.push(local)
    offset += local.length
  }
  const dir = Buffer.concat(central)
  const end = Buffer.alloc(22)
  end.write('PK\x05\x06')
  end.writeUInt16LE(entries.length, 8)
  end.writeUInt16LE(entries.length, 10)
  end.writeUInt32LE(dir.length, 12)
  end.writeUInt32LE(offset, 16)
  return {
    name,
    mimeType: 'application/zip',
    buffer: Buffer.concat([...parts, dir, end]),
  }
}

const svg = (body, w = 1200, h = 800) =>
  `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}">${body}</svg>`
const rect = (x, y, w, h, fill, rx = 0) =>
  `<rect x="${x}" y="${y}" width="${w}" height="${h}" rx="${rx}" fill="${fill}"/>`
const circle = (x, y, r, fill) =>
  `<circle cx="${x}" cy="${y}" r="${r}" fill="${fill}"/>`
const path = (d, fill) => `<path d="${d}" fill="${fill}"/>`
const svgFile = (name, markup) => ({
  name,
  mimeType: 'image/svg+xml',
  buffer: Buffer.from(markup),
})

const mark = svg(
  rect(0, 0, 400, 400, '#14463A') +
    path('M90 90h160l60 60v160H90z', '#F6B73C') +
    path('M250 90l60 60h-60z', '#FFF6E3'),
  400,
  400,
)
const swatches = [
  '#14463A',
  '#F6B73C',
  '#8CC4EA',
  '#F47C5D',
  '#7CC58B',
  '#C3B1EA',
]
const palette = svg(
  swatches.map((c, i) => rect(i * 200, 0, 200, 400, c)).join(''),
  1200,
  400,
)

const pictures = {
  'Cover.png': svg(
    rect(0, 0, 1200, 800, '#14463A') +
      rect(120, 170, 420, 460, '#F6B73C') +
      rect(470, 250, 420, 420, '#8CC4EA') +
      rect(800, 130, 280, 300, '#F47C5D'),
  ),
  'Home page sketch.png': svg(
    rect(0, 0, 1200, 800, '#EDF2EF') +
      rect(0, 0, 240, 800, '#14463A') +
      rect(300, 70, 520, 56, '#14211D', 8) +
      rect(300, 160, 360, 24, '#B9D0C6', 8) +
      rect(300, 220, 200, 64, '#F6B73C', 12) +
      [0, 1, 2]
        .map((i) => rect(300, 340 + i * 130, 820, 100, '#FFFFFF', 12))
        .join(''),
  ),
  'Hills at sunrise.png': svg(
    rect(0, 0, 1200, 800, '#FFF6E3') +
      circle(820, 330, 150, '#F6B73C') +
      path('M0 520Q300 320 640 520T1200 470V800H0z', '#7CC58B') +
      path('M0 640Q420 470 780 640T1200 620V800H0z', '#14463A'),
  ),
  'Harbour.png': svg(
    rect(0, 0, 1200, 800, '#8CC4EA') +
      rect(0, 520, 1200, 280, '#14463A') +
      path('M330 520h420l-70 90H400z', '#F47C5D') +
      path('M540 160v340H350z', '#FFFFFF') +
      path('M570 220v280h170z', '#F6B73C') +
      circle(1000, 150, 70, '#FFF6E3'),
  ),
  'Market stall.png': svg(
    rect(0, 0, 1200, 800, '#D8C9A8') +
      rect(180, 300, 840, 380, '#14463A') +
      [0, 1, 2, 3, 4, 5]
        .map((i) =>
          rect(150 + i * 150, 180, 150, 140, i % 2 ? '#FFF6E3' : '#F47C5D'),
        )
        .join('') +
      [0, 1, 2, 3, 4]
        .map((i) =>
          circle(300 + i * 150, 500, 62, i % 2 ? '#7CC58B' : '#F6B73C'),
        )
        .join(''),
  ),
}

const welcome = text('Welcome.txt', [
  'Welcome to SyncVault.',
  '',
  'This is a sample account. Everything in it is made up.',
  '',
  'Things to try:',
  ' - Open the Contracts, Design and Photos folders.',
  ' - Select a file and download it.',
  ' - Look at "Project plan.md": select it, then open Version history.',
  ' - Visit Trash to see that deleted files are kept for 30 days.',
  ' - Change the theme in Settings.',
  '',
  'To keep your own files here, create an account.',
])
const plan = ['# Project plan', '', '## Goals', '- A new home page']
const versions = [
  plan,
  [...plan, '- A short printed brochure'],
  [
    ...plan,
    '- A short printed brochure',
    '',
    '## Dates',
    '- First draft: 8 March',
    '- Review: 22 March',
  ],
].map((lines) => text('Project plan.md', lines, 'text/markdown'))
const budget = text(
  'Budget 2027.csv',
  [
    'Item,Quarter 1,Quarter 2,Quarter 3,Quarter 4',
    'Design,1200,800,600,900',
    'Printing,0,450,0,450',
    'Hosting,90,90,90,90',
    'Photography,300,0,300,0',
  ],
  'text/csv',
)
const contracts = [
  pdf('Service agreement.pdf', [
    'Service agreement',
    'Sample document. The parties are made up.',
    'Between Example Studio and Sample Client.',
    '1. The studio designs a home page and a brochure.',
    '2. The client gives feedback within five working days.',
    '3. Payment is due thirty days after delivery.',
  ]),
  pdf('Non-disclosure agreement.pdf', [
    'Non-disclosure agreement',
    'Sample document. The parties are made up.',
    'Between Example Studio and Sample Client.',
    "Each side keeps the other side's unpublished work private",
    'for two years from the date of signing.',
  ]),
]
const styleNotes = text('Style notes.txt', [
  'Flat colours only: pine, marigold and the tile colours.',
  'Rounded buttons, square tiles with one cut corner.',
  'Plain words.',
])
const trashed = [
  text('Old draft.txt', ['An early draft of the welcome text.']),
  text('Meeting notes.txt', ['Notes from a planning meeting.', '- Agreed.']),
]

const browser = await chromium.launch()
const ctx = await browser.newContext({ baseURL: base })
await ctx.addInitScript(() =>
  localStorage.setItem('sv.passkey_prompt_dismissed', '1'),
)
const page = await ctx.newPage()
const button = (name) => page.getByRole('button', { name, exact: true })
const row = (name) => page.getByRole('row', { name, exact: true })

async function render(name, markup) {
  const p = await ctx.newPage()
  await p.setViewportSize({ width: 1200, height: 800 })
  await p.setContent(`<style>body{margin:0}</style>${markup}`)
  const buffer = await p.screenshot()
  await p.close()
  return { name, mimeType: 'image/png', buffer }
}

async function signIn() {
  await page.goto('/signup')
  const usePassword = button('Use a password instead')
  if (await usePassword.isVisible()) await usePassword.click()
  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Display name').fill('Demo account')
  await page.getByLabel('Password').fill(password)
  await button('Create account').click()
  const files = page.getByRole('heading', { name: 'My files' })
  const exists = page.getByText('An account with this email already exists.')
  await expect(files.or(exists)).toBeVisible()
  if (await files.isVisible()) return
  await page.goto('/login')
  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Password').fill(password)
  await button('Sign in').click()
  await expect(files).toBeVisible()
}

/** Opens a folder ('' = the root) and waits until its listing has loaded. */
async function open(folder) {
  const listed = () =>
    page.waitForResponse((r) => r.url().endsWith('FileService/ListFolder'))
  let done = listed()
  await page.goto('/')
  await done
  if (folder) {
    done = listed()
    await row(folder).getByRole('link', { name: folder }).click()
    await done
    await expect(page.getByRole('heading', { name: folder })).toBeVisible()
  }
  await expect(page.getByText('Loading…')).toHaveCount(0)
}

async function upload(chooser) {
  await chooser()
  await expect(page.getByText('Uploads finished')).toBeVisible()
  await expect(page.getByRole('alert').filter({ hasText: /\S/ })).toHaveCount(0)
  await button('Clear').click()
}

/** Uploads the files the open folder does not have yet. */
async function add(files) {
  const missing = []
  for (const f of files) if (!(await row(f.name).count())) missing.push(f)
  if (!missing.length) return
  await upload(() => page.getByLabel('Upload files').setInputFiles(missing))
  for (const f of missing) await expect(row(f.name)).toBeVisible()
}

async function addVersions() {
  const name = versions[0].name
  await add([versions[0]])
  await page.getByLabel(`Select ${name}`).check()
  await button('Version history').click()
  const items = page
    .getByRole('list', { name: 'Versions' })
    .getByRole('listitem')
  await expect(items.first()).toBeVisible()
  const have = await items.count()
  await button('Close').click()
  for (const v of versions.slice(have))
    await upload(async () => {
      const chooser = page.waitForEvent('filechooser')
      await button('Upload new version').click()
      await (await chooser).setFiles(v)
    })
}

async function fillTrash() {
  const listed = page.waitForResponse((r) =>
    r.url().endsWith('FileService/ListTrash'),
  )
  await page.goto('/trash')
  await listed
  await expect(page.getByText('Loading…')).toHaveCount(0)
  const missing = []
  for (const f of trashed)
    if (!(await page.getByRole('listitem', { name: f.name }).count()))
      missing.push(f)
  if (!missing.length) return
  await open('')
  await add(missing)
  for (const f of missing) await page.getByLabel(`Select ${f.name}`).check()
  await page
    .getByRole('toolbar', { name: 'Selection' })
    .getByRole('button', { name: 'Delete' })
    .click()
  await page.getByRole('dialog').getByRole('button', { name: 'Delete' }).click()
  for (const f of missing) await expect(row(f.name)).toBeHidden()
}

/** Each run signs in as a new device: keep one, with a believable name. */
async function tidyDevices() {
  await page.goto('/devices')
  const items = page.getByRole('listitem')
  const current = items.filter({ hasText: 'This device' })
  await expect(current).toBeVisible()
  const old = items
    .filter({ hasText: DEVICE })
    .filter({ hasNotText: 'This device' })
  while (await old.count()) {
    const n = await old.count()
    await old
      .first()
      .getByRole('button', { name: /^Revoke/ })
      .click()
    await button('Revoke device').click()
    await expect(old).toHaveCount(n - 1)
  }
  await current.getByRole('button', { name: /^Rename/ }).click()
  await page.getByLabel('Device name').fill(DEVICE)
  await button('Save').click()
  await expect(current).toContainText(DEVICE)
}

try {
  const png = {}
  for (const [name, markup] of Object.entries(pictures))
    png[name] = await render(name, markup)

  await signIn()
  // Name the device first, so version history shows it.
  await tidyDevices()

  await open('')
  for (const name of ['Contracts', 'Design', 'Photos']) {
    if (await row(name).count()) continue
    await button('New folder').click()
    await page.getByLabel('Name', { exact: true }).fill(name)
    await button('Create').click()
    await expect(row(name)).toBeVisible()
  }
  await add([
    welcome,
    budget,
    pdf('Brochure.pdf', [
      'Example Studio',
      'A sample brochure. Nothing here is real.',
      'We design pages, print and pictures.',
    ]),
    png['Cover.png'],
    svgFile('Logo.svg', mark),
    zip('Press kit.zip', [svgFile('logo.svg', mark), welcome]),
  ])
  await addVersions()

  await open('Contracts')
  await add(contracts)
  await open('Design')
  await add([
    svgFile('Colour palette.svg', palette),
    png['Home page sketch.png'],
    styleNotes,
  ])
  await open('Photos')
  await add(
    ['Hills at sunrise.png', 'Harbour.png', 'Market stall.png'].map(
      (n) => png[n],
    ),
  )

  await fillTrash()
  console.log(`demo account filled at ${base}`)
} finally {
  await browser.close()
}
