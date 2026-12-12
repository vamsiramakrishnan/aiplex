// End-to-end setup against tools/consolee2e and the actual CLI.
// node console/e2e/setup.mjs --harness harness.json [--console http://127.0.0.1:19090]
import { spawnSync } from 'node:child_process'
import { mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { a11yScan, launchBrowser, loadHarness, newSession, parseArgs, Report } from './lib.mjs'

const args = parseArgs()
const h = loadHarness(args.harness ?? 'harness.json')
const base = args.console ?? 'http://127.0.0.1:19090'
const cli = resolve(process.env.AIPLEX_BIN ?? fileURLToPath(new URL('../../bin/aiplex', import.meta.url)))
const report = new Report()
const clients = ['codex', 'claude-code', 'gemini-cli', 'antigravity', 'branchyard']
const clipboard = (page) => page.evaluate(() => navigator.clipboard.readText())
for (const url of [base, h.api_url]) {
  if (!['127.0.0.1', 'localhost', '[::1]'].includes(new URL(url).hostname)) throw Error('Setup checks require a loopback harness')
}

// Compare clipboard text exactly. Never pass browser text to a shell or
// inherit any workstation-specific client paths, credentials or settings.
function preview(client, copied) {
  const argv = ['connect', 'local', '--client', client, '--write', '--dry-run']
  if (copied !== ['aiplex', ...argv].join(' ')) throw Error(`Unexpected preview command for ${client}`)
  const home = mkdtempSync(join(tmpdir(), 'aiplex-setup-'))
  try {
    const file = join(home, 'branchyard.toml')
    const original = '# Existing project\n'
    writeFileSync(file, original)
    const run = spawnSync(cli, argv, {
      cwd: home, encoding: 'utf8', timeout: 15000,
      env: { HOME: home, PATH: process.env.PATH, AIPLEX_URL: h.api_url, AIPLEX_TOKEN: h.admin_token },
    })
    report.ok(`${client} preview runs on the CLI`, run.status === 0 && run.stdout.includes('Dry run: nothing was written.'), `exit ${run.status}`)
    report.ok(`${client} preview keeps the token private`, !(run.stdout + run.stderr).includes(h.admin_token))
    // The CLI may initialize an empty ~/.aiplex directory.
    const files = readdirSync(home, { recursive: true, withFileTypes: true }).filter(entry => !entry.isDirectory())
    report.ok(`${client} preview leaves files intact`, files.length === 1 && readFileSync(file, 'utf8') === original)
  } finally {
    rmSync(home, { recursive: true, force: true })
  }
}

async function verifyClients(page, width) {
  await page.goto(base + '/access-points')
  const search = page.getByRole('searchbox', { name: 'Search access points' })
  await search.fill('no-such-access-point-or-resource')
  await page.getByRole('button', { name: 'Clear search' }).click()
  await search.fill('MoCk-GpT')
  const open = page.getByRole('button', { name: 'Connect a client to local', exact: true })
  await open.click()
  const dialog = page.getByRole('dialog', { name: 'Connect a client to local' })
  for (const client of clients) {
    await dialog.getByRole('combobox', { name: 'Harness or client' }).selectOption(client)
    await dialog.getByRole('button', { name: 'Show connection details' }).click()
    // Simultaneous foreground and background transitions invert the colors
    // of this toggle and pass through unreadable intermediate frames.
    const swapsColors = await dialog.getByRole('button', { name: 'Hide connection details' }).evaluate(el => {
      const transitions = new Set(el.getAnimations().map(a => a.transitionProperty))
      return transitions.has('color') && transitions.has('background-color')
    })
    report.ok(`${width} ${client} keeps the toggle readable while switching states`, !swapsColors)
    await dialog.getByRole('button', { name: 'Copy preview command' }).click()
    const copied = await clipboard(page)
    if (width === 390) preview(client, copied)
    report.ok(`${width} ${client} previews a local write`, copied === `aiplex connect local --client ${client} --write --dry-run`)
    report.ok(`${width} ${client} has no horizontal modal overflow`, await dialog.evaluate(el =>
      [el, el.lastElementChild].every(node => node.scrollWidth <= node.clientWidth + 1)))
    const issues = await a11yScan(page)
    report.ok(`${width} ${client} passes accessibility checks`, issues.length === 0, issues.map(i => i.rule + ' ' + i.el).join(', '))
  }
  await page.keyboard.press('Escape')
  await dialog.waitFor({ state: 'hidden' })
  report.ok(`${width} Escape restores focus to the selected row`, await open.evaluate(el => document.activeElement === el))
}

async function verifyManagedRequest(page) {
  await page.goto(base + '/overview')
  const setup = page.getByRole('region', { name: 'Client setup' })
  const toggle = page.getByRole('button', { name: /^(Set up a client|Hide setup)$/ })
  await toggle.waitFor()
  // A fresh empty harness auto-opens setup when the summary arrives.
  // Do not click the same button after it changes to “Hide setup”.
  await toggle.evaluate(el => { if (el.getAttribute('aria-expanded') === 'false') el.click() })
  await setup.getByLabel('Access point', { exact: true }).selectOption('local')
  await setup.getByRole('button', { name: 'Choose client' }).click()
  const dialog = page.getByRole('dialog', { name: 'Connect a client to local' })
  await dialog.getByRole('button', { name: 'Show connection details' }).click()
  await dialog.getByRole('button', { name: 'Copy openai base URL' }).click()
  const url = await clipboard(page)
  if (url !== `${h.api_url}/ap/local/v1`) throw Error('Unexpected local model URL')
  await dialog.getByRole('button', { name: 'Close' }).click()
  const response = await fetch(url + '/chat/completions', {
    method: 'POST', redirect: 'error', signal: AbortSignal.timeout(15000),
    headers: { Authorization: `Bearer ${h.admin_token}`, 'Content-Type': 'application/json' },
    body: JSON.stringify({ model: 'mock-gpt', messages: [{ role: 'user', content: 'Check setup' }] }),
  })
  await response.text()
  const id = response.headers.get('X-Aiplex-Request-Id')
  if (!response.ok || !id) throw Error(`Mock request failed or missing request ID (${response.status})`)
  await setup.getByRole('button', { name: 'Check latest request' }).click()
  await setup.getByText(id, { exact: true }).waitFor()
  await setup.getByRole('link', { name: 'View managed requests' }).click()
  const filters = page.getByRole('form', { name: 'Usage filters' })
  report.ok('Usage filters carry the access point and source',
    await filters.getByLabel('Access point', { exact: true }).inputValue() === 'local'
    && await filters.getByLabel('Source', { exact: true }).inputValue() === 'managed')
  await page.getByRole('region', { name: 'Requests', exact: true }).getByRole('button', { name: /Open details for record/ }).first().click()
  const record = page.getByRole('dialog', { name: 'Usage record detail' })
  await record.getByText(id, { exact: true }).waitFor()
  report.ok('Mock request ID matches Overview and the newest managed record', (await record.textContent()).includes('mock-gpt'))
}

const browser = await launchBrowser()
try {
  for (const width of [390, 1280]) {
    const { context, page, problems } = await newSession(browser, base, h.admin_token, { width, height: 850, dark: width === 390 })
    try {
      page.setDefaultTimeout(15000)
      await verifyClients(page, width)
      if (width === 1280) await verifyManagedRequest(page)
      report.ok(`${width} setup completed without browser or HTTP errors`, problems.length === 0, problems.map(p => p.kind).join(', '))
    } catch (error) {
      report.ok(`${width} setup ran to completion`, false, error.message.split('\n')[0])
    } finally {
      await context.close()
    }
  }
} finally {
  await browser.close()
}
report.finish()
