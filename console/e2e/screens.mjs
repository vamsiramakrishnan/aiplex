// Walks every Console route as a given caller, capturing screenshots (desktop
// and phone, light and dark), console errors, failed requests and the
// accessibility scan for each screen.
//
//   node e2e/screens.mjs --harness harness.json --console http://127.0.0.1:19090 \
//        [--as admin|deployer|norole] [--out e2e/shots] [--variants 1440-light,1440-dark,390-light,390-dark]
import fs from 'node:fs'
import { launchBrowser, unexpectedProblems, parseArgs, loadHarness, newSession, settle, shotPath, a11yScan, Report } from './lib.mjs'

const args = parseArgs()
const h = loadHarness(args.harness ?? 'harness.json')
const base = args.console ?? 'http://127.0.0.1:19090'
const out = args.out ?? 'e2e/shots'
const who = args.as ?? 'admin'
const variants = (args.variants ?? '1440-light,1440-dark,390-light,390-dark').split(',')
const token = { admin: h.admin_token, deployer: h.deployer_token, norole: h.norole_token, anonymous: null }[who]

if (token === undefined) throw new Error('Expected a seeded role or anonymous')
if (!variants.every(v => /^\d{3,4}-(light|dark)$/.test(v))) throw new Error('Invalid viewport or theme')

export const ROUTES = [
  ['overview', '/overview'], ['dashboard', '/dashboard'], ['mcplex', '/mcplex'], ['a2aplex', '/a2aplex'], ['llmplex', '/llmplex'],
  ['skillsplex', '/skillsplex'], ['clientplex', '/clientplex'], ['quotaplex', '/quotaplex'], ['usage', '/usage'], ['agents', '/agents'],
  ['access-points', '/access-points'], ['access-point-new', '/access-points/new'], ['access-point-local', '/access-points/local'],
  ['access-point-edit', '/access-points/local/edit'], ['marketplace', '/marketplace'], ['memory', '/memory'],
  ['me', '/me'], ['my-budgets', '/me/budgets'], ['inspectionplex', '/inspectionplex'], ['approvals', '/approvals'],
  ['integrations', '/integrations'], ['quota-budgets', '/quotaplex/budgets'], ['organization', '/quotaplex/organization'],
  ['oauth-profiles', '/identity/oauth-profiles'], ['agent-federation', '/identity/agents'],
  ['fleet', '/fleet'], ['rings', '/fleet/rings'], ['devices', '/fleet/devices'], ['policies', '/policies'],
  ['hooks', '/hooks'], ['audit', '/audit'], ['alerts', '/alerts'], ['networking', '/networking'],
  ['platform', '/platform'], ['tenants', '/tenants'],
  ['user-identity', '/identity/users'], ['runs', '/runs'], ['deploy', '/deploy'], ['permissions', '/permissions'],
]

const report = new Report()
const browser = await launchBrowser()
const summary = []
for (const v of variants) {
  const [w, theme] = v.split('-')
  const s = await newSession(browser, base, token, { width: Number(w), height: w === '390' ? 844 : 900, dark: theme === 'dark' })
  const routes = who === 'anonymous' ? [['login', '/login']] : ROUTES
  for (const [name, route] of routes) {
    s.problems.length = 0
    await s.page.goto(base + route)
    await settle(s.page, 200)
    await s.page.screenshot({ path: shotPath(`${out}/${who}`, `${name}-${v}.png`), fullPage: true })
    const a11y = await a11yScan(s.page)
    const url = new URL(s.page.url()).pathname
    const problems = await unexpectedProblems(s)
    summary.push({ who, variant: v, name, route, landed: url, problems, a11y })
    console.log(`${who} ${v} ${name} -> ${url} problems=${problems.length} a11y=${a11y.length}`)
    for (const p of problems) console.log(`     ${p.kind}: ${p.text}`)
    for (const i of a11y) console.log(`     a11y ${i.rule}: ${i.el}`)
    const label = `${who} ${name} ${v}`
    report.ok(`${label} stays on the expected page`, url === route, url)
    report.ok(`${label} loads without browser or API errors`, problems.length === 0)
    report.ok(`${label} passes accessibility and layout checks`, a11y.length === 0)
    report.ok(`${label} renders the requested screen`, !await s.page.getByRole('heading', { name: /^(Could not open this screen|Page not found)$/ }).count())
  }
  await s.context.close()
}
await browser.close()
fs.writeFileSync(shotPath(`${out}/${who}`, 'summary.json'), JSON.stringify(summary, null, 1))
report.finish()
