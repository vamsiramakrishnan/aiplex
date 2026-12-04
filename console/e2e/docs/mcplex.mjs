// Seed for the mcplex screenshots (see ../docs-screens.mjs).
export async function seed(k) {
  // body of async function seed(k)
  // PRECONDITION: the API was started with AIPLEX_CATALOG_SEED_FILE=console/e2e/docs/catalog.json (the
  // operator-supplied catalog seed file the product supports; `make console-screenshots` sets it).
  // There is no API to add a catalog template, and the MCP and A2A catalogs are empty without it.
  const expect = (label, r, ...ok) => {
    if (!ok.includes(r.status)) throw new Error(`mcplex seed: ${label} answered ${r.status}: ${r.text.slice(0, 300)}`)
    return r
  }

  // 1. Catalog: the seed file must have loaded (6 templates, a mix of verified and unverified).
  const catalog = expect('catalog', await k.api('GET', '/api/v1/catalog?plane=mcplex&page_size=50'), 200).json
  if ((catalog.total ?? 0) < 6) throw new Error(`mcplex seed: the MCP catalog has ${catalog.total} templates; was AIPLEX_CATALOG_SEED_FILE set when the stack started?`)

  // 2. Deployed MCP servers (Instances tab): real deploys through the deploy engine from catalog templates.
  //    The Kubernetes client is a no-op locally, so no container runs; the engine records the instance as running.
  const deployed = []
  for (const [template_id, display_name] of [['mcp-fetch', 'docs-fetch'], ['mcp-filesystem', 'repo-files'], ['mcp-postgres', 'warehouse-sql']]) {
    const inst = expect(`deploy ${display_name}`, await k.api('POST', '/api/v1/instances', { plane: 'mcplex', template_id, display_name, config: {} }), 201).json
    if (inst.status !== 'running' || !inst.scopes?.length) throw new Error(`mcplex seed: ${display_name} deployed as ${inst.status} with scopes ${JSON.stringify(inst.scopes)}`)
    deployed.push(inst.id)
  }

  // 3. Tool connections. The stack already has local-tools (no credential) and local-tools-keyed (API key by
  //    secret reference "dev-tool-key"). Add a deny-listed connection (reset_* hidden) to the same mock server.
  //    (Connection endpoints must be on the approved origins, so only the two mock servers can be used.)
  const mockEndpoint = (await k.api('GET', '/api/v1/mcp/connections/local-tools')).json.spec.resource_url
  expect('connection local-tools-restricted', await k.api('PUT', '/api/v1/mcp/connections/local-tools-restricted', {
    id: 'local-tools-restricted', resource_url: mockEndpoint,
    execution: { id: 'local-tools-restricted', endpoint: mockEndpoint, credential_mode: 'connection-auth', allowed_tools: ['echo', 'add', 'reset_counter'], protocol_version: '2025-06-18', mode: 'stateless-json' },
    auth: { type: 'none' },
    tools: { deny: ['reset_*'] },
  }, { headers: { 'If-Match': '0' } }), 200, 201)

  // 4. Policy rules on local-tools (saved with the revision read, as the Console does).
  const cur = expect('read local-tools', await k.api('GET', '/api/v1/mcp/connections/local-tools'), 200).json
  const rules = [
    { id: 'no-big-sums', effect: 'deny', when: "tool.name == 'add' && has(args.a) && args.a > 1000000", message: 'sums above 1,000,000 are not allowed', description: 'Guard against runaway arithmetic from a looping agent.' },
    { id: 'agents-no-reset', effect: 'deny', when: "caller.kind == 'agent' && tool.name == 'reset_counter'", message: 'agents may not reset the counter', description: 'Only people reset shared state.' },
  ]
  const saved = expect('save rules', await k.api('PUT', '/api/v1/mcp/connections/local-tools', { ...cur.spec, tools: { ...(cur.spec.tools ?? {}), rules } }, { headers: { 'If-Match': String(cur.revision) } }), 200).json
  if (saved.spec?.tools?.rules?.length !== 2) throw new Error('mcplex seed: the rules were not saved')

  // 5. Real tool calls through the gateway so rules decide on live traffic: an allowed call, and a denied one.
  const init = { protocolVersion: '2025-06-18', capabilities: {}, clientInfo: { name: 'docs-seed', version: '1' } }
  expect('mcp initialize', await k.mcp('local', 'initialize', init), 200)
  const ok = expect('add 2+3', await k.mcp('local', 'tools/call', { name: 'local-tools__add', arguments: { a: 2, b: 3 } }, { id: 40 }), 200).json
  if (ok.error || ok.result?.isError) throw new Error(`mcplex seed: add should pass: ${JSON.stringify(ok)}`)
  const denied = await k.mcp('local', 'tools/call', { name: 'local-tools__add', arguments: { a: 5000000, b: 1 } }, { id: 41 })
  if (denied.json?.error?.data?.rule !== 'no-big-sums') throw new Error(`mcplex seed: expected rule no-big-sums to deny, got ${denied.status} ${denied.text.slice(0, 300)}`)

  // 6. The dry run the screenshot uses, checked here so the capture cannot drift from the server.
  const dry = expect('dry run', await k.api('POST', '/api/v1/mcp/connections/local-tools/rules/test', { tool: 'add', args: { a: 5000000, b: 1 }, subject: { kind: 'user', principal: 'alice' } }), 200).json
  if (dry.decision !== 'deny') throw new Error(`mcplex seed: dry run decision ${dry.decision}`)
  const dry2 = expect('dry run allow', await k.api('POST', '/api/v1/mcp/connections/local-tools/rules/test', { tool: 'add', args: { a: 2, b: 3 }, subject: { kind: 'user', principal: 'alice' } }), 200).json
  if (dry2.decision !== 'allow') throw new Error(`mcplex seed: dry run allow decision ${dry2.decision}`)
  console.log('dry run (deny):', JSON.stringify(dry))
}

// Captures: ids written to docs-site/static/img/console/<id>.webp.
export async function capture({ page, go, shot, top }) {
  await go('/mcplex')
  await page.getByRole('heading', { name: 'MCPlex' }).waitFor()
  await page.getByText('docs-fetch').waitFor()
  await shot('mcplex-servers')

  await page.getByRole('tab', { name: /^Catalog/ }).click()
  await page.getByText('Filesystem', { exact: true }).waitFor()
  await shot('mcplex-catalog')

  await page.getByRole('tab', { name: /^Tool connections/ }).click()
  await page.getByRole('button', { name: 'Edit auth for local-tools-keyed' }).waitFor()
  await shot('mcplex-connections')

  // Rules of local-tools, with a dry run in the same frame (a taller viewport).
  await page.getByRole('button', { name: 'Rules of local-tools', exact: true }).click()
  const rulesHead = page.getByRole('heading', { name: /Policy rules of local-tools/ })
  await rulesHead.waitFor()
  await page.getByLabel('Tool name').fill('add')
  await page.getByLabel('Sample arguments (JSON object)').fill('{"a": 5000000, "b": 1}')
  await page.getByLabel('Caller kind').selectOption('user')
  await page.getByRole('button', { name: 'Run dry run' }).click()
  await page.getByRole('region', { name: 'Dry run result' }).waitFor()
  // Frame 1: the panel heading at the top, the two rules and the start of the add-rule form.
  await top(rulesHead)
  await shot('mcplex-rules')

  // Frame 2: scroll so the bottom of the dry-run result (decision and per-rule trace) sits just above the
  // bottom edge of the viewport; the dry-run inputs fill what is left above it.
  const result = page.getByRole('region', { name: 'Dry run result' })
  await result.evaluate((el) => {
    let sc = el.parentElement
    while (sc && sc.scrollHeight <= sc.clientHeight + 1) sc = sc.parentElement
    const gap = el.getBoundingClientRect().bottom - (window.innerHeight - 24)
    if (sc) sc.scrollTop += gap
  })
  await page.waitForTimeout(300)
  const box = await result.boundingBox()
  const trace = await result.locator('table').first().boundingBox()
  if (!box || !trace || box.y < 0 || box.y + box.height > 900 || trace.y + trace.height > 900) throw new Error(`mcplex dry run result is not wholly in view: ${JSON.stringify({ box, trace })}`)
  await shot('mcplex-dry-run')
}

export const name = 'mcplex'
