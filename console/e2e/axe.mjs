// axe-core accessibility checks for the browser checks (crawler and Playwright
// projects). Serious and critical violations fail unless the committed
// baseline, e2e/baselines/axe.json, names the rule for that screen with a
// reason. The baseline is a ratchet: remove an entry when its cause is fixed.
import fs from 'node:fs'
import { AxeBuilder } from '@axe-core/playwright'

export const AXE_TAGS = ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa']
export const FAILING_IMPACTS = new Set(['serious', 'critical'])

const baselineFile = new URL('./baselines/axe.json', import.meta.url)

export function loadAxeBaseline() {
  const data = JSON.parse(fs.readFileSync(baselineFile, 'utf8'))
  for (const entry of data.allowed) {
    if (!entry.rule || !entry.screen || !entry.reason) throw Error('Each axe baseline entry needs rule, screen and reason: ' + JSON.stringify(entry))
  }
  return data.allowed
}

/** True when the baseline allows this rule on this screen (node key or route). */
export const allowed = (baseline, rule, screen) => baseline.some((e) => e.rule === rule && (e.screen === '*' || screen === e.screen || screen.startsWith(e.screen + ' ')))

/**
 * Runs axe on the whole page. Returns every serious or critical violation,
 * each marked `allowed` when the baseline covers it.
 */
export async function axeScan(page, screen, baseline) {
  const result = await new AxeBuilder({ page }).withTags(AXE_TAGS).analyze()
  return result.violations
    .filter((v) => FAILING_IMPACTS.has(v.impact))
    .map((v) => ({
      rule: v.id,
      impact: v.impact,
      help: v.help,
      screen,
      targets: v.nodes.slice(0, 5).map((n) => n.target.join(' ')),
      html: v.nodes.slice(0, 5).map((n) => n.html.slice(0, 300)),
      nodes: v.nodes.length,
      allowed: allowed(baseline, v.id, screen),
    }))
}

export const describeViolation = (v) => `${v.rule} (${v.impact}, ${v.nodes} node${v.nodes === 1 ? '' : 's'}): ${v.help} at ${v.targets.join(', ')}`
