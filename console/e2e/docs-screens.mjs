// Captures the Console screenshots shown in README.md and on the documentation
// site (docs-site/static/img/console/). It seeds example data through the public
// API and the aiplex CLI, then walks each module's screens at 1440x900, light
// theme, device scale 2, and writes WebP (quality 0.9, encoded by Chromium, so
// nothing beyond the pre-installed Playwright is needed).
//
// Run it with `make console-screenshots`, which builds what is needed, starts a fresh
// harness (API :18170, Console :19170, QuotaPlex tariff on, catalog seed file and
// Tape ingest token set) in a temporary directory, runs this script and stops the harness.
// By hand:
//
//   make build && (cd console && npm run build)
//   AIPLEX_CATALOG_SEED_FILE=$PWD/console/e2e/docs/catalog.json TAPE_INGEST_TOKEN=docs-tape-ingest \
//     QUOTA_TARIFF=1 API_PORT=18170 CONSOLE_PORT=19170 console/e2e/run.sh start /tmp/aiplex-docs-shots
//   node console/e2e/docs-screens.mjs --harness /tmp/aiplex-docs-shots/harness.json --console http://127.0.0.1:19170
//   console/e2e/run.sh stop /tmp/aiplex-docs-shots
//
// Seeding is NOT idempotent (it creates budgets, registrations, delegations, traffic):
// start a fresh harness for each run. QuotaPlex is seeded last because its tiny budgets
// refuse other seeds' traffic. The seeds and captures are in console/e2e/docs/, one
// module per section. Flags: --only a2aplex,llmplex (sections; seeds of the others are
// skipped, so most need the full seed), --out DIR (default docs-site/static/img/console),
// --png (also keep the PNGs), --quality 0.9 (WebP quality), --no-seed (capture only, on a
// harness that an earlier run already seeded).
import fs from 'node:fs'
import path from 'node:path'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { launchBrowser, parseArgs, loadHarness, settle } from './lib.mjs'

const here = path.dirname(fileURLToPath(import.meta.url))
const root = path.resolve(here, '..', '..')
const args = parseArgs()
const h = loadHarness(args.harness ?? 'harness.json')
const base = args.console ?? 'http://127.0.0.1:19170'
const out = path.resolve(args.out ?? path.join(root, 'docs-site/static/img/console'))
const quality = Number(args.quality ?? 0.9)
const only = args.only ? String(args.only).split(',') : null
const WIDTH = 1440
const HEIGHT = 900

/** The helpers each section's seed receives. */
function seedKit() {
  const auth = (token) => ({ Authorization: `Bearer ${token ?? h.admin_token}`, 'Content-Type': 'application/json' })
  const api = async (method, p, body, opts = {}) => {
    const r = await fetch(h.api_url + p, { method, headers: { ...auth(opts.token), ...(opts.headers ?? {}) }, body: body === undefined ? undefined : typeof body === 'string' ? body : JSON.stringify(body) })
    const text = await r.text()
    let json
    try { json = JSON.parse(text) } catch { json = undefined }
    return { status: r.status, text, json }
  }
  const cli = (...a) => execFileSync(process.env.AIPLEX_BIN ?? path.join(root, 'bin/aiplex'), a, { env: { ...process.env, AIPLEX_URL: h.api_url, AIPLEX_TOKEN: h.admin_token }, encoding: 'utf8' })
  const chat = (ap, model, { stream = false, token, content = 'Hello' } = {}) =>
    api('POST', `/ap/${ap}/v1/chat/completions`, { model, stream, ...(stream ? { stream_options: { include_usage: true } } : {}), messages: [{ role: 'user', content }] }, { token })
  const mcp = (ap, method, params, { token, id = 1 } = {}) =>
    api('POST', `/ap/${ap}/mcp`, { jsonrpc: '2.0', id, method, params }, { token, headers: { Accept: 'application/json, text/event-stream', 'MCP-Protocol-Version': '2025-06-18' } })
  return { h, api, cli, chat, mcp }
}

// Capture order. QuotaPlex seeds last: its budgets would refuse the other seeds' traffic.
const sectionNames = ['workspace', 'llmplex', 'mcplex', 'a2aplex', 'clientplex', 'skillsplex', 'quotaplex', 'operations', 'governance']
const SECTIONS = []
for (const n of sectionNames) SECTIONS.push(await import(`./docs/${n}.mjs`))
const seedOrder = [...SECTIONS.filter((s) => s.name !== 'quotaplex'), ...SECTIONS.filter((s) => s.name === 'quotaplex')]

const sections = SECTIONS.filter((s) => !only || only.includes(s.name))
const seedSections = seedOrder.filter((s) => sections.includes(s))
const k = seedKit()
for (const s of seedSections) {
  if (!s.seed || args['no-seed']) continue
  console.log(`seed ${s.name}`)
  await s.seed(k)
}

fs.mkdirSync(out, { recursive: true })
const browser = await launchBrowser()
const encoder = await browser.newPage()
const webp = (png) => encoder.evaluate(async ([data, q]) => {
  const img = new Image()
  img.src = `data:image/png;base64,${data}`
  await img.decode()
  const c = document.createElement('canvas')
  c.width = img.naturalWidth
  c.height = img.naturalHeight
  c.getContext('2d').drawImage(img, 0, 0)
  return c.toDataURL('image/webp', q).split(',')[1]
}, [png.toString('base64'), quality])

let failed = 0
for (const s of sections) {
  const context = await browser.newContext({ viewport: { width: WIDTH, height: HEIGHT }, deviceScaleFactor: 2, colorScheme: 'light' })
  await context.addInitScript((t) => {
    localStorage.setItem('aiplex_token', t)
    localStorage.setItem('aiplex_dark_mode', 'false')
  }, s.token ? h[s.token] : h.admin_token)
  const page = await context.newPage()
  const errors = []
  page.on('pageerror', (e) => errors.push(String(e)))
  const go = async (route) => { await page.goto(base + route); await settle(page, 400) }
  // Scroll an element's top just below the sticky top bar (the Console scrolls inside <main>).
  const top = async (loc) => { await loc.evaluate((el) => el.scrollIntoView({ block: 'start' })); await page.mouse.wheel(0, -80); await page.waitForTimeout(200) }
  const shot = async (id, opts = {}) => {
    if (opts.height) await page.setViewportSize({ width: WIDTH, height: opts.height })
    await page.waitForLoadState('networkidle').catch(() => {})
    await page.waitForTimeout(300)
    // No hover, no focus ring, and no error state in the frame.
    await page.mouse.move(0, 0)
    await page.evaluate(() => document.activeElement instanceof HTMLElement && document.activeElement.blur())
    await page.waitForTimeout(100)
    const bad = await page.evaluate((screen) => {
      const t = document.body.innerText
      const m = t.match(/Page not found|Something went wrong|Failed to load|Could not load|Unexpected error/i)
      const spin = document.querySelectorAll('[role="progressbar"], .animate-spin, [aria-busy="true"]').length
      // The QuotaPlex seed verifies a deliberate 429 on Bob's fifth call.
      // Keep that denial visible in the overview, and reject all other alerts.
      const toast = [...document.querySelectorAll('[role="status"]:not(:empty):not([aria-label="Dry run result"]), [role="alert"]:not(:empty)')].filter(el => !(
        (screen === 'access-points' && el.getAttribute('role') === 'status' && /^\d+ of \d+$/.test(el.textContent)) ||
        (screen === 'overview' || screen === 'client-setup') && el.querySelector('strong')?.textContent === '1 request denied in this window.' &&
        el.querySelector('a[href^="/usage?status=denied&"]')
      )).length
      // At this width no table should scroll sideways: a clipped column is a layout bug, not a screenshot.
      const wide = [...document.querySelectorAll('table')].filter((t) => t.scrollWidth > t.parentElement.clientWidth + 1).map((t) => t.querySelector('caption')?.textContent || t.querySelector('th')?.textContent || 'table')
      return { m: m?.[0], spin, toast, wide }
    }, id)
    if (bad.m || bad.spin || bad.toast) throw new Error(`${id}: frame shows ${bad.m ?? ''} spinners=${bad.spin} alerts/status=${bad.toast}`)
    if (bad.wide.length) throw new Error(`${id}: wider than its container at ${WIDTH}px: ${bad.wide.join(', ')}`)
    const png = await page.screenshot()
    if (args.png) fs.writeFileSync(path.join(out, `${id}.png`), png)
    fs.writeFileSync(path.join(out, `${id}.webp`), Buffer.from(await webp(png), 'base64'))
    if (opts.height) await page.setViewportSize({ width: WIDTH, height: HEIGHT })
    console.log(`  ${id}.webp`)
  }
  console.log(`capture ${s.name}`)
  try {
    await s.capture({ page, go, shot, top })
  } catch (e) {
    failed++
    console.log(`  FAIL ${s.name}: ${e.message}`)
  }
  for (const e of errors) { failed++; console.log(`  page error in ${s.name}: ${e}`) }
  await context.close()
}
await browser.close()
process.exitCode = failed ? 1 : 0
