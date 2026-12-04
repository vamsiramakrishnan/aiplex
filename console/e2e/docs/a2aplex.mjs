// Seed for the a2aplex screenshots (see ../docs-screens.mjs).
export async function seed(k) {
  // Reported delegation history around the seeded agent connection "local-agent".
  // Each delegation that names local-agent as callee wraps a real invocation of the
  // mock agent runtime through the API, so the records describe calls that happened.
  const user = 'developer@localhost' // the local admin that k.cli and k.api act as
  const want = (r, status, what) => {
    if (r.status !== status) throw new Error(`a2aplex seed: ${what}: expected HTTP ${status}, got ${r.status}: ${r.text.slice(0, 300)}`)
    return r.json
  }
  const report = async (body, what) => want(await k.api('POST', '/api/v1/a2a/delegations', body), 201, `record delegation ${what}`)
  const finish = async (id, body, what) => want(await k.api('PATCH', `/api/v1/a2a/delegations/${id}`, body), 200, `update delegation ${what}`)

  // 0. Deployed A2A agents (Agents tab), from the A2A templates in the catalog seed file
  //    (console/e2e/docs/catalog.json). Locally no container runs (the Kubernetes client is a no-op);
  //    the deploy engine records the instance as running with the template's task types as scopes.
  const catalog = want(await k.api('GET', '/api/v1/catalog?plane=a2aplex&page_size=50'), 200, 'A2A catalog')
  if ((catalog.total ?? 0) < 2) throw new Error(`a2aplex seed: the A2A catalog has ${catalog.total} templates; was AIPLEX_CATALOG_SEED_FILE set when the stack started?`)
  for (const [template_id, display_name] of [['agent-research', 'research-agent'], ['agent-triage', 'support-agent']]) {
    const inst = want(await k.api('POST', '/api/v1/instances', { plane: 'a2aplex', template_id, display_name, config: {} }), 201, `deploy ${display_name}`)
    if (inst.status !== 'running' || !inst.scopes?.some((s) => s.startsWith('a2a:task:'))) throw new Error(`a2aplex seed: ${display_name} deployed as ${inst.status} with scopes ${JSON.stringify(inst.scopes)}`)
  }
  const cards = want(await k.api('GET', '/api/v1/a2a/agents'), 200, 'list A2A agents')
  if (cards.length !== 2) throw new Error(`a2aplex seed: expected 2 agents, the API lists ${cards.length}`)

  // 1. support-agent hands a research task to research-agent, which asks local-agent (nested: same trace).
  const root = await report({ caller_agent_id: 'support-agent', callee_agent_id: 'research-agent', task_type: 'research', status: 'running', user_id: user }, 'support-agent -> research-agent')
  const child = await report({ caller_agent_id: 'research-agent', callee_agent_id: 'local-agent', task_type: 'query', status: 'running', user_id: user, parent_id: root.id }, 'research-agent -> local-agent')
  if (child.trace_id !== root.trace_id) throw new Error(`a2aplex seed: nested delegation did not inherit the parent trace (${child.trace_id} vs ${root.trace_id})`)
  const reply = k.cli('a2a', 'invoke', 'local-agent', '--operation', 'query', '--payload', '{"input":{"message":"Find the refund policy for annual plans"}}')
  if (!reply.includes('mock-agent')) throw new Error(`a2aplex seed: unexpected reply from local-agent: ${reply.slice(0, 300)}`)
  await finish(child.id, { status: 'completed' }, 'research-agent -> local-agent')
  await finish(root.id, { status: 'completed' }, 'support-agent -> research-agent')

  // 2. docs-assistant asks local-agent for stream-query. The API refuses it (under --quota-tariff it answers
  //    503 QUOTA_COVERAGE_UNAVAILABLE: the operation has no quota binding, so QuotaPlex fails closed), and the
  //    collector reports the delegation as failed with the API's answer.
  const failed = await report({ caller_agent_id: 'docs-assistant', callee_agent_id: 'local-agent', task_type: 'stream-query', status: 'running', user_id: user }, 'docs-assistant -> local-agent')
  const refused = await k.api('POST', '/api/v1/a2a/connections/local-agent/invoke', { operation: 'stream-query', payload: { input: { message: 'Summarise the release notes' } } })
  if (refused.status < 400) throw new Error(`a2aplex seed: expected the API to refuse stream-query, got HTTP ${refused.status}`)
  await finish(failed.id, { status: 'failed', error: `local-agent refused stream-query: HTTP ${refused.status} ${refused.json?.code ?? ''} ${refused.json?.message ?? ''}`.trim() }, 'docs-assistant -> local-agent')

  // 3. A delegation reported as started, with no completion yet (pending: its duration is unknown).
  const pending = JSON.parse(k.cli('a2a', 'delegate', '--caller', 'research-agent', '--callee', 'local-agent', '--task', 'summarise', '--user', user, '-o', 'json'))
  if (pending.status !== 'pending') throw new Error(`a2aplex seed: expected a pending delegation, got ${pending.status}`)

  const list = want(await k.api('GET', '/api/v1/a2a/delegations?limit=50'), 200, 'list delegations')
  for (const id of [root.id, child.id, failed.id, pending.id]) {
    if (!list.some((d) => d.id === id)) throw new Error(`a2aplex seed: delegation ${id} missing from the list`)
  }
}

// Captures: ids written to docs-site/static/img/console/<id>.webp.
export async function capture({ page, go, shot, top }) {
  await go('/a2aplex')
  await page.getByRole('heading', { name: 'A2APlex' }).waitFor()
  await page.getByText('research-agent', { exact: true }).waitFor()
  await page.getByText('support-agent', { exact: true }).waitFor()
  // Open one card in place: the Console fetches it from the agent's endpoint with the session token.
  await page.getByRole('button', { name: 'View agent card of research-agent' }).click()
  await page.getByLabel('Agent card of research-agent').getByText('"task_types"').waitFor()
  await shot('a2aplex-agents')

  await page.getByRole('tab', { name: /^Delegations/ }).click()
  await page.getByRole('heading', { name: 'Recent Delegations' }).waitFor()
  const table = page.locator('table')
  for (const text of ['support-agent', 'docs-assistant', 'stream-query', 'summarise', 'research']) await table.getByText(text, { exact: true }).first().waitFor()
  await table.getByRole('cell', { name: 'failed', exact: true }).first().waitFor()
  await table.getByRole('cell', { name: 'pending', exact: true }).first().waitFor()
  await shot('a2aplex-delegations')
}

export const name = 'a2aplex'
