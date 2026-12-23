// Records the README media into docs/media: demo.webp (animated) plus the screenshots.
// Usage (in web/, app on :5173, ffmpeg on PATH): node scripts/record-demo.mjs
// DEMO_WORK=<dir> keeps the captured frames. Any failed step rejects, so the script exits non-zero.
import { chromium } from '@playwright/test'
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import {
  linkSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

// Local only: the script creates and deletes an account.
const base = 'http://localhost:5173'
const shownOrigin = 'https://vaultzen.duckdns.org'
const media = fileURLToPath(new URL('../../docs/media/', import.meta.url))
const work = resolve(
  process.env.DEMO_WORK || mkdtempSync(join(tmpdir(), 'sv-demo-')),
)
mkdirSync(work, { recursive: true })
const password = 'correct horse battery'
const fps = 18
const size = { width: 1240, height: 775 }
const wait = (ms) => new Promise((r) => setTimeout(r, ms))
const ffmpeg = (...args) =>
  execFileSync('ffmpeg', ['-y', '-loglevel', 'error', ...args], {
    stdio: 'inherit',
  })

async function rpc(method, data, token) {
  const res = await fetch(`${base}/syncvault.v1.${method}`, {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      ...(token && { Authorization: `Bearer ${token}` }),
    },
    body: JSON.stringify(data),
  })
  return { ok: res.ok, status: res.status, body: await res.json() }
}
const device = { name: 'Demo recorder', platform: 'web', clientVersion: 'dev' }
const remove = async (token) => {
  const r = await rpc('AccountService/DeleteAccount', { password }, token)
  assert(r.ok, `DeleteAccount: ${r.status}`)
}

// A free address, without showing "already exists" on camera. A leftover of an aborted run is deleted and reused.
async function freeEmail() {
  for (const name of ['ada', 'ada.lovelace', 'a.lovelace', 'countess.ada']) {
    const email = `${name}@example.com`
    const user = { email, password, device }
    let r = await rpc('AuthService/Register', {
      ...user,
      displayName: 'Ada Lovelace',
    })
    if (!r.ok) r = await rpc('AuthService/Login', user)
    if (!r.ok) continue
    await remove(r.body.session.accessToken)
    return email
  }
  throw new Error('every demo address is taken by another password')
}

// Random bytes neither compress nor deduplicate, so there is real progress to show.
const file = (name, kib) => ({
  name,
  mimeType: 'application/octet-stream',
  buffer: randomBytes(Math.round(kib * 1024)),
})

/** The arrow follows the real (synthetic) mouse. A popover, so it stays above modal dialogs. */
function overlay(shown) {
  localStorage.setItem('sv.passkey_prompt_dismissed', '1')
  const at = JSON.parse(sessionStorage.getItem('demo.at') ?? '[1080,300]')
  const el = document.createElement('div')
  el.popover = 'manual'
  el.style.cssText =
    'position:fixed;inset:auto;margin:0;padding:0;border:0;background:none;overflow:visible;width:0;height:0;pointer-events:none'
  el.innerHTML =
    '<svg width="24" height="28" viewBox="0 0 24 28" style="position:absolute;left:-3px;top:-2px;transform-origin:3px 2px;transition:transform .09s;filter:drop-shadow(0 1px 2px rgb(0 0 0/.35))"><path d="M3 2v20l5.4-5 3.4 8 4-1.7-3.4-7.8H20z" fill="#111" stroke="#fff" stroke-width="1.8" stroke-linejoin="round"/></svg>'
  const svg = el.firstChild
  const place = (x, y) => {
    el.style.left = `${x}px`
    el.style.top = `${y}px`
  }
  place(...at)
  const raise = () => {
    if (!el.isConnected) document.body.append(el)
    if (el.matches(':popover-open')) el.hidePopover()
    el.showPopover()
  }
  addEventListener('DOMContentLoaded', () => {
    raise()
    new MutationObserver(raise).observe(document.body, {
      subtree: true,
      attributeFilter: ['open'],
    })
  })
  addEventListener(
    'mousemove',
    (e) => {
      place(e.clientX, e.clientY)
      sessionStorage.setItem('demo.at', JSON.stringify([e.clientX, e.clientY]))
    },
    true,
  )
  addEventListener('mousedown', () => (svg.style.transform = 'scale(.8)'), true)
  addEventListener('mouseup', () => (svg.style.transform = ''), true)
  // The public link box shows this machine's origin: display the live one instead.
  const relabel = () => {
    const box = document.querySelector('[aria-label="Public link URL"]')
    if (box?.value.startsWith(location.origin))
      box.value = box.value.replace(location.origin, shown)
    requestAnimationFrame(relabel)
  }
  relabel()
}

async function video(email) {
  // Screencast ignores a context's deviceScaleFactor. The browser flag renders 1600 px frames natively:
  // sharp, and far cheaper to capture than 2x frames scaled down.
  const browser = await chromium.launch({
    args: [
      `--force-device-scale-factor=${1600 / size.width}`,
      `--window-size=${size.width},${size.height}`,
      // Windows may otherwise park a windowless browser on its slow power-saving cores.
      '--disable-features=UseEcoQoSForBackgroundProcess',
      '--disable-renderer-backgrounding',
    ],
  })
  const ctx = await browser.newContext({
    baseURL: base,
    viewport: null,
    colorScheme: 'light',
    locale: 'en-US',
    acceptDownloads: true,
    permissions: ['clipboard-write'],
  })
  await ctx.addInitScript(overlay, shownOrigin)
  const page = await ctx.newPage()
  await page.route('**/syncvault-chunks/**', async (route) => {
    if (route.request().method() === 'PUT') await wait(150)
    await route.continue()
  })
  // The folders are made before the Files page first asks for its list.
  await page.route('**/*AuthService/Register', async (route) => {
    const response = await route.fetch()
    const { session } = await response.json()
    for (const name of ['Contracts', 'Design']) {
      const r = await rpc(
        'FileService/CreateFolder',
        { name, idempotencyKey: crypto.randomUUID() },
        session.accessToken,
      )
      assert(r.ok, `CreateFolder: ${r.status}`)
    }
    await route.fulfill({ response })
  })

  let at = [1080, 300]
  // Waiting on the server or an animation is dull, and long on a busy machine: play such a span in at most
  // `max` seconds.
  const spans = []
  const quick = async (max, action) => {
    const from = Date.now() / 1000
    await action()
    spans.push({ from, to: Date.now() / 1000, max })
  }
  const warp = (t) =>
    spans.reduce((out, { from, to, max }) => {
      const spent = Math.max(0, Math.min(t, to) - from)
      return out - spent * Math.max(0, 1 - max / (to - from))
    }, t)

  // Fixed eased steps, one per 30th of a second: as smooth on a slow machine, then played at the right speed.
  const glide = (ms, step) =>
    quick(ms / 1000, async () => {
      const steps = Math.round(ms / 33)
      for (let i = 1; i <= steps; i++) {
        const t = i / steps
        await step(t < 0.5 ? 4 * t ** 3 : 1 - (-2 * t + 2) ** 3 / 2)
        await wait(25)
      }
    })
  async function move(target) {
    let box
    await quick(0.05, async () => {
      await target.waitFor()
      box = await target.boundingBox()
    })
    const to = [box.x + Math.min(box.width / 2, 140), box.y + box.height / 2]
    const from = at
    const ms = Math.min(
      420,
      200 + Math.hypot(to[0] - from[0], to[1] - from[1]) * 0.4,
    )
    await glide(ms, (k) =>
      page.mouse.move(
        from[0] + (to[0] - from[0]) * k,
        from[1] + (to[1] - from[1]) * k,
      ),
    )
    at = to
  }
  async function click(target) {
    await move(target)
    await wait(60)
    await page.mouse.down()
    await wait(90)
    await page.mouse.up()
  }
  const type = async (label, text, root = page) => {
    await click(root.getByLabel(label, { exact: true }))
    await quick(0.2 + text.length * 0.035, () =>
      page.keyboard.type(text, { delay: 8 }),
    )
  }
  const scroll = async (top) => {
    const from = await page.evaluate(() => window.scrollY)
    await glide(600, (k) =>
      page.evaluate(
        (y) => window.scrollTo({ top: y, behavior: 'instant' }),
        from + (top - from) * k,
      ),
    )
    await wait(100)
  }
  const button = (name) => page.getByRole('button', { name, exact: true })

  await page.goto('/home')
  await page.getByRole('heading', { level: 1 }).waitFor()
  await page.evaluate(() => document.fonts.ready)
  await page.mouse.move(...at)
  await wait(600)

  const frames = []
  const cdp = await ctx.newCDPSession(page)
  cdp.on('Page.screencastFrame', ({ data, metadata, sessionId }) => {
    const path = join(work, `f${String(frames.length).padStart(5, '0')}.jpg`)
    writeFileSync(path, data, 'base64')
    frames.push({ path, t: metadata.timestamp })
    cdp.send('Page.screencastFrameAck', { sessionId }).catch(() => {})
  })
  // JPEG at 96 looks the same as PNG here and encodes fast enough not to slow the page down.
  await cdp.send('Page.startScreencast', { format: 'jpeg', quality: 96 })
  await wait(600)

  // 1. Home: a file goes into the demo window and arrives on the phone.
  const tryIt = page.getByRole('region', { name: 'Try SyncVault' })
  await scroll((await tryIt.boundingBox()).y - 24)
  await click(button('launch-photo.jpg'))
  await quick(1.6, () =>
    page.getByText('launch-photo.jpg is on the phone too.').waitFor(),
  )
  await wait(400)
  await scroll(0)

  // 2. The folder: sign in, then shuffle to the sign-up tab.
  await click(page.getByRole('banner').getByRole('link', { name: 'Sign in' }))
  await wait(350)
  await click(page.getByRole('link', { name: 'Create an account' }))
  await wait(350)
  await click(button('Use a password instead'))
  await type('Email', email)
  await type('Display name', 'Ada Lovelace')
  await type('Password', password)
  await click(button('Create account'))

  // 3. Files: upload with block progress.
  const row = (name) => page.getByRole('row', { name, exact: true })
  const submitted = Date.now() / 1000
  let listed
  await quick(0.15, async () => {
    await row('Design').waitFor()
    await wait(150)
    listed = Date.now() / 1000
  })
  await wait(250)
  const chooser = page.waitForEvent('filechooser')
  await click(button('Upload'))
  const uploads = [
    file('budget-2027.xlsx', 84),
    file('demo-cut.mp4', 8 * 1024),
    file('launch-photo.jpg', 3300),
    file('project-brief.pdf', 410),
  ]
  // From disk: sending buffers to the browser would hold the picture still for seconds.
  const paths = uploads.map((f) => {
    const path = join(work, f.name)
    writeFileSync(path, f.buffer)
    return path
  })
  await quick(3.2, async () => {
    await (await chooser).setFiles(paths)
    await page.getByText('Uploads finished').waitFor()
  })
  await wait(400)
  await click(button('Clear'))
  for (const f of uploads) await row(f.name).waitFor()
  await wait(300)

  // 4. Grid and back.
  await click(button('Grid view'))
  await wait(700)
  await click(button('List view'))
  await wait(400)

  // 5. A public link with a password.
  await click(page.getByLabel('Select launch-photo.jpg'))
  await click(button('Get link'))
  const dialog = page.getByRole('dialog')
  await wait(300)
  await type('Password (optional)', 'open sesame', dialog)
  const created = page.waitForResponse('**/*LinkService/CreateLink')
  await click(dialog.getByRole('button', { name: 'Create link' }))
  let url
  await quick(0.5, async () => {
    url = base + (await (await created).json()).urlPath
    await dialog.getByRole('textbox', { name: 'Public link URL' }).waitFor()
  })
  await wait(300)
  await click(dialog.getByRole('button', { name: 'Copy' }))
  await dialog.getByRole('button', { name: 'Copied' }).waitFor()
  await wait(600)

  // 6. The visitor opens and unlocks it.
  await quick(0.3, () => page.goto(url))
  await wait(500)
  await type('Password', 'open sesame')
  // Unlocking a single file starts its download and leaves the form up: load the link again to show the file.
  const downloaded = page.waitForEvent('download')
  await click(page.getByRole('button', { name: 'Open' }))
  await quick(0.6, async () => {
    await downloaded
    await page.goto(url)
    await page.getByRole('button', { name: 'Download' }).waitFor()
  })
  await move(page.getByRole('button', { name: 'Download' }))
  await wait(1600)
  const end = Date.now() / 1000
  await cdp.send('Page.stopScreencast')
  await browser.close()

  // Leave out the loading placeholder between signing up and the list (frames can arrive late, so done here).
  for (let i = frames.length - 1; i >= 0; i--)
    if (frames[i].t > submitted && frames[i].t < listed) frames.splice(i, 1)
  // No picture stands still for more than 0.8 s, except the closing one.
  const times = [...frames.map((f) => warp(f.t)), warp(end)]
  let last = times[0]
  frames.forEach((f, i) => {
    const hold = times[i + 1] - times[i]
    f.t = last
    last += i === frames.length - 1 ? hold : Math.min(hold, 0.8)
  })
  // Whatever a slow machine still adds is taken out evenly (the assert below fails past 1.3x).
  const speed = Math.max(1, Math.min(1.3, (last - times[0]) / 27.5))
  for (const f of frames) f.t = times[0] + (f.t - times[0]) / speed
  last = times[0] + (last - times[0]) / speed
  console.log(`speed ${speed.toFixed(2)}x, ${frames.length} frames captured`)
  // Frames arrive only when the screen changes, so resample them into an even 18 fps sequence.
  // (ffmpeg's concat demuxer would round each duration to 40 ms and make the motion uneven.)
  const count = Math.round((last - frames[0].t) * fps)
  const even = join(work, 'even')
  mkdirSync(even, { recursive: true })
  for (let i = 0, n = 0; i < count; i++) {
    while (frames[n + 1]?.t <= frames[0].t + i / fps) n++
    linkSync(frames[n].path, join(even, `${String(i).padStart(5, '0')}.jpg`))
  }
  const length = count / fps
  // The last 0.4 s fades into the first frame, so the loop has no jump.
  const out = join(media, 'demo.webp')
  const fit = `scale=1600:-2:flags=lanczos,format=yuv420p,settb=AVTB`
  ffmpeg(
    ...['-framerate', `${fps}`, '-i', join(even, '%05d.jpg')],
    ...[
      '-loop',
      '1',
      '-framerate',
      `${fps}`,
      '-t',
      '0.4',
      '-i',
      frames[0].path,
    ],
    '-filter_complex',
    `[0]${fit}[a];[1]${fit}[b];[a][b]xfade=duration=0.4:offset=${(length - 0.4).toFixed(3)}`,
    ...['-c:v', 'libwebp_anim', '-quality', '82', '-compression_level', '5'],
    ...['-loop', '0', out],
  )
  console.log(`demo.webp ${length.toFixed(1)} s, ${statSync(out).size} bytes`)
  assert(length > 20 && length < 30, 'video length out of 20-30 s')
  assert(statSync(out).size < 5e6, 'demo.webp over 5 MB')
}

/** A still as WebP, with a hairline so light screens keep their edge on a white README. */
async function shot(page, name) {
  await page.mouse.move(0, 0)
  await wait(500)
  const png = join(work, `${name}.png`)
  await page.screenshot({ path: png, animations: 'disabled' })
  const out = join(media, `${name}.webp`)
  ffmpeg(
    ...['-i', png, '-vf', 'drawbox=c=0xd5dcd9:t=2'],
    ...['-c:v', 'libwebp', '-quality', '90', out],
  )
  console.log(`${name}.webp ${statSync(out).size} bytes`)
  assert(statSync(out).size < 3e5, `${name}.webp over 300 KB`)
}

async function stills(email) {
  const browser = await chromium.launch()
  const ctx = await browser.newContext({
    baseURL: base,
    viewport: { width: 1200, height: 800 },
    deviceScaleFactor: 2,
    colorScheme: 'light',
  })
  await ctx.addInitScript(() =>
    localStorage.setItem('sv.passkey_prompt_dismissed', '1'),
  )
  const page = await ctx.newPage()
  await page.goto('/login')
  await page.getByRole('heading', { name: 'Sign in' }).waitFor()
  await page.evaluate(() => document.fonts.ready)
  await shot(page, 'signin')

  await page.getByLabel('Email').fill(email)
  await page.getByLabel('Password').fill(password)
  const login = page.waitForResponse('**/*AuthService/Login')
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  const token = (await (await login).json()).session.accessToken
  const extra = [
    file('interview.mp3', 5200),
    file('meeting-notes.md', 6),
    file('brand-kit.zip', 9400),
    file('site-mockup.png', 1240),
  ]
  await page.getByLabel('Upload files').setInputFiles(extra)
  await page.getByText('Uploads finished').waitFor({ timeout: 60_000 })
  await page.getByRole('button', { name: 'Clear', exact: true }).click()
  for (const f of extra)
    await page.getByRole('row', { name: f.name, exact: true }).waitFor()
  await page.reload()
  await page.getByRole('row', { name: 'site-mockup.png' }).waitFor()
  await page.getByText(/ of .* used/).waitFor()
  await shot(page, 'files')
  await page.emulateMedia({ colorScheme: 'dark' })
  await shot(page, 'files-dark')
  await page.emulateMedia({ colorScheme: 'light' })
  await page.setViewportSize({ width: 390, height: 844 })
  await shot(page, 'phone')
  await browser.close()
  return token
}

const email = await freeEmail()
await video(email)
// Deleted afterwards, so the next run can use the same address.
await remove(await stills(email))
if (!process.env.DEMO_WORK) rmSync(work, { recursive: true, force: true })
