// Seed for the skillsplex screenshots (see ../docs-screens.mjs).
export async function seed(k) {
  // body of async function seed(k)
  // SkillsPlex: deployed skill servers (Servers tab), the skill catalog (Catalog tab) and the reported
  // invocation history (Invocations tab). The catalog needs no seeding: the three built-in skill bundles
  // (code-review, research, writing) ship with the API.
  const expect = (label, r, ...ok) => {
    if (!ok.includes(r.status)) throw new Error(`skillsplex seed: ${label} answered ${r.status}: ${r.text.slice(0, 300)}`)
    return r
  }

  // 1. Catalog: the three built-in skill templates must be there.
  const catalog = expect('catalog', await k.api('GET', '/api/v1/catalog?plane=skillsplex&page_size=50'), 200).json
  for (const id of ['code-review', 'research', 'writing']) {
    if (!catalog.templates?.some((t) => t.id === id)) throw new Error(`skillsplex seed: built-in skill template ${id} missing from the catalog`)
  }

  // 2. Deployed skill servers: real deploys through the deploy engine from catalog templates (the Kubernetes
  //    client is a no-op locally, so the engine records each instance as running). The writing bundle stays
  //    undeployed so the catalog still has something to deploy.
  const server = {}
  for (const [template_id, display_name] of [['code-review', 'pr-reviewer'], ['research', 'research-desk']]) {
    const inst = expect(`deploy ${display_name}`, await k.api('POST', '/api/v1/instances', { plane: 'skillsplex', template_id, display_name, config: {} }), 201).json
    if (inst.status !== 'running' || !inst.scopes?.some((s) => s.startsWith('skill:invoke:'))) throw new Error(`skillsplex seed: ${display_name} deployed as ${inst.status} with scopes ${JSON.stringify(inst.scopes)}`)
    server[display_name] = inst.id
  }
  const listed = expect('list servers', await k.api('GET', '/api/v1/skills/servers'), 200).json
  for (const id of Object.values(server)) {
    const s = listed.find((x) => x.instance_id === id)
    if (!s || !s.skills.length || !s.skill_bundle) throw new Error(`skillsplex seed: server ${id} missing or without skills/bundle in /skills/servers`)
    expect(`manifest ${id}`, await k.api('GET', `/skills/${id}/.well-known/skills.json`), 200)
  }

  // 3. Invocation history. These are agent-reported records (POST /api/v1/skills/invocations; the API does not
  //    execute skills), spread over the last hours. Agents are the registered tutor-agent and the agent ids the
  //    other seeds use. Durations are real numbers; one failed record omits user and duration on purpose, so
  //    those render as "unknown" (the agent died before it measured them), never as 0.
  const hex = (n) => Array.from({ length: n }, () => Math.floor(Math.random() * 16).toString(16)).join('')
  const ago = (min) => new Date(Date.now() - min * 60_000).toISOString()
  const rev = server['pr-reviewer'], res = server['research-desk']
  const traceA = hex(32), traceB = hex(32)
  const rows = [
    { agent_id: 'tutor-agent', instance_id: res, skill_name: 'search', user_id: 'dana@localhost', status: 'success', started_at: ago(190), duration_ms: 1840, trace_id: traceA, span_id: hex(16) },
    { agent_id: 'tutor-agent', instance_id: res, skill_name: 'synthesize', user_id: 'dana@localhost', status: 'success', started_at: ago(188), duration_ms: 4120, trace_id: traceA, span_id: hex(16) },
    { agent_id: 'research-agent', instance_id: res, skill_name: 'search', user_id: 'developer@localhost', status: 'success', started_at: ago(140), duration_ms: 2260, trace_id: hex(32), span_id: hex(16) },
    { agent_id: 'support-agent', instance_id: rev, skill_name: 'review_pr', user_id: 'developer@localhost', status: 'success', started_at: ago(95), duration_ms: 6380, trace_id: traceB, span_id: hex(16) },
    { agent_id: 'support-agent', instance_id: rev, skill_name: 'suggest_tests', user_id: 'developer@localhost', status: 'success', started_at: ago(93), duration_ms: 3050, trace_id: traceB, span_id: hex(16) },
    { agent_id: 'docs-assistant', instance_id: res, skill_name: 'synthesize', user_id: 'developer@localhost', status: 'failed', error: 'upstream timeout while fetching sources', started_at: ago(61), duration_ms: 30000, trace_id: hex(32), span_id: hex(16) },
    { agent_id: 'local-agent', instance_id: rev, skill_name: 'review_pr', user_id: 'dana@localhost', status: 'success', started_at: ago(34), duration_ms: 5710, trace_id: hex(32), span_id: hex(16) },
    { agent_id: 'research-agent', instance_id: res, skill_name: 'synthesize', status: 'failed', error: 'missing scope: skill:invoke:synthesize', started_at: ago(17), trace_id: hex(32), span_id: hex(16) },
    { agent_id: 'tutor-agent', instance_id: res, skill_name: 'search', user_id: 'dana@localhost', status: 'success', started_at: ago(6), duration_ms: 1530, trace_id: hex(32), span_id: hex(16) },
  ]
  for (const row of rows) {
    const r = expect(`record ${row.agent_id} ${row.skill_name}`, await k.api('POST', '/api/v1/skills/invocations', row), 201).json
    if (r.status !== row.status || r.trace_id !== row.trace_id) throw new Error(`skillsplex seed: invocation echoed back unexpectedly: ${JSON.stringify(r)}`)
  }
  const hist = expect('list invocations', await k.api('GET', '/api/v1/skills/invocations?limit=100'), 200).json
  if (hist.length < rows.length) throw new Error(`skillsplex seed: expected at least ${rows.length} invocations, got ${hist.length}`)
  if (!hist.some((i) => i.status === 'failed') || !hist.some((i) => i.duration_ms == null && i.user_id == null)) throw new Error('skillsplex seed: failed / unknown-field invocations missing')
  console.log('skillsplex seed: servers', JSON.stringify(server), 'invocations', hist.length)
}

// Captures: ids written to docs-site/static/img/console/<id>.webp.
export async function capture({ page, go, shot, top }) {
  await go('/skillsplex')
  await page.getByRole('heading', { name: 'SkillsPlex' }).waitFor()
  await page.getByText('pr-reviewer').first().waitFor()
  await shot('skillsplex-servers')

  await page.getByRole('tab', { name: /^Invocations/ }).click()
  await page.getByText('review_pr').first().waitFor()
  await shot('skillsplex-invocations')
}

export const name = 'skillsplex'
