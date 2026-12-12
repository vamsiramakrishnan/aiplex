// Check the same draft in Chromium and the real CLI against the disposable local API.
import { spawnSync } from 'node:child_process'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { a11yScan, launchBrowser, loadHarness, newSession, parseArgs, Report } from './lib.mjs'

const args = parseArgs()
const h = loadHarness(args.harness ?? 'harness.json')
const base = args.console ?? 'http://127.0.0.1:19090'
const report = new Report()
const model = 'mock-gpt-ha'
for (const url of [base, h.api_url]) {
  if (!['127.0.0.1', 'localhost', '[::1]'].includes(new URL(url).hostname)) throw Error('Simulation checks require a loopback harness')
}

function verifyCLI(draft) {
  const home = mkdtempSync(join(tmpdir(), 'aiplex-simulate-'))
  try {
    const cli = resolve(process.env.AIPLEX_BIN ?? 'bin/aiplex')
    for (const [expected, rule, status] of [
      ['eligible', '', 1], ['blocked', 'preview-model-block/not-this-rule', 1], ['blocked', 'preview-model-block/block-model', 0],
    ]) {
      const result = spawnSync(cli, ['access-points', 'simulate', 'local', '--model', model, '--candidate', '-', '--expect', expected, ...(rule ? ['--expect-rule', rule] : []), '-o', 'json'], {
        input: draft, cwd: home, timeout: 15000, encoding: 'utf8',
        env: { HOME: home, PATH: process.env.PATH, AIPLEX_URL: h.api_url, AIPLEX_TOKEN: h.admin_token },
      })
      report.ok(`CLI --expect ${expected} ${rule} checks the draft`, result.status === status, `exit ${result.status}`)
      const body = JSON.parse(result.stdout)
      report.ok('CLI keeps machine-readable evidence on stdout', body.outcome === 'blocked' && body.candidates.length === 2 &&
        body.candidates.every(b => b.policy_id === 'preview-model-block' && b.rule_id === 'block-model'))
      report.ok('CLI keeps credentials private', !(result.stdout + result.stderr).includes(h.admin_token))
    }
  } finally {
    rmSync(home, { recursive: true, force: true })
  }
}

async function verify(role, width) {
  const { context, page, problems } = await newSession(browser, base, h[role + '_token'], { width, height: 900, dark: width === 390 })
  const label = `${role} ${width}`
  const posts = []
  page.on('request', r => { if (r.method() === 'POST') posts.push(new URL(r.url()).pathname) })
  try {
    page.setDefaultTimeout(10000)
    await page.goto(base + '/access-points/local')
    const run = page.getByRole('button', { name: 'Simulate request' })
    await run.waitFor()
    if (role === 'deployer') {
      report.ok('Deployer sees the admin requirement', await run.isDisabled() && (await run.getAttribute('title'))?.includes('admin'))
      report.ok('No simulation for the deployer', !posts.some(p => p.endsWith('/simulate')))
      return
    }
    const panel = page.getByRole('region', { name: 'Model simulation' })
    const status = panel.getByRole('status', { name: 'Dry run result' })
    await panel.getByLabel('Model to simulate').selectOption(model)
    const toggle = panel.getByLabel('Compare a draft policy')
    await toggle.check()
    const draft = panel.getByLabel('Draft policy JSON')
    await panel.getByRole('button', { name: 'Compare policies' }).click()
    await status.waitFor()
    report.ok(`${label} compares current and draft`, (await status.textContent()).includes('Current policy · eligible. With draft · blocked.'))
    report.ok(`${label} names both denied rules`, await panel.getByText('block-model', { exact: true }).count() === 2)
    report.ok(`${label} can repeat in CI`, await panel.getByText(`aiplex access-points simulate local --model ${model} --candidate draft.json --expect blocked --expect-rule preview-model-block/block-model`).isVisible())
    if (width === 390) verifyCLI(await draft.inputValue())
    const issues = await a11yScan(page)
    report.ok(`${label} comparison accessibility`, !issues.length, issues.map(i => i.rule + ' ' + i.el).join(', '))
    await draft.fill('{')
    await status.waitFor({ state: 'detached' })
    await panel.getByRole('button', { name: 'Compare policies' }).click()
    await panel.getByRole('alert').waitFor()
    await toggle.uncheck()
    await run.click()
    await status.waitFor()
    report.ok(`${label} draft never persists`, (await status.textContent()).includes('Current policy · eligible.'))
    report.ok(`${label} three previews only`, posts.filter(p => p === '/api/v1/access-points/local/simulate').length === 3 &&
      !posts.some(p => p.startsWith('/ap/') || p.startsWith('/api/v1/policies')))
  } finally {
    report.ok(`${label} browser and API checks`, problems.length === 0, problems.map(p => p.kind).join(', '))
    await context.close()
  }
}

const browser = await launchBrowser()
try {
  await verify('admin', 390)
  await verify('admin', 1440)
  await verify('deployer', 1440)
} finally {
  await browser.close()
}
report.finish()
