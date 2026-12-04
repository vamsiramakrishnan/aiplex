// Seed for the quotaplex screenshots (see ../docs-screens.mjs).
export async function seed(k) {
  // body of async function seed(k)
  const expect = (label, r, ...ok) => {
    if (!ok.includes(r.status)) throw new Error(`quotaplex seed: ${label} answered ${r.status}: ${r.text.slice(0, 300)}`)
    return r
  }
  const bob = { token: k.h.norole_token }

  // 1. A small budget tree. The local stack prices a model request at 0.001 USD and a tool call at 0.002 USD
  //    (mock tariff, not provider prices), so limits are small to make the counters move.
  //    engineering is the parent and has no members of its own: it counts what its children draw.
  //    Budgets select by access point or principal, both verified facts rather than headers.
  const budget = async (spec) => expect(`budget ${spec.id}`, await k.api('PUT', `/api/v1/budgets/${spec.id}`, spec, { headers: { 'If-Match': '0' } }), 200, 201)
  const cost = (amount) => ({ unit: 'cost', currency: 'USD', amount })
  const month = { kind: 'calendar', unit: 'month', time_zone: 'UTC' }
  for (const spec of [
    { id: 'engineering', display_name: 'Engineering', limit: cost('0.16'), window: month, on_unknown_cost: 'deny', thresholds: [50, 80, 100] },
    { id: 'platform', display_name: 'Platform team', parent: 'engineering', limit: cost('0.08'), window: month, members: { access_points: ['local'] }, include_tool_calls: true, on_unknown_cost: 'deny', thresholds: [50, 80, 100] },
    { id: 'research', display_name: 'Research team', parent: 'engineering', limit: cost('0.05'), window: month, members: { access_points: ['team-research'] }, on_unknown_cost: 'deny', thresholds: [50, 80, 100] },
    { id: 'deploy-checks', display_name: 'Deploy checks', limit: { unit: 'requests', amount: '200' }, window: { kind: 'calendar', unit: 'day', time_zone: 'UTC' }, members: { principals: [k.h.deployer_principal] }, thresholds: [50, 80, 100] },
    { id: 'bob-sandbox', display_name: 'Bob sandbox', limit: { unit: 'requests', amount: '4' }, window: { kind: 'rolling', hours: 24 }, members: { principals: [k.h.norole_principal] }, thresholds: [50, 100] },
  ]) await budget(spec)

  // The harness's two QoS access points have no quota binding in the local quota policy, so the Overview would
  // warn that they reject requests. Take their QoS block off (a real API call) so the frames show a healthy stack.
  for (const id of ['batch-pool', 'premium-chat']) {
    const cur = expect(`access point ${id}`, await k.api('GET', `/api/v1/access-points/${id}`), 200).json
    const { qos, ...spec } = cur.spec
    expect(`access point ${id} without qos`, await k.api('PUT', `/api/v1/access-points/${id}`, spec, { headers: { 'If-Match': String(cur.revision) } }), 200)
  }

  // 2. Traffic that draws from them, through the gateway on the mock upstreams.
  //    platform: chat and tool calls on the local access point (admin caller).
  for (let i = 0; i < 34; i++) expect('platform chat', await k.chat('local', 'mock-gpt', { content: `Summarize incident ${i}` }), 200)
  const init = await k.mcp('local', 'initialize', { protocolVersion: '2025-06-18', capabilities: {}, clientInfo: { name: 'docs', version: '1' } })
  expect('mcp initialize', init, 200)
  for (let i = 0; i < 4; i++) expect('platform tool', await k.mcp('local', 'tools/call', { name: 'local-tools__echo', arguments: { text: `ping ${i}` } }, { id: 10 + i }), 200)
  //    research: model calls through the 'fast' alias, so the budget is well used but not exhausted.
  for (let i = 0; i < 44; i++) expect('research chat', await k.chat('team-research', 'fast', { content: `Literature question ${i}` }), 200)
  //    ci-bots: Dana (deployer) is granted the model scopes by an operator (a real API call), then makes a few requests.
  k.cli('agents', 'user-scopes', 'set', k.h.deployer_principal, '--scopes', 'llm:model:mock-gpt,llm:surface:local-models:*')
  for (let i = 0; i < 6; i++) expect('dana chat', await k.chat('local', 'mock-gpt', { token: k.h.deployer_token, content: `nightly check ${i}` }), 200)
  //    bob-sandbox: the fifth request is refused because the budget of 4 is used up.
  for (let i = 0; i < 4; i++) expect('bob chat', await k.chat('local', 'mock-gpt', { ...bob, content: `bob ${i}` }), 200)
  const refused = await k.chat('local', 'mock-gpt', { ...bob, content: 'bob once more' })
  if (refused.status !== 429) throw new Error(`quotaplex seed: bob's request over the budget answered ${refused.status}, want 429: ${refused.text.slice(0, 300)}`)

  // 3. Check that the counters are real: every budget has spent something, none reads as unknown.
  for (const id of ['platform', 'research', 'deploy-checks', 'bob-sandbox', 'engineering']) {
    const s = expect(`status ${id}`, await k.api('GET', `/api/v1/budgets/${id}/status`), 200).json
    if (!s.spent || Number(s.spent) <= 0) throw new Error(`quotaplex seed: budget ${id} shows spent=${JSON.stringify(s.spent)}, expected real usage`)
  }
}

// Captures: ids written to docs-site/static/img/console/<id>.webp.
export async function capture({ page, go, shot, top }) {
  await go('/quotaplex')
  await page.getByRole('heading', { name: 'Records' }).waitFor()
  await page.getByRole('button', { name: /^Show details of / }).first().waitFor()
  // Open the record whose detail says the most (a click shows it under the table).
  const buttons = page.getByRole('button', { name: /^Show details of / })
  const n = await buttons.count()
  let best = { i: -1, len: 0 }
  for (let i = 0; i < n; i++) {
    await buttons.nth(i).click()
    await page.waitForTimeout(250)
    const len = await page.getByRole('main').innerText().then((t) => t.length)
    if (len > best.len) best = { i, len }
  }
  if (best.i < 0) throw new Error('quotaplex: no records to open')
  await buttons.nth(best.i).click()
  await page.waitForTimeout(400)
  await top(page.getByRole('heading', { name: 'Records' }))
  await shot('quotaplex-records')

  await go('/quotaplex/budgets')
  await page.getByRole('button', { name: 'Show details of platform' }).click()
  await page.getByText('Bob sandbox').first().waitFor()
  await shot('quotaplex-budgets', { height: 1400 })
}

export const name = 'quotaplex'
