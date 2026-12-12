// Runs on the disposable tools/consolee2e stack. The seeded workload represents one enrolled laptop.
import { a11yScan, launchBrowser, loadHarness, newSession, parseArgs, Report } from './lib.mjs'

const args = parseArgs()
const h = loadHarness(args.harness ?? 'harness.json')
const base = args.console ?? 'http://127.0.0.1:19090'
for (const url of [base, h.api_url]) {
  if (!['127.0.0.1', 'localhost', '[::1]'].includes(new URL(url).hostname)) throw Error('Fleet checks require a loopback harness')
}
const report = new Report()
const ring = 'e2e-pilot'
const rollout = 'e2e-upgrade'
const digest = 'a'.repeat(64)
const previous = 'b'.repeat(64)
async function send(method, path, body, token = h.admin_token) {
  const r = await fetch(h.api_url + '/api/v1/fleet/' + path, {
    method, redirect: 'error', headers: { Authorization: 'Bearer ' + token, 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
  if (!r.ok) throw Error(path + ' returned ' + r.status + ' ' + (await r.json()).code)
  return r.json()
}
async function files(receipt_id, digest, action = 'current') {
  await send('POST', 'receipts', {
    kind: 'files', receipt_id, observed_at: new Date().toISOString(),
    files: { stage: 'verify', digest, decisions: [{ path: '/etc/claude-code/managed-settings.json', action }] },
  }, h.workload_token)
}
await send('PUT', 'rings/' + ring, { id: ring, gate: { min_verified_percent: 100, min_verified_devices: 1, max_failed_devices: 0 } })
const device = await send('POST', 'devices', { agent: 'tutor-agent', binding: 'ci', ring, os: 'linux' })
await send('PUT', 'rollouts/' + rollout, {
  id: rollout, access_point: 'local', rings: [ring], bundles: [{ os: 'linux', digest, previous_digest: previous }],
  required_evidence: ['files'], freshness: { stale_after_seconds: 3600, offline_after_seconds: 7200 },
})
await files('before-upgrade', previous)

const browser = await launchBrowser()
try {
  const sessions = []
  for (const width of [1440, 390]) {
    const s = await newSession(browser, base, width === 390 ? h.deployer_token : h.admin_token, { width, height: 900, dark: width === 390 })
    sessions.push(s)
    const { page } = s
    page.setDefaultTimeout(8000)
    await page.goto(base + '/fleet')
    await page.getByRole('button', { name: 'Show details of ' + rollout }).click()
    const review = page.getByRole('tab', { name: 'Needs attention (1)' })
    await review.waitFor()
    report.ok(width + ' opens unresolved targets first', await review.getAttribute('aria-selected') === 'true')
    report.ok(width + ' restricts decisions by role', await page.getByRole('button', { name: 'Pause' }).isDisabled() === (width === 390))
    await page.getByRole('combobox', { name: 'Next step' }).selectOption('deploy_bundle')
    const search = page.getByRole('searchbox', { name: 'Device ID or reason' })
    await search.fill('no-match')
    await page.getByText('No devices match these filters.').waitFor()
    await search.fill('digest_pending')
    await page.getByRole('button', { name: 'Show evidence of ' + device.id }).click()
    const preview = page.getByRole('button', { name: 'Copy bundle preview command' })
    await preview.click()
    report.ok(width + ' pins both approved digests in the read-only plan',
      await page.evaluate(() => navigator.clipboard.readText()) ===
      'aiplex mdm plan --bundle transition.json --expect-digest ' + digest + ' --expect-previous-digest ' + previous)
    await page.evaluate(() => document.fonts.ready.then(() => true))
    const widths = await page.locator('main table').evaluateAll(tables => tables
      .filter(t => !t.caption.textContent.startsWith('Ring progress'))
      .map(t => [t.caption.textContent, t.clientWidth, t.parentElement.clientWidth]))
    report.ok(width + ' keeps decisions, filters, device rows and evidence within their panels', widths.every(([, w, p]) => w <= p + 1), JSON.stringify(widths))
    const issues = await a11yScan(page)
    report.ok(width + ' expanded device passes accessibility checks', !issues.length, JSON.stringify(issues).slice(0, 320))
    await page.getByRole('button', { name: 'Clear filters' }).click()
  }

  await files('conflict-receipt', digest, 'conflict')
  for (const { page } of sessions) {
    await page.getByRole('button', { name: 'Reload', exact: true }).click()
    await page.getByText('Resolve file conflict', { exact: true }).waitFor()
    await page.getByRole('button', { name: 'Show evidence of ' + device.id }).click()
    await page.getByText(/Review the diff with the file owner/).waitFor()
    report.ok('conflicts require review and withhold deployment advice', !await page.getByRole('button', { name: 'Copy bundle preview command' }).count())
  }

  await files('after-upgrade', digest)
  for (const { page, problems, context } of sessions) {
    await page.getByRole('button', { name: 'Reload', exact: true }).click()
    await page.getByRole('tab', { name: 'Needs attention (0)' }).waitFor()
    await page.getByRole('tab', { name: 'All devices (1)' }).click()
    const row = page.getByRole('table', { name: 'Devices of rollout ' + rollout })
    report.ok('fresh evidence resolves drift and removes the command', await row.getByText('verified', { exact: true }).isVisible() && !await row.getByRole('button', { name: 'Copy bundle preview command' }).count())
    await row.getByRole('button', { name: 'Show evidence of ' + device.id }).click()
    report.ok('verified evidence stays within the device table', await row.evaluate(t => t.clientWidth <= t.parentElement.clientWidth + 1))
    // Both routes display the same evidence table. Wait for the enrollment route and its own GET.
    const [enrollment] = await Promise.all([
      page.waitForResponse(r => r.request().method() === 'GET' && new URL(r.url()).pathname === '/api/v1/fleet/devices/' + device.id),
      page.waitForURL(url => url.pathname === '/fleet/devices' && url.searchParams.get('device') === device.id),
      page.getByRole('link', { name: 'View enrollment' }).click(),
    ])
    const inventory = page.getByRole('table', { name: 'Enrolled devices', exact: true })
    await inventory.getByRole('table', { name: 'Evidence from device ' + device.id, exact: true }).waitFor()
    const lookup = page.getByRole('searchbox', { name: 'Device ID', exact: true })
    report.ok('drill-through loads the enrolled device directly', enrollment.ok() && await lookup.inputValue() === device.id)
    const paged = page.waitForResponse(r => r.url().includes('/api/v1/fleet/devices?limit=25'))
    await page.getByRole('button', { name: 'Show all devices' }).click()
    report.ok('the inventory reads a bounded page', (await paged).ok())
    await page.getByRole('button', { name: 'Show details of ' + device.id }).waitFor()
    report.ok('fleet journey had no browser errors', !problems.length, JSON.stringify(problems).slice(0, 320))
    await context.close()
  }
} finally {
  await browser.close()
}
report.finish()
