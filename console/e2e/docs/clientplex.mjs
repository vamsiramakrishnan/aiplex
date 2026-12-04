// Seed for the clientplex screenshots (see ../docs-screens.mjs).
export async function seed(k) {
  // ClientPlex: harness registrations and one rendered plan, all through the public API.
  // The destinations are the seeded model surfaces (local-responses, local-messages, local-gemini), which
  // the API resolves itself to /api/v1/llm/gateway/<surface>; nothing is written to a store directly.
  const want = (r, status, what) => {
    if (r.status !== status) throw new Error(`clientplex seed: ${what}: expected HTTP ${status}, got ${r.status}: ${r.text.slice(0, 300)}`)
    return r.json
  }
  const principal = 'user:developer@localhost'
  // Secrets are references only: the access token is read by the client from the named environment variable.
  const gateway = { mode: 'gateway', principal_binding: principal, auth_mode: 'gateway-key', credential_env: 'AIPLEX_ACCESS_TOKEN', credential_ref: 'secret://aiplex/access-token' }

  // 1. The profiles the product supports (fail closed if the ones we register are missing).
  const profiles = want(await k.api('GET', '/api/v1/clients/profiles'), 200, 'list profiles')
  for (const id of ['codex', 'claude-code', 'gemini-cli']) if (!profiles.some((p) => p.id === id)) throw new Error(`clientplex seed: profile ${id} missing`)

  // 2. Registrations: three gateway registrations against the seeded model surfaces, and Claude Code in
  //    direct mode (Vertex AI, application default credentials), so the Mode column shows both.
  const registrations = [
    { id: 'claude-code-platform', profile_id: 'claude-code', protocol: 'anthropic-messages', destination_ref: 'local-messages', model_id: 'mock-claude', ...gateway },
    { id: 'codex-platform', profile_id: 'codex', protocol: 'openai-responses', destination_ref: 'local-responses', model_id: 'mock-responses', ...gateway },
    { id: 'gemini-cli-platform', profile_id: 'gemini-cli', protocol: 'google-genai', destination_ref: 'local-gemini', model_id: 'mock-gemini', ...gateway },
    { id: 'claude-code-vertex', profile_id: 'claude-code', mode: 'direct', protocol: 'vertex-anthropic', principal_binding: principal, project_id: 'acme-ml-prod', location: 'us-east5', model_id: 'claude-haiku-4-5', auth_mode: 'adc' },
  ]
  for (const r of registrations) {
    const rec = want(await k.api('PUT', `/api/v1/clients/registrations/${r.id}`, r), 201, `register ${r.id}`)
    if (rec.revision !== 1) throw new Error(`clientplex seed: ${r.id} revision ${rec.revision}`)
  }

  // 3. Every registration renders a plan (the page's Plan button calls the same endpoint).
  for (const r of registrations) {
    const plan = want(await k.api('POST', `/api/v1/clients/registrations/${r.id}/plan`), 200, `plan ${r.id}`)
    if (!plan.artifacts?.length) throw new Error(`clientplex seed: plan for ${r.id} has no artifacts`)
  }
  const list = want(await k.api('GET', '/api/v1/clients/registrations'), 200, 'list registrations')
  if (list.length !== registrations.length) throw new Error(`clientplex seed: expected ${registrations.length} registrations, got ${list.length}`)
}

// Captures: ids written to docs-site/static/img/console/<id>.webp.
export async function capture({ page, go, shot, top }) {
  await go('/clientplex')
  await page.getByRole('heading', { name: 'Registrations' }).waitFor()
  await page.getByText('claude-code-platform').first().waitFor()
  await shot('clientplex-registrations')

  await page.getByRole('button', { name: 'Edit claude-code-platform' }).click()
  await page.getByRole('button', { name: 'Plan claude-code-platform' }).click()
  const plan = page.getByRole('heading', { name: 'Connection plan' })
  await plan.waitFor()
  await top(plan)
  await page.mouse.wheel(0, 50) // hide the end of the registration form above the heading
  await page.waitForTimeout(200)
  await shot('clientplex-plan')
}

export const name = 'clientplex'
