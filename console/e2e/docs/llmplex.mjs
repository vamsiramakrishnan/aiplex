// Seed for the llmplex screenshots (see ../docs-screens.mjs).
export async function seed(k) {
  // body of async function seed(k)
  const expect = (label, r, ...ok) => {
    if (!ok.includes(r.status)) throw new Error(`llmplex seed: ${label} answered ${r.status}: ${r.text.slice(0, 300)}`)
    return r
  }
  // 1. A provider surface with a capacity policy, for the Surfaces table, the editor and the Capacity panel.
  //    It points at the OpenAI API with a secret reference; no request is sent through it locally.
  const ops = expect('openai operations', await k.api('GET', '/api/v1/llm/operations?provider=openai'), 200).json.operations
  const pick = (...ids) => ids.map((id) => {
    const op = ops.find((o) => o.id === id)
    if (!op) throw new Error(`llmplex seed: openai operation ${id} is not in the server's catalog`)
    return op
  })
  expect('surface support-chat', await k.api('PUT', '/api/v1/llm/surfaces/support-chat', {
    surface: {
      id: 'support-chat', protocol: 'openai-chat', origin: 'https://api.openai.com',
      models: ['gpt-4.1-mini', 'gpt-4.1'],
      operations: pick('openai.v1.chat-completions', 'openai.v1.responses', 'openai.v1.embeddings'),
      provider: { id: 'openai', stream_usage: 'inject' },
    },
    auth: { type: 'bearer', secret_ref: 'support-chat-key' },
    capacity_policy: { cooldown_enabled: true, max_cooldown_seconds: 60, headroom_fraction: 0.1, min_weight: 10, default_weight: 1, signal_max_age_seconds: 60 },
  }, { headers: { 'If-Match': '0' } }), 200, 201)

  // 2. Cluster-gateway routing rules (saved desired state; locally the Kubernetes client is a no-op).
  const route = async (id, body) => expect(`route ${id}`, await k.api('PUT', `/api/v1/llm/routes/${id}`, { model_id: id, ...body }, { headers: { 'If-Match': '0' } }), 200)
  await route('chat-backup', { backends: [{ provider: 'gemini-developer', model_id: 'gemini-2.5-flash', weight: 100, enabled: true }] })
  await route('chat-default', {
    backends: [{ provider: 'openai', model_id: 'gpt-4.1-mini', weight: 80, enabled: true }, { provider: 'anthropic', model_id: 'claude-sonnet-4', weight: 20, enabled: true }],
    fallbacks: ['chat-backup'], budget: { max_daily_cost_usd: 50, alert_threshold_pct: 80 },
  })
  await route('summarize', {
    backends: [{ provider: 'anthropic', model_id: 'claude-sonnet-4', weight: 100, enabled: true }, { provider: 'openai', model_id: 'gpt-4.1', weight: 0, enabled: false }],
    fallbacks: ['chat-backup'],
  })

  // 3. Model traffic on the seeded mock wires, so the Costs tab has several models with tokens and cost.
  const anthropic = { 'anthropic-version': '2023-06-01' }
  for (const content of ['Summarize this support ticket in two sentences', 'Draft a polite reply to the customer', 'List the action items from the meeting notes']) {
    expect('messages mock-claude', await k.api('POST', '/ap/local/v1/messages', { model: 'mock-claude', max_tokens: 128, messages: [{ role: 'user', content }] }, { headers: anthropic }), 200)
  }
  for (const text of ['Classify this ticket as billing, bug or question', 'Extract the product names from this review']) {
    expect('generateContent mock-gemini', await k.api('POST', '/ap/local/v1beta/models/mock-gemini:generateContent', { contents: [{ role: 'user', parts: [{ text }] }] }), 200)
  }
  for (const input of ['Write a release note for the search fix', 'Suggest three titles for the onboarding guide']) {
    expect('responses mock-responses', await k.api('POST', '/ap/local/v1/responses', { model: 'mock-responses', input }), 200)
  }
}

// Captures: ids written to docs-site/static/img/console/<id>.webp.
export async function capture({ page, go, shot, top }) {
  await go('/llmplex')
  await page.getByRole('heading', { name: 'Model catalog' }).waitFor()

  await page.getByRole('tab', { name: /^routes/i }).click()
  await page.getByText('chat-default', { exact: true }).waitFor()
  await page.getByText('Fallback: chat-backup').first().waitFor()
  await shot('llmplex-routes')

  await page.getByRole('tab', { name: /^costs/i }).click()
  await page.getByRole('heading', { name: 'Cost tracking (last 24 hours)' }).waitFor()
  await page.getByRole('rowheader', { name: 'mock-claude' }).waitFor()
  await shot('llmplex-costs')

  await page.getByRole('tab', { name: /^surfaces/i }).click()
  await page.getByRole('rowheader', { name: 'support-chat' }).waitFor()
  await page.getByRole('rowheader', { name: 'local-models', exact: true }).waitFor()
  await shot('llmplex-surfaces')
}

export const name = 'llmplex'
