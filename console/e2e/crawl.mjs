// Exercise read-only journeys on the seeded loopback Console, one role at a time.
// node e2e/crawl.mjs --harness harness.json [--depth 3] [--max-actions 80] [--out e2e/out] [--axe off]
//
// Writes the event-flow graph it discovers (screen -> action -> screen, see
// graph.mjs) to <out>/graph.json and the axe-core results for every screen
// state it reaches to <out>/axe-report.json. Serious and critical axe
// violations fail unless e2e/baselines/axe.json allows them.
import fs from 'node:fs'
import path from 'node:path'
import { launchBrowser, unexpectedProblems, parseArgs, loadHarness, newSession, settle, Report } from './lib.mjs'
import { axeScan, describeViolation, loadAxeBaseline } from './axe.mjs'
import { edgeKey } from './graph.mjs'

const args = parseArgs()
const h = loadHarness(args.harness ?? 'harness.json')
const base = new URL(args.console ?? 'http://127.0.0.1:19090').origin
const maxDepth = Number(args.depth ?? 3)
const maxActions = Number(args['max-actions'] ?? 80)
if (![maxDepth, maxActions].every(n => Number.isSafeInteger(n) && n > 0)) throw Error('Depth and action budget must be positive integers')
if (!['127.0.0.1', 'localhost', '[::1]'].includes(new URL(base).hostname)) throw Error('Run the crawler on a loopback Console')
const out = args.out ?? 'e2e/out'
const runAxe = args.axe !== 'off'
const axeBaseline = loadAxeBaseline()

const common = ['/overview', '/usage', '/access-points', '/marketplace', '/memory', '/approvals', '/me']
const operator = [
  ...common, '/identity/users', '/identity/oauth-profiles', '/identity/agents', '/skillsplex', '/a2aplex', '/mcplex',
  '/llmplex', '/inspectionplex', '/quotaplex', '/quotaplex/budgets', '/quotaplex/organization', '/clientplex',
  '/audit', '/alerts', '/policies', '/hooks', '/runs', '/networking', '/integrations', '/agents', '/fleet', '/platform',
]
const seeds = {
  admin: [...operator, '/tenants', '/dashboard', '/permissions', '/setup', '/billing/reconcile'],
  deployer: [...operator, '/dashboard'],
  norole: [...common, '/permissions'],
}
const consolePaths = new Set([...seeds.admin, '/me/budgets', '/deploy', '/fleet/devices', '/fleet/rings'])
const report = new Report()
// Keep room in the nightly job for builds, browser installation and the scripted flows.
const deadline = Date.now() + 12 * 60_000
const started = Date.now()

// The event-flow graph: nodes are screen states, edges are (source node, action) with their destinations.
const nodes = new Map()
const edges = new Map()
const offered = new Map()
const axeResults = []
const axeScanned = new Set()
const addNode = (role, state) => {
  const node = nodes.get(state.node) ?? { id: state.node, title: state.title ?? null, roles: new Set() }
  node.roles.add(role)
  nodes.set(state.node, node)
}
const addEdge = (role, from, action, to) => {
  const key = edgeKey({ from, action })
  const edge = edges.get(key) ?? { from, action, to: new Set(), roles: new Set() }
  edge.to.add(to)
  edge.roles.add(role)
  edges.set(key, edge)
}
const pathOf = url => url.pathname + url.search + url.hash
const routeOf = page => pathOf(new URL(page.url()))

// Only open views, never submit, rate, test a provider or confirm changes. A
// second guard at the network boundary rejects writes even if a label changes.
const view = /^(?:Set up a client|Choose client|Check latest request|Show connection details|Show FinOps breakdown|More filters|Browse deployment templates|(?:Connect a client to|Details for|Open details for record|Inspect|Show details of) .+)$/i
const forbidden = /\b(?:delete|remove|revoke|purge|reset|confirm|sign out|logout|approve|reject|suspend|disable|save|apply|submit|publish|rotate|restart|cancel)\b/i

async function scan(page) {
  return page.evaluate(() => {
    const kit = window.__aiplexGraph
    const main = document.querySelector('main')
    const dialog = document.querySelector('[role="dialog"][aria-modal="true"]')
    const root = dialog ?? main
    if (!main) throw Error('Missing Console main landmark')
    const controls = []
    for (const el of root.querySelectorAll('button, a[href], details:not([open]) > summary')) {
      if (!el.checkVisibility() || !el.getClientRects().length || el.closest('[inert], [aria-disabled=true], [aria-hidden=true]')) continue
      if (el.matches(':disabled, [download], [target="_blank"]')) continue
      if (el.tagName === 'BUTTON' && el.type !== 'button') continue
      const kind = el.matches('a') ? 'link' : el.matches('summary') ? 'summary' : el.matches('[role=tab]') ? 'tab' : 'button'
      const label = kit.accessibleName(el)
      if (!label) continue
      const href = kind === 'link' ? el.href : ''
      const key = href || kind + ':' + label
      controls.push({ kind, label, href, key, action: kit.actionOf(el), rawHref: el.getAttribute('href'), active: el.matches('[aria-selected=true], [aria-expanded=true]') })
    }
    const fields = Object.fromEntries([...root.querySelectorAll('dt')].map(dt => [dt.innerText, dt.nextElementSibling?.innerText]))
    return {
      controls, title: main.querySelector('h1')?.innerText, text: root.innerText.trim(),
      denied: Boolean(main.querySelector('[role=alert][aria-label="Access denied"]')),
      unknownCost: fields['Cost basis'] === 'unknown' && fields.Cost !== 'unknown',
      dialog: Boolean(dialog),
      node: kit.nodeOf(),
    }
  })
}

function safeControls(state) {
  const seen = new Set()
  return state.controls.filter(item => {
    if (item.active || forbidden.test(item.label) || (item.kind === 'button' && !view.test(item.label))) return false
    if (item.href) {
      const url = new URL(item.href)
      if (url.origin !== base || !(consolePaths.has(url.pathname) || /^\/(?:access-points|instances)\/[^/]+$/.test(url.pathname))) return false
      if (forbidden.test(url.pathname + url.search)) return false
    }
    // Sample one row of a repeated table action, not dozens of near-identical requests.
    const family = item.key.replace(/^(button:(?:Open details for record|Details for|Connect a client to|Inspect)) .+$/i, '$1')
    if (seen.has(family)) return false
    seen.add(family)
    return true
  })
}

async function inspect(s, role, name) {
  // A lazy route may still show the previous heading while React loads its chunk.
  await s.page.locator('main h1:visible').first().waitFor()
  await settle(s.page, 140)
  await s.page.locator('main h1:visible').first().waitFor()
  const state = await scan(s.page)
  const problems = await unexpectedProblems(s)
  s.problems.length = 0
  report.ok(name + ' browser and HTTP', !problems.length, problems.map(p => p.kind === 'http' ? p.text.split('?')[0] + ' (' + p.status + ')' : p.kind).join(', '))
  const path = new URL(s.page.url()).pathname
  const denied = (role === 'norole' && path === '/permissions')
    || (role === 'deployer' && ['/dashboard', '/quotaplex/organization'].includes(path))
  if (path === '/quotaplex' && role === 'deployer') {
    report.ok(name + ' keeps attempt inspection available and explains the missing scope',
      state.text.includes('Inspect an attempt') && state.text.includes('aiplex:quota:read'))
  }
  const accessOK = path === '/runs'
    ? state.title === (role === 'deployer' ? 'You need permission to read runs' : 'Runs')
    : state.denied === denied
  report.ok(name + ' renders the expected access state',
    Boolean(state.title && state.text) && !['Page not found', 'Could not open this screen'].includes(state.title) && accessOK,
    'heading=' + (state.title || 'none') + ' denied=' + state.denied)
  const invalid = /\bNaN\b|\bundefined\b|\[object Object\]|\bInvalid Date\b/.exec(state.text)
  report.ok(name + ' renders valid values', !invalid && !state.unknownCost, invalid?.[0] ?? 'unknown record cost rendered as a value')
  addNode(role, state)
  // axe once per role and screen state; replays reach the same states again.
  if (runAxe && !axeScanned.has(role + ' ' + state.node)) {
    axeScanned.add(role + ' ' + state.node)
    const found = await axeScan(s.page, state.node, axeBaseline)
    for (const v of found) {
      axeResults.push({ role, ...v })
      if (!v.allowed) report.ok(role + ' ' + state.node + ' has no serious or critical axe violations', false, describeViolation(v))
    }
  }
  return state
}

async function click(page, parent, item) {
  const root = parent.dialog ? page.getByRole('dialog') : page.locator('main')
  let target
  // Replay can arrive before a lazy table has rendered. Let Playwright
  // wait for the saved row or URL instead of matching a transient index.
  if (item.kind === 'summary') target = root.locator('summary').filter({ hasText: item.label })
  else if (item.kind === 'link') {
    const href = await page.evaluate(raw => CSS.escape(raw), item.rawHref)
    target = root.locator(`a[href="${href}"]:visible`)
  } else {
    target = root.getByRole(item.kind, { name: item.label, exact: true }).and(root.locator('button[type=button]:enabled'))
    await target.first().waitFor()
    if (await target.first().evaluate(el => el.matches('[aria-selected=true], [aria-expanded=true]'))) {
      throw Error('Restored control was already active')
    }
  }
  await target.first().click({ timeout: 3000 })
  if (item.kind === 'tab') await target.and(root.locator('[aria-selected=true]')).first().waitFor()
  if (item.kind === 'summary' && !await target.first().evaluate(el => el.parentElement.open)) throw Error('Disclosure did not open')
}

async function crawl(role, s) {
  const { page } = s
  page.setDefaultTimeout(5000)
  await s.context.route('**/*', route => {
    const req = route.request()
    if (new URL(req.url()).origin === base && ['GET', 'HEAD', 'OPTIONS'].includes(req.method())) return route.continue()
    report.ok(role + ' read-only requests', false, 'blocked ' + req.method() + ' ' + new URL(req.url()).pathname)
    return route.abort()
  })
  const destinations = new Set()
  const queue = []
  let visits = 0, clicks = 0, deepest = 0, attempted = 0

  // Each path starts at a reproducible URL. Replay every parent interaction
  // after a fresh navigation, even when the URL alone did not change.
  function discover(seed, trail, state, previous = []) {
    const fresh = safeControls(state).filter(item => !previous.some(old => old.key === item.key))
    for (const item of fresh) offered.set(edgeKey({ from: state.node, action: item.action }), { from: state.node, action: item.action })
    if (trail.length + 1 >= maxDepth) return
    const children = []
    for (const item of fresh) {
      if (item.href) {
        if (destinations.has(item.href)) continue
        destinations.add(item.href)
      }
      children.push({ seed, trail: [...trail, item] })
    }
    // Give newly opened drawers and tab panels a turn before the next seed's controls.
    if (trail.length) queue.unshift(...children)
    else {
      // Sample one control per screen before spending the budget on a second row.
      children.forEach((child, i) => queue.push({ ...child, priority: i }))
      queue.sort((a, b) => a.priority - b.priority)
    }
  }

  for (const seed of seeds[role].slice(0, maxActions)) {
    destinations.add(base + seed)
    queue.push({ seed, trail: [], priority: -1 })
  }
  while (queue.length && attempted++ < maxActions) {
    if (Date.now() >= deadline) throw Error('Console crawl exceeded twelve minutes during ' + role)
    const { seed, trail } = queue.shift()
    const name = role + ' ' + [seed, ...trail.map(c => c.label)].join(' → ')
    const failures = report.failures.length
    try {
      await page.goto(base + seed)
      let state = await inspect(s, role, role + ' ' + seed)
      if (routeOf(page) !== seed) throw Error('Unexpected seed redirect to ' + routeOf(page))
      let previous = []
      for (const item of trail) {
        const from = routeOf(page)
        const before = state
        previous = before.controls
        await click(page, before, item)
        if (item.href) await page.waitForURL(item.href, { timeout: 4000 })
        state = await inspect(s, role, name)
        addEdge(role, before.node, item.action, state.node)
        if (item.href && page.url() !== item.href) throw Error('Unexpected link destination ' + routeOf(page))
        if (from === routeOf(page) && before.dialog === state.dialog && before.text === state.text && item.kind !== 'tab' && item.kind !== 'summary') {
          throw Error('No visible change after clicking ' + item.label)
        }
      }
      if (report.failures.length !== failures) continue
      if (trail.length) clicks++
      else visits++
      deepest = Math.max(deepest, trail.length + 1)
      discover(seed, trail, state, previous)
    } catch (error) {
      report.ok(name, false, error.message.split('\n')[0])
    }
  }
  if (maxActions >= 80 && maxDepth >= 3) report.ok(role + ' reaches a nested view', deepest >= 3)
  report.note(role + ': ' + visits + ' seed routes, ' + clicks + ' verified controls, depth ' + deepest)
}

const browser = await launchBrowser()
try {
  for (const [role, token] of [['admin', h.admin_token], ['deployer', h.deployer_token], ['norole', h.norole_token]]) {
    // The crawler discovers edges; it does not count as exercising them.
    const s = await newSession(browser, base, token, { record: false })
    try { await crawl(role, s) } finally { await s.context.close() }
  }
} finally {
  await browser.close()
}

const byKey = (a, b) => (a.from + a.action < b.from + b.action ? -1 : 1)
const graph = {
  kind: 'console-event-flow-graph',
  depth: maxDepth,
  max_actions: maxActions,
  nodes: [...nodes.values()].map(n => ({ id: n.id, title: n.title, roles: [...n.roles].sort() })).sort((a, b) => (a.id < b.id ? -1 : 1)),
  edges: [...edges.values()].map(e => ({ from: e.from, action: e.action, to: [...e.to].sort(), roles: [...e.roles].sort() })).sort(byKey),
  // Safe controls the crawler saw but did not use within its depth and action budget.
  frontier: [...offered.entries()].filter(([key]) => !edges.has(key)).map(([, e]) => e).sort(byKey),
}
fs.mkdirSync(out, { recursive: true })
fs.writeFileSync(path.join(out, 'graph.json'), JSON.stringify(graph, null, 1) + '\n')
fs.writeFileSync(path.join(out, 'axe-report.json'), JSON.stringify({ tags: 'wcag2a, wcag2aa, wcag21a, wcag21aa, wcag22aa', impacts: 'serious, critical', scanned: axeScanned.size, violations: axeResults }, null, 1) + '\n')
report.note('graph: ' + graph.nodes.length + ' nodes, ' + graph.edges.length + ' edges, ' + graph.frontier.length + ' controls left unexplored')
if (runAxe) report.note('axe: ' + axeScanned.size + ' screen states scanned, ' + axeResults.filter(v => !v.allowed).length + ' failing and ' + axeResults.filter(v => v.allowed).length + ' baselined serious or critical violations')
report.note('crawl took ' + Math.round((Date.now() - started) / 1000) + ' s')
report.finish()
