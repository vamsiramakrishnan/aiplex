// The event-flow graph of the Console: screen -> action -> screen.
//
// A node is a screen state: the normalized route (identifiers replaced by
// :id, query values dropped) plus the key UI state (the selected in-page tab
// and the open modal dialog). An action is the control that was used: its
// kind and accessible name, with row-specific names folded into one family
// ("Details for …") and digits replaced by #. An edge is identified by its
// source node and action; the destination is recorded beside it.
//
// The crawler (crawl.mjs) builds the graph of edges it discovers. Every other
// browser check records the edges it exercises through the same page script,
// so both sides compute keys with one function. coverage.mjs compares them.
import fs from 'node:fs'
import path from 'node:path'

/**
 * Runs in the page (serialized into an init script); it must not close over
 * anything in this module. Exposes window.__aiplexGraph.
 */
export function graphKit() {
  const params = [
    [/^\/access-points\/new$/, '/access-points/new'],
    [/^\/access-points\/[^/]+\/edit$/, '/access-points/:id/edit'],
    [/^\/access-points\/[^/]+$/, '/access-points/:id'],
    [/^\/instances\/[^/]+$/, '/instances/:id'],
  ]
  const families = /^(Connect a client to|Details for|Open details for record|Inspect|Show details of|Copy) .+$/i
  const route = (href) => {
    const url = new URL(href, location.href)
    let p = url.pathname
    while (p.length > 1 && p.endsWith('/')) p = p.slice(0, -1)
    for (const [re, to] of params) if (re.test(p)) { p = to; break }
    const keys = [...new Set(url.searchParams.keys())].sort()
    return p + (keys.length ? '?' + keys.join('&') : '')
  }
  // Text content as an accessible name is computed: aria-hidden and
  // display:none parts left out, a space around every non-inline element.
  const contentText = (el) => {
    let out = ''
    for (const node of el.childNodes) {
      if (node.nodeType === Node.TEXT_NODE) out += node.textContent
      else if (node.nodeType === Node.ELEMENT_NODE && node.getAttribute('aria-hidden') !== 'true') {
        const display = getComputedStyle(node).display
        if (display === 'none') continue
        out += display === 'inline' ? contentText(node) : ' ' + contentText(node) + ' '
      }
    }
    return out
  }
  // The accessible name of a control (aria-label, aria-labelledby or its content), whitespace collapsed.
  const accessibleName = (el) => {
    const by = el.getAttribute('aria-labelledby')
    const labelled = by && by.split(/\s+/).map((id) => document.getElementById(id)?.textContent ?? '').join(' ')
    return (el.getAttribute('aria-label') || labelled || contentText(el)).replace(/\s+/g, ' ').trim()
  }
  const clean = (text) => text.replace(families, '$1 …').replace(/\d+/g, '#')
  const nameOf = (el) => el ? clean(accessibleName(el)) : ''
  const controlOf = (target) => target instanceof Element ? target.closest('button, a[href], summary, [role=tab], [role=option]') : null
  const kindOf = (el) => el.matches('a') ? 'link' : el.matches('summary') ? 'summary' : el.matches('[role=tab]') ? 'tab' : el.matches('[role=option]') ? 'option' : 'button'
  const actionOf = (el) => {
    const kind = kindOf(el)
    if (kind === 'link') {
      const url = new URL(el.href, location.href)
      // A link to an object page is one action whatever the object is called.
      if (url.origin === location.origin && route(url.href).includes(':id')) return 'link→' + route(url.href)
      return 'link:' + nameOf(el)
    }
    return kind + ':' + nameOf(el)
  }
  const nodeOf = () => {
    const dialog = [...document.querySelectorAll('[role="dialog"][aria-modal="true"]')].pop()
    const main = document.querySelector('main')
    const tabs = main ? [...main.querySelectorAll('[role=tab][aria-selected=true]')].filter((t) => !dialog?.contains(t)).map(nameOf) : []
    let key = route(location.href)
    for (const tab of tabs) key += ' [tab:' + tab + ']'
    if (dialog) key += ' [dialog:' + nameOf(dialog) + ']'
    return key
  }
  return { route, accessibleName, nameOf, controlOf, actionOf, nodeOf }
}

// Records each click on a control as an edge. The source node and action are
// taken before the application handles the click; the destination once the
// page has been quiet for 300 ms (at most 3 s), or not at all when the page is
// left first. Edge identity does not depend on the destination.
function recorder() {
  let seq = 0
  document.addEventListener('click', (event) => {
    const kit = window.__aiplexGraph
    const el = kit?.controlOf(event.target)
    if (!el || !window.__aiplexEdge) return
    const id = ++seq
    window.__aiplexEdge({ id, from: kit.nodeOf(), action: kit.actionOf(el) })
    let timer
    const done = () => { observer.disconnect(); clearTimeout(timer); clearTimeout(limit); window.__aiplexEdge({ id, to: kit.nodeOf() }) }
    const observer = new MutationObserver(() => { clearTimeout(timer); timer = setTimeout(done, 300) })
    observer.observe(document.documentElement, { subtree: true, childList: true, attributes: true, characterData: true })
    timer = setTimeout(done, 300)
    const limit = setTimeout(done, 3000)
  }, true)
}

export const kitScript = `window.__aiplexGraph = (${graphKit.toString()})();`

/** Adds the graph kit to every page of a context. */
export async function installGraphKit(context) {
  await context.addInitScript({ content: kitScript })
}

/**
 * Records the edges the pages of this context exercise into
 * $AIPLEX_E2E_EDGES_DIR/<source>-<pid>.jsonl. Does nothing when the variable is unset.
 */
export async function recordEdges(context, source) {
  const dir = process.env.AIPLEX_E2E_EDGES_DIR
  if (!dir) return
  fs.mkdirSync(dir, { recursive: true })
  const file = path.join(dir, `${source.replace(/[^\w.-]+/g, '_')}-${process.pid}.jsonl`)
  const pending = new Map()
  const pageIds = new WeakMap()
  let pages = 0
  const track = (page) => { pageIds.set(page, ++pages) }
  context.pages().forEach(track)
  context.on('page', track)
  const write = (edge) => fs.appendFileSync(file, JSON.stringify({ from: edge.from, action: edge.action, to: edge.to ?? null, source }) + '\n')
  await context.exposeBinding('__aiplexEdge', ({ page }, edge) => {
    const key = (page ? pageIds.get(page) : 0) + ':' + edge.id
    if (edge.from !== undefined) { pending.set(key, edge); return }
    const open = pending.get(key)
    if (!open) return
    pending.delete(key)
    write({ ...open, to: edge.to })
  })
  const flush = () => { for (const edge of pending.values()) write(edge); pending.clear() }
  context.on('close', flush)
  await context.addInitScript({ content: `(${recorder.toString()})();` })
}

/** Reads every exercised edge in a directory of .jsonl files. */
export function readExercised(dir) {
  if (!dir || !fs.existsSync(dir)) return []
  const out = []
  for (const name of fs.readdirSync(dir).filter((f) => f.endsWith('.jsonl')).sort()) {
    for (const line of fs.readFileSync(path.join(dir, name), 'utf8').split('\n')) if (line.trim()) out.push(JSON.parse(line))
  }
  return out
}

export const edgeKey = (edge) => edge.from + ' --' + edge.action + '-->'
