// GUITAR-style depth-bounded Console crawler that exercises every enabled,
// non-destructive control for admin, deployer, and no-role callers against
// runtime error and "unknown is never zero" UI oracles.
//
// Usage:
//   node e2e/crawl.mjs --harness /tmp/console-e2e/harness.json [--depth 3] [--max-actions 80]
import { chromium, parseArgs, loadHarness, newSession, settle, Report } from './lib.mjs'

const args = parseArgs()
const h = loadHarness(args.harness ?? 'harness.json')
const base = args.console ?? 'http://127.0.0.1:19090'
const maxDepth = Math.max(1, Number(args.depth ?? 3))
const maxActions = Math.max(10, Number(args['max-actions'] ?? 80))

const destructiveRe = /\b(delete|remove|revoke|suspend|sign out|signout|logout|reset|confirm)\b/i
const badUnknownRe = /\bNaN\b|\bundefined\b|\[object Object\]|\$0\.00\b|\bInvalid Date\b/
const SEED_ROUTES = {
  admin: [
    '/marketplace', '/memory', '/approvals', '/identity/users', '/identity/oauth-profiles', '/identity/agents',
    '/skillsplex', '/a2aplex', '/mcplex', '/quotaplex/budgets', '/quotaplex/organization', '/clientplex',
    '/access-points', '/audit', '/alerts', '/policies', '/hooks', '/runs', '/networking',
    '/integrations', '/agents', '/fleet', '/platform', '/tenants', '/dashboard', '/permissions',
  ],
  deployer: [
    '/marketplace', '/memory', '/approvals', '/identity/users', '/skillsplex', '/a2aplex', '/mcplex',
    '/quotaplex/budgets', '/clientplex', '/access-points', '/audit', '/alerts', '/policies', '/hooks',
    '/runs', '/networking', '/integrations', '/agents', '/fleet', '/platform',
  ],
  norole: ['/overview', '/marketplace', '/memory', '/approvals', '/usage', '/access-points'],
}

const report = new Report()
const browser = await chromium.launch()

async function collectControls(page, origin) {
  return page.evaluate((orig) => {
    const visible = (el) => {
      const r = el.getBoundingClientRect()
      const s = getComputedStyle(el)
      return r.width > 0 && r.height > 0 && s.visibility !== 'hidden' && s.display !== 'none'
    }
    const items = []
    for (const el of document.querySelectorAll('a[href], button:not([disabled]), [role="tab"]:not([aria-disabled="true"]), [role="button"]:not([aria-disabled="true"])')) {
      if (!visible(el)) continue
      if (el.getAttribute('aria-disabled') === 'true') continue
      const tag = el.tagName.toLowerCase()
      const type = (el.getAttribute('type') || '').toLowerCase()
      if (tag === 'button' && type === 'submit') continue
      let href = ''
      if (tag === 'a') {
        const rawHref = el.getAttribute('href') || ''
        if (!rawHref || rawHref.startsWith('#') || rawHref.startsWith('mailto:') || rawHref.startsWith('javascript:')) continue
        try {
          const u = new URL(el.href, orig)
          if (u.origin !== orig) continue
          href = u.pathname + u.search
        } catch {
          continue
        }
      }
      const label = (el.getAttribute('aria-label') || el.textContent || el.getAttribute('title') || '').replace(/\s+/g, ' ').trim()
      if (!label && !href) continue
      const inNav = Boolean(el.closest('nav, aside, header'))
      const isTab = el.getAttribute('role') === 'tab'
      const key = href ? `href:${href}` : `${tag}:${el.getAttribute('role') || ''}:${label.slice(0, 60)}`
      items.push({ key, label, href, inNav, isTab })
    }
    return items
  }, origin)
}

function checkPage(role, route, s) {
  const unexpected = s.problems.splice(0, s.problems.length)
  report.ok(`${role} ${route}: no console, page, network, or HTTP >=400 errors`, unexpected.length === 0, JSON.stringify(unexpected))
  return s.page.textContent('main').then((text) => {
    const clean = (text ?? '').trim()
    const bad = badUnknownRe.exec(clean)
    report.ok(`${role} ${route}: main renders without NaN/undefined/$0.00/Invalid Date`, !bad, bad ? `matched ${bad[0]} in ${clean.slice(0, 160)}` : '')
  })
}

async function clickControl(page, item, origin) {
  if (item.href) {
    await page.goto(origin + item.href)
    return
  }
  await page.evaluate(({ label, isTab }) => {
    const visible = (el) => {
      const r = el.getBoundingClientRect()
      const s = getComputedStyle(el)
      return r.width > 0 && r.height > 0 && s.visibility !== 'hidden' && s.display !== 'none'
    }
    const sel = isTab
      ? '[role="tab"]:not([aria-disabled="true"])'
      : 'button:not([disabled]), [role="button"]:not([aria-disabled="true"])'
    for (const el of document.querySelectorAll(sel)) {
      if (!visible(el) || el.getAttribute('type') === 'submit') continue
      const text = (el.getAttribute('aria-label') || el.textContent || el.getAttribute('title') || '').replace(/\s+/g, ' ').trim()
      if (text === label) {
        el.click()
        return true
      }
    }
    return false
  }, { label: item.label, isTab: item.isTab })
}

for (const [role, token] of [['admin', h.admin_token], ['deployer', h.deployer_token], ['norole', h.norole_token]]) {
  console.log(`\n== crawl (${role}, depth=${maxDepth})`)
  const s = await newSession(browser, base, token)
  const { page } = s
  const visitedStates = new Set()
  const queue = []

  await page.goto(base + '/')
  await settle(page, 400)
  await checkPage(role, '/', s)
  visitedStates.add('/')

  for (const seedRoute of SEED_ROUTES[role] ?? []) {
    queue.push({ route: '/', control: { key: `href:${seedRoute}`, label: seedRoute, href: seedRoute, inNav: false, isTab: false }, depth: 1 })
  }

  const initialControls = await collectControls(page, base)
  for (const c of initialControls) {
    if (destructiveRe.test(c.label)) continue
    queue.push({ route: new URL(page.url()).pathname, control: c, depth: 1 })
  }

  let actions = 0
  while (queue.length > 0 && actions < maxActions) {
    const next = queue.shift()
    if (!next || next.depth > maxDepth) continue
    const stateKey = `${next.route}=>${next.control.key}`
    if (visitedStates.has(stateKey)) continue
    visitedStates.add(stateKey)
    actions++

    if (new URL(page.url()).pathname !== next.route) {
      await page.goto(base + next.route)
      await settle(page, 250)
      s.problems.length = 0
    }
    await clickControl(page, next.control, base)
    await settle(page, 250)

    const curPath = new URL(page.url()).pathname
    const stepLabel = `${curPath} via ${next.control.label || next.control.href}`
    await checkPage(role, stepLabel, s)

    if (next.depth < maxDepth) {
      const discovered = await collectControls(page, base)
      // Prioritize route/tab exploration over repeated header links.
      for (const c of discovered) {
        if (destructiveRe.test(c.label)) continue
        if (c.inNav && visitedStates.has(`nav:${c.key}`)) continue
        if (c.inNav) visitedStates.add(`nav:${c.key}`)
        queue.push({ route: curPath, control: c, depth: next.depth + 1 })
      }
    }
  }
  report.note(`${role}: explored ${actions} controls up to depth ${maxDepth}`)
  await s.context.close()
}

await browser.close()
report.finish()
