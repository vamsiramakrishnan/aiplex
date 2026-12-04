// Seed for the operations screenshots (see ../docs-screens.mjs).
export async function seed(k) {
  // body of async function seed(k)
  // Operations screens: Runs, Hooks, Agents. Every step goes through a supported API route.
  const expect = (label, r, ...ok) => {
    if (!ok.includes(r.status)) throw new Error(`operations seed: ${label} answered ${r.status}: ${r.text.slice(0, 400)}`)
    return r
  }
  const TENANT = 'development'

  // ---------------------------------------------------------------- Agents
  // The stack already registers "tutor-agent" with one OIDC identity ("ci"). Add a second registered agent
  // and a GitHub Actions identity. Identities hold issuer/subject/audience, never a secret.
  // (The agent registration answers a client_secret only for authorization-code clients; these are
  // client_credentials registrations without a stored secret in this dev stack, so nothing secret is shown.)
  expect('register research-agent', await k.api('POST', '/api/v1/agents', {
    client_id: 'research-agent', display_name: 'Research agent',
    description: 'Reads papers and web pages, then writes a cited summary.',
    auth_method: 'client_credentials', grant_types: ['client_credentials'],
    allowed_scopes: ['llm:model:mock-gpt', 'mcp:tools:local-tools__echo', 'mcp:tools:local-tools__add'],
  }), 200, 201)
  expect('tutor-agent github identity', await k.api('PUT', '/api/v1/agents/tutor-agent/identities/release', {
    preset: 'github-actions', display_name: 'Release workflow',
    inputs: { repository: 'acme-learning/tutor-agent', environment: 'production', audience: 'aiplex-agents' },
  }), 200, 201)
  const ids = expect('list tutor-agent identities', await k.api('GET', '/api/v1/agents/tutor-agent/identities'), 200).json
  if (!Array.isArray(ids) || ids.length < 2) throw new Error('operations seed: tutor-agent should have two identities: ' + JSON.stringify(ids).slice(0, 300))

  // ---------------------------------------------------------------- Hooks
  // A tenant policy (applies to every exchange of the tenant) and one on the access point "premium-chat".
  // Scopes add: the access-point policy runs after the tenant one and cannot turn it off.
  const put = async (id, doc) => expect(`hook policy ${id}`, await k.api('PUT', `/api/v1/hooks/policies/${id}`, doc, { headers: { 'If-Match': '0' } }), 200, 201)
  await put('pii-guard', {
    id: 'pii-guard', description: 'Mask email addresses and card numbers; refuse private keys.',
    scope: { kind: 'tenant' }, planes: ['llmplex', 'mcplex'], streaming: 'deny',
    hooks: [{
      id: 'redact', type: 'redact', phases: ['request', 'response'],
      message: 'The request contains a private key.',
      redact: { rules: [
        { id: 'email', builtin: 'email', action: 'mask' },
        { id: 'card', builtin: 'credit_card', action: 'mask' },
        { id: 'private_key', builtin: 'private_key', action: 'deny' },
      ] },
    }],
  })
  await put('premium-chat-limits', {
    id: 'premium-chat-limits', description: 'Cap prompt size on the premium chat access point.',
    scope: { kind: 'access_point', id: 'premium-chat' }, planes: ['llmplex'],
    hooks: [{ id: 'prompt-size', type: 'size_limit', phases: ['request'], size_limit: { max_chars: 20000, max_parts: 64 } }],
  })
  // Prove the policies work: the dry-run route masks an email (the sample is not stored).
  const dry = expect('dry run pii-guard', await k.api('POST', '/api/v1/hooks/policies/pii-guard/test', { phase: 'request', plane: 'llmplex', texts: ['Mail jane.doe@example.com about the invoice'] }), 200).json
  if (dry.decision !== 'transform' || !String(dry.texts?.[0] ?? '').includes('[EMAIL]')) throw new Error('operations seed: pii-guard did not mask the email: ' + JSON.stringify(dry))
  const listed = expect('list hook policies', await k.api('GET', '/api/v1/hooks/policies/'), 200).json
  if (listed.length < 2) throw new Error('operations seed: expected two hook policies')

  // ---------------------------------------------------------------- Runs
  // Runs exist only when Tape's outbox relay delivers journal events to POST /internal/tape/events
  // (guarded by TAPE_INGEST_TOKEN, which `make console-screenshots` sets in the API's environment). There is no Tape
  // runtime in the local stack, so this posts the journal entries a relay would, in the wire contract
  // of models.ExecutionEvent. The API folds them into the run projection (counters, status).
  const TOKEN = process.env.TAPE_INGEST_TOKEN
  if (!TOKEN) throw new Error('operations seed: TAPE_INGEST_TOKEN must be set before the stack starts')
  const now = Date.now()
  const mk = (run, base, agent, subject) => {
    let seq = 0
    const ev = (offsetSec, kind, extra = {}) => ({
      run_id: run, seq: ++seq, tenant_id: TENANT, agent_id: agent, plane: 'mcplex', actor: 'agent', subject,
      kind, timestamp: new Date(base + offsetSec * 1000).toISOString(), ...extra,
    })
    return ev
  }
  const ingest = async (label, events) => {
    const r = await k.api('POST', '/internal/tape/events', { events }, { token: TOKEN })
    expect(`ingest ${label}`, r, 200)
    if (r.json.ingested !== events.length || r.json.quarantined !== 0) throw new Error(`operations seed: ingest ${label}: ${r.text}`)
  }
  const tool = 'local-tools__echo'
  const addTool = 'local-tools__add'

  // Run 1: tutor-agent finishes cleanly: two confirmed effects, a known budget charge.
  {
    const ev = mk('run-7f3a9c21-b4e0-4d52-9a1c-3e8d5b6f0a11', now - 40 * 60e3, 'tutor-agent', 'alice@console.example')
    await ingest('run 1', [
      ev(0, 'run.started'),
      ev(1, 'decision.recorded', { payload_json: '{"decision":"allow","reason":"scope mcp:tools:* granted"}' }),
      ev(2, 'effect.begin', { tool: addTool, scope: 'mcp:tools:local-tools__add', payload_json: '{"a":19,"b":23}' }),
      ev(3, 'effect.confirmed', { tool: addTool, scope: 'mcp:tools:local-tools__add', payload_json: '{"result":42}' }),
      ev(5, 'effect.begin', { tool, scope: 'mcp:tools:local-tools__echo', payload_json: '{"text":"Quiz 3 is ready"}' }),
      ev(6, 'effect.confirmed', { tool, scope: 'mcp:tools:local-tools__echo', payload_json: '{"text":"Quiz 3 is ready"}' }),
      ev(7, 'budget.charged', { payload_json: '{"usd_charged":0.0412,"model":"mock-gpt"}' }),
      ev(9, 'run.completed'),
    ])
  }
  // Run 2: research-agent called a tool, the connection dropped before the answer: the effect is "unknown"
  // (it may or may not have happened). The run is still waiting on an operator decision. The charge has no amount.
  {
    const ev = mk('run-c20b7e48-1d95-4f0e-8a3b-6c4f21d9e702', now - 12 * 60e3, 'research-agent', 'alice@console.example')
    await ingest('run 2', [
      ev(0, 'run.started'),
      ev(1, 'decision.recorded', { payload_json: '{"decision":"allow","reason":"scope mcp:tools:* granted"}' }),
      ev(2, 'effect.begin', { tool, scope: 'mcp:tools:local-tools__echo', payload_json: '{"text":"Send the weekly digest"}' }),
      ev(3, 'effect.confirmed', { tool, scope: 'mcp:tools:local-tools__echo', payload_json: '{"text":"Send the weekly digest"}' }),
      ev(5, 'effect.begin', { tool: addTool, scope: 'mcp:tools:local-tools__add', payload_json: '{"a":7,"b":35}' }),
      ev(35, 'effect.unknown', { tool: addTool, scope: 'mcp:tools:local-tools__add', payload_json: '{"reason":"upstream connection reset before a response"}' }),
      ev(36, 'budget.charged', { payload_json: '{"model":"mock-gpt"}' }),
      ev(37, 'gate.waiting', { payload_json: '{"gate":"operator-reconcile"}' }),
    ])
  }
  // Run 3: a run that the policy refused part of: one denied call (policy.violation) and a failed effect.
  {
    const ev = mk('run-5d81e0a6-92c7-4b3f-b10d-a7e93c548f33', now - 3 * 60e3, 'tutor-agent', 'workload-1')
    await ingest('run 3', [
      ev(0, 'run.started'),
      ev(1, 'decision.recorded', { payload_json: '{"decision":"allow"}' }),
      ev(2, 'policy.violation', { tool: 'local-tools__reset_counter', scope: 'mcp:tools:local-tools__reset_counter', payload_json: '{"rule":"scope_not_granted"}' }),
      ev(4, 'effect.begin', { tool, scope: 'mcp:tools:local-tools__echo', payload_json: '{"text":"Grade submission 12"}' }),
      ev(5, 'effect.confirmed', { tool, scope: 'mcp:tools:local-tools__echo', payload_json: '{"text":"Grade submission 12"}' }),
      ev(6, 'budget.charged', { payload_json: '{"usd_charged":0.0187,"model":"mock-gpt"}' }),
      ev(8, 'run.failed', { payload_json: '{"error":"the step needing local-tools__reset_counter was denied"}' }),
    ])
  }

  const runs = expect('list runs', await k.api('GET', '/api/v1/runs'), 200).json.runs
  if (runs.length !== 3) throw new Error('operations seed: expected 3 runs, got ' + runs.length)
  const unknownRun = runs.find((r) => r.run_id.startsWith('run-c20b'))
  if (!unknownRun || unknownRun.unknown_effects !== 1) throw new Error('operations seed: run 2 should project one unknown effect: ' + JSON.stringify(unknownRun))
  const eff = expect('run 2 effects', await k.api('GET', `/api/v1/runs/${unknownRun.run_id}/effects`), 200).json.effects
  if (!eff.some((e) => e.kind === 'effect.unknown')) throw new Error('operations seed: run 2 has no unknown effect event')
}

// Captures: ids written to docs-site/static/img/console/<id>.webp.
export async function capture({ page, go, shot, top }) {
  await go('/agents')
  await page.getByRole('button', { name: 'Tutor agent' }).click()
  await page.getByRole('heading', { name: 'Identities for tutor-agent' }).waitFor()
  await shot('agents', { height: 1000 })

  await go('/runs')
  await page.getByRole('button', { name: /^Run run-c20b/ }).click()
  await page.getByRole('heading', { name: 'Timeline' }).waitFor()
  await shot('runs')

  await go('/hooks')
  await page.getByRole('button', { name: 'Test pii-guard' }).click()
  await page.getByLabel('Sample text').fill('Mail jane.doe@example.com about invoice 4417')
  await page.getByRole('button', { name: 'Run test' }).click()
  await page.getByText('Mail [EMAIL] about invoice 4417').waitFor()
  await shot('hooks', { height: 1400 })
}

export const name = 'operations'
