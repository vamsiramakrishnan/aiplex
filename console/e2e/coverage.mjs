// Edge coverage of the Console's event-flow graph.
//
//   node e2e/coverage.mjs --graph e2e/out/graph.json --exercised e2e/out/edges [--out e2e/out/coverage.json] [--update-baseline]
//
// Compares the edges the crawler discovered (graph.json) with the edges the
// browser checks exercised (the .jsonl files graph.mjs records when
// AIPLEX_E2E_EDGES_DIR is set), prints a summary (also to
// $GITHUB_STEP_SUMMARY), writes the report and enforces the ratchet in
// e2e/baselines/edge-coverage.json: the number of discovered edges that no
// check exercises must not grow. When it shrinks, --update-baseline records
// the new list; commit it.
import fs from 'node:fs'
import path from 'node:path'
import { parseArgs } from './lib.mjs'
import { edgeKey, readExercised } from './graph.mjs'

const args = parseArgs()
const graphFile = args.graph ?? 'e2e/out/graph.json'
const exercisedDir = args.exercised ?? 'e2e/out/edges'
const outFile = args.out ?? path.join(path.dirname(graphFile), 'coverage.json')
const baselineFile = new URL('./baselines/edge-coverage.json', import.meta.url)

const graph = JSON.parse(fs.readFileSync(graphFile, 'utf8'))
const exercised = readExercised(exercisedDir)
if (!exercised.length) throw Error('No exercised edges in ' + exercisedDir + ': set AIPLEX_E2E_EDGES_DIR when running the browser checks')

const bySource = new Map()
const exercisedKeys = new Set()
for (const edge of exercised) {
  const key = edgeKey(edge)
  exercisedKeys.add(key)
  if (!bySource.has(edge.source)) bySource.set(edge.source, new Set())
  bySource.get(edge.source).add(key)
}
const discovered = graph.edges.map((e) => ({ ...e, key: edgeKey(e) }))
const covered = discovered.filter((e) => exercisedKeys.has(e.key))
const uncovered = discovered.filter((e) => !exercisedKeys.has(e.key))
const discoveredKeys = new Set(discovered.map((e) => e.key))
const outside = [...exercisedKeys].filter((k) => !discoveredKeys.has(k)).sort()
const pct = discovered.length ? (100 * covered.length / discovered.length).toFixed(1) : 'unknown'

const baseline = fs.existsSync(baselineFile) ? JSON.parse(fs.readFileSync(baselineFile, 'utf8')) : null
const known = new Set(baseline?.uncovered ?? [])
const fresh = uncovered.filter((e) => !known.has(e.key))
const nowCovered = [...known].filter((k) => !uncovered.some((e) => e.key === k))

const report = {
  kind: 'console-edge-coverage',
  nodes: graph.nodes.length,
  edges_discovered: discovered.length,
  edges_exercised: covered.length,
  edges_uncovered: uncovered.length,
  coverage_percent: pct,
  edges_exercised_outside_crawl: outside.length,
  frontier: graph.frontier?.length ?? null,
  baseline_uncovered: baseline ? baseline.uncovered.length : null,
  by_source: Object.fromEntries([...bySource].map(([source, keys]) => [source, { edges: keys.size, in_graph: [...keys].filter((k) => discoveredKeys.has(k)).length }]).sort()),
  uncovered: uncovered.map(({ from, action, to, roles }) => ({ from, action, to, roles })),
  new_uncovered: fresh.map((e) => e.key),
}
fs.mkdirSync(path.dirname(outFile), { recursive: true })
fs.writeFileSync(outFile, JSON.stringify(report, null, 1) + '\n')

const lines = [
  '### Console event-flow graph coverage',
  '',
  `| Measure | Value |`,
  `| --- | --- |`,
  `| Screen states (nodes) | ${report.nodes} |`,
  `| Edges discovered by the crawler | ${report.edges_discovered} |`,
  `| Edges exercised by the browser checks | ${report.edges_exercised} (${pct}%) |`,
  `| Discovered edges never exercised | ${report.edges_uncovered} (baseline ${report.baseline_uncovered ?? 'none'}) |`,
  `| Edges exercised outside the crawl | ${report.edges_exercised_outside_crawl} |`,
  `| Controls the crawler left unexplored | ${report.frontier ?? 'unknown'} |`,
  '',
  ...[...bySource].sort().map(([source, keys]) => `- ${source}: ${keys.size} edges, ${[...keys].filter((k) => discoveredKeys.has(k)).length} in the graph`),
  '',
]
if (fresh.length) lines.push('Edges discovered but never exercised that the baseline does not list:', '', ...fresh.map((e) => '- `' + e.key + '`'), '')
console.log(lines.join('\n'))
console.log('Uncovered edges:\n' + uncovered.map((e) => '  ' + e.key + ' ' + e.to.join(' | ')).join('\n'))
if (process.env.GITHUB_STEP_SUMMARY) fs.appendFileSync(process.env.GITHUB_STEP_SUMMARY, lines.join('\n') + '\n')

if (args['update-baseline']) {
  const data = {
    comment: 'Discovered Console event-flow edges that no browser check exercises (source node --action-->). coverage.mjs fails when there are more than these; regenerate with --update-baseline after adding coverage, never to accept new uncovered edges.',
    uncovered: uncovered.map((e) => e.key).sort(),
  }
  fs.writeFileSync(baselineFile, JSON.stringify(data, null, 1) + '\n')
  console.log('Wrote ' + data.uncovered.length + ' uncovered edges to the baseline')
} else if (!baseline) {
  console.log('FAIL no baseline: run with --update-baseline and commit e2e/baselines/edge-coverage.json')
  process.exitCode = 1
} else if (uncovered.length > baseline.uncovered.length) {
  console.log(`FAIL ${uncovered.length} discovered edges are never exercised, more than the baseline's ${baseline.uncovered.length}. Exercise the new screens' edges in an E2E check (see console/README.md).`)
  process.exitCode = 1
} else if (uncovered.length < baseline.uncovered.length) {
  console.log(`note ${baseline.uncovered.length - uncovered.length} fewer uncovered edges than the baseline (${nowCovered.length} baseline edges now covered or gone): run with --update-baseline and commit it to lock in the gain`)
}
