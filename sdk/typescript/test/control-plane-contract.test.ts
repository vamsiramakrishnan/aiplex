import { readFileSync } from 'node:fs';
import { describe, expect, it, vi } from 'vitest';
import { type AccessPolicy, AiplexClient, assertCanonicalSpecification, parseAccessPointSpec, parseBudgetSpec } from '../src/index.js';

const fixture = (name: string) => JSON.parse(readFileSync(new URL(`../../../schemas/control-plane/testdata/${name}.json`, import.meta.url), 'utf8'));
const schema = JSON.parse(readFileSync(new URL('../../../schemas/control-plane/openapi.json', import.meta.url), 'utf8'));

describe('canonical specification keys', () => {
  it.each(['subjects', 'qos'])('rejects alternate-case and Unicode aliases at %s boundaries', (field) => {
    const wire = fixture('access-point');
    if (field === 'subjects') wire['ſubjects'] = { principals: ['restored'] };
    else wire.qos = { limits: { requests_per_minute: 1, Requeſts_per_minute: 999 } };
    expect(() => parseAccessPointSpec(wire)).toThrow(/canonical spelling/);
  });
  it('rejects Budget aliases on reads and before writes, including nested members', async () => {
    const wire = fixture('budget');
    expect(() => parseBudgetSpec({ ...wire, Limit: { unit: 'requests', amount: '999' } })).toThrow(/canonical spelling/);
    expect(() => assertCanonicalSpecification('Budget', { ...wire, members: { Principalſ: ['restored'] } })).toThrow(/canonical spelling/);
    const fetcher = vi.fn();
    const client = new AiplexClient({ baseUrl: 'https://aiplex.invalid', token: 'session', fetch: fetcher });
    await expect(client.putBudget({ ...wire, Limit: { unit: 'requests', amount: '999' } }, 1)).rejects.toThrow(/canonical spelling/);
    expect(fetcher).not.toHaveBeenCalled();
  });
  it('rejects AccessPolicy aliases before writes, including nested rules and targets', async () => {
    const fetcher = vi.fn();
    const client = new AiplexClient({ baseUrl: 'https://aiplex.invalid', token: 'session', fetch: fetcher });
    const policy = { id: 'p1', scope: { kind: 'tenant' }, mode: 'enforce', default_effect: 'allow', Rules: [] } as unknown as AccessPolicy;
    await expect(client.putPolicy(policy, 1)).rejects.toThrow(/canonical spelling/);
    const nested = {
      id: 'p1',
      scope: { kind: 'tenant' },
      mode: 'enforce',
      rules: [{ id: 'r1', effect: 'deny', targets: { Modelſ: ['gpt-*'] } }],
    } as unknown as AccessPolicy;
    await expect(client.putPolicy(nested, 1)).rejects.toThrow(/canonical spelling/);
    expect(fetcher).not.toHaveBeenCalled();
  });
  it('rejects Budget.metering_basis and AccessPoint.models[].capabilities aliases before writes', async () => {
    const budgetWire = { ...fixture('budget'), metering_basis: 'net', Metering_basis: 'gross' };
    expect(() => parseBudgetSpec(budgetWire)).toThrow(/canonical spelling/);
    const apWire = {
      ...fixture('access-point'),
      models: [{ name: 'm1', surface_ref: 's1', capabilities: { input_token_limit: 1000, Input_token_limit: 2000 } }],
    };
    expect(() => parseAccessPointSpec(apWire)).toThrow(/canonical spelling/);
  });
});

describe('operation route conformance', () => {
  it('sends every declared stable operation to its manifest method and path', async () => {
    const fetcher = vi.fn().mockImplementation(async () => new Response('{"code":"CONTRACT_PROBE","message":"probe"}', { status: 418 }));
    const client = new AiplexClient({ baseUrl: 'https://aiplex.invalid', token: 'session', fetch: fetcher });
    const id = 'contract?probe';
    const accessPoint = parseAccessPointSpec({ ...fixture('access-point'), id });
    const budget = parseBudgetSpec({ ...fixture('budget'), id });
    const policy: AccessPolicy = { id, scope: { kind: 'tenant' }, mode: 'enforce', default_effect: 'allow' };
    const kind = 'user';
    const apid = 'ap?probe';
    const agent = 'agent?probe';
    const group = 'grp?probe';
    const adjId = 'adj?probe';
    const clientId = 'cli?probe';
    const calls: Record<string, () => Promise<unknown>> = {
      discoverLogin: () => client.discoverLogin(),
      getIdentity: () => client.whoami(),
      getCurrentTenant: () => client.currentTenant(),
      listTenants: () => client.listTenants(),
      getTenant: () => client.getTenant(id),
      putTenant: () => client.putTenant(id, { id, display_name: 'Demo', status: 'active', isolation_tier: 'shared' }, 3),
      deleteTenant: () => client.deleteTenant(id, 3),
      getTenantSummary: () => client.getTenantSummary(id),
      getPlatformPosture: () => client.getPlatformPosture(),
      getReadiness: () => client.getReadiness(),
      getMDMCatalog: () => client.getMdmCatalog(),
      renderMDM: () => client.renderMdm({ access_point_id: id, base_url: 'https://aiplex.invalid', mdm_target: 'jamf', os: 'macos', clients: ['claude-code'], guardrails: {} as any }),
      renderEnvoyLite: () => client.renderEnvoyLite({ name: 'gw', mode: 'gateway', aiplex_upstream: 'http://127.0.0.1:8080', enable_iap: false, enable_otlp: false }),
      listCapabilities: () => client.listCapabilities(),
      listAccessPoints: () => client.listAccessPoints(),
      getAccessPoint: () => client.getAccessPoint(id),
      putAccessPoint: () => client.putAccessPoint(accessPoint, 3),
      deleteAccessPoint: () => client.deleteAccessPoint(id, 3),
      listBudgets: () => client.listBudgets(),
      getBudget: () => client.getBudget(id),
      putBudget: () => client.putBudget(budget, 3),
      deleteBudget: () => client.deleteBudget(id, 3),
      getBudgetStatus: () => client.getBudgetStatus(id),
      previewBudget: () => client.previewBudget({ subject: { principal: 'user' } }),
      listBudgetAdjustments: () => client.listBudgetAdjustments(id),
      putBudgetAdjustment: () => client.putBudgetAdjustment(id, { id: 'a1', target_kind: 'budget', target_id: id, scope_key: 'user:1', entries: [] }, 3),
      deleteBudgetAdjustment: () => client.deleteBudgetAdjustment(id, adjId, 3),
      createBudgetTopUp: () => client.createBudgetTopUp(id, { scope_key: 'user:1', amount: '10.00' }, 3),
      listOverrideGroupAdjustments: () => client.listOverrideGroupAdjustments(group),
      putOverrideGroupAdjustment: () => client.putOverrideGroupAdjustment(group, { id: 'a1', target_kind: 'override_group', target_id: group, scope_key: 'user:1', entries: [] }, 3),
      deleteOverrideGroupAdjustment: () => client.deleteOverrideGroupAdjustment(group, adjId, 3),
      createOverrideGroupTopUp: () => client.createOverrideGroupTopUp(group, { scope_key: 'user:1', amount: '10.00' }, 3),
      bulkOverrideGroupAdjustments: () => client.bulkOverrideGroupAdjustments(group, { mode: 'replace', items: [] }),
      listOverviewAccessPoints: () => client.listOverviewAccessPoints(),
      getOverviewAccessPoint: () => client.getOverviewAccessPoint(id),
      connectAccessPoint: () => client.connectAccessPoint(id),
      getOverviewDiagnostics: () => client.getOverviewDiagnostics(),
      listOverviewSubjects: () => client.listOverviewSubjects(kind),
      getOverviewSubject: () => client.getOverviewSubject(kind, id),
      listMarketplace: () => client.listMarketplace(),
      getMarketplaceAnalytics: () => client.getMarketplaceAnalytics(),
      getDashboardStats: () => client.getDashboardStats(),
      listPolicyDenials: () => client.listPolicyDenials(),
      recordPolicyDenial: () => client.recordPolicyDenial({ id: 'd1', timestamp: '2026-01-01T00:00:00Z', plane: 'llmplex', agent_id: 'a1', user_id: 'u1', action: 'deny', scope: 'tenant', reason: 'test', request_id: 'req-1' }),
      queryUsageRecords: () => client.listUsageRecords(),
      getUsageRecord: () => client.getUsageRecord(id),
      summarizeUsage: () => client.usageSummary(),
      simulateAccessPoint: () => client.simulateAccessPoint(id, { model: "mock-gpt-ha" }),
      explainRequest: () => client.explainRequest(id),
      searchPriceCatalog: () => client.searchPriceCatalog(),
      importPriceCatalog: () => client.importPriceCatalog({ ids: ['openai/gpt-4o'] }),
      listLicensedRoster: () => client.listLicensedRoster(),
      syncLicensedRoster: () => client.syncLicensedRoster({ seats: [] }),
      deleteLicensedRoster: () => client.deleteLicensedRoster(id),
      inspectionCoverage: () => client.inspectionCoverage(),
      previewInspection: () => client.previewInspection({ surface: 'demo' }),
      listAccessPolicies: () => client.listPolicies(),
      getAccessPolicy: () => client.getPolicy(id),
      putAccessPolicy: () => client.putPolicy(policy, 3),
      deleteAccessPolicy: () => client.deletePolicy(id, 3),
      explainAccessPolicy: () => client.explainPolicy({ input: { plane: 'model', caller: { groups_known: true } } }),
      projectAccessPolicies: () => client.projectPolicies({ access_point_id: 'ap', group: { id: 'eng' } }),
      testAccessPolicy: () => client.testPolicy(id, { input: { plane: 'model', caller: { groups_known: true } } }),
      listRuns: () => client.listRuns(),
      getRunsHealth: () => client.getRunsHealth(),
      getRun: () => client.getRun(id),
      listRunEvents: () => client.listRunEvents(id),
      listRunEffects: () => client.listRunEffects(id),
      listRunObligations: () => client.listRunObligations(id),
      listRunBudgets: () => client.listRunBudgets(id),
      listRunOperatorAudit: () => client.listRunOperatorAudit(id),
      redriveRun: () => client.redriveRun(id),
      reconcileRun: () => client.reconcileRun(id),
      cancelRun: () => client.cancelRun(id),
      signalRun: () => client.signalRun(id, { gate_name: 'approval' }),
      compensateRun: () => client.compensateRun(id),
      compactRun: () => client.compactRun(id),
      listAuditEvents: () => client.listAuditEvents(),
      exportAuditEvents: () => client.exportAuditEvents(),
      listAlertEventTypes: () => client.listAlertEventTypes(),
      listAlertWebhooks: () => client.listAlertWebhooks(),
      getAlertWebhook: () => client.getAlertWebhook(id),
      putAlertWebhook: () => client.putAlertWebhook({ id, display_name: 'Ops', enabled: true, format: 'json', url: 'https://hooks.example', events: ['budget.threshold'] }, 3),
      deleteAlertWebhook: () => client.deleteAlertWebhook(id, 3),
      testAlertWebhook: () => client.testAlertWebhook(id),
      getSandboxPolicy: () => client.getSandboxPolicy(),
      putSandboxPolicy: () => client.putSandboxPolicy({ max_concurrent: 1, max_cpu_millis: 500, max_memory_mib: 512, max_lifetime_seconds: 60, providers: ['local'] }, 3),
      listSandboxLeases: () => client.listSandboxLeases(),
      getSandboxLease: () => client.getSandboxLease(id),
      admitSandbox: () => client.admitSandbox({ id }),
      reserveSandbox: () => client.reserveSandbox({ id }),
      activateSandbox: () => client.activateSandbox({ id }),
      renewSandbox: () => client.renewSandbox({ id }),
      cancelSandbox: () => client.cancelSandbox({ id }),
      settleSandbox: () => client.settleSandbox({ id }),
      reconcileSandboxLease: () => client.reconcileSandboxLease({ id }),
      evaluateEgress: () => client.evaluateEgress({ proxy_id: 'p1', destination_host: 'api.openai.com', destination_path: '/v1/chat/completions', method: 'POST', wire_format: 'openai' }),
      settleEgress: () => client.settleEgress({ reservation_id: 'res-1', http_status: 200 }),
      discoverOIDC: () => client.discoverOidc({ issuer: 'https://accounts.google.com' }),
      listOAuthProfiles: () => client.listOauthProfiles(),
      getOAuthProfile: () => client.getOauthProfile(id),
      putOAuthProfile: () => client.putOauthProfile({ id, issuer: 'https://accounts.google.com', authorization_endpoint: 'https://accounts.google.com/o/oauth2/v2/auth', token_endpoint: 'https://oauth2.googleapis.com/token', client_id: 'cid', redirect_uris: ['https://app.example/cb'], pkce_required: true }, 3),
      deleteOAuthProfile: () => client.deleteOauthProfile(id, 3),
      startOAuthAuthorization: () => client.startOauthAuthorization(id),
      completeOAuthAuthorization: () => client.completeOauthAuthorization(id, { code: 'c', state: 's' }),
      getOAuthStatus: () => client.getOauthStatus(id),
      revokeOAuthSession: () => client.revokeOauthSession(id),
      listUserIdentityPresets: () => client.listUserIdentityPresets(),
      verifyUserIdentityToken: () => client.verifyUserIdentityToken({ token: 'tok' }),
      listUserIdentityProviders: () => client.listUserIdentityProviders(),
      getUserIdentityProvider: () => client.getUserIdentityProvider(id),
      putUserIdentityProvider: () => client.putUserIdentityProvider(id, { preset: 'oidc', inputs: { issuer: 'https://idp.example' } }, 3),
      deleteUserIdentityProvider: () => client.deleteUserIdentityProvider(id, 3),
      planUserIdentityProvider: () => client.planUserIdentityProvider(id),
      invalidateUserMembership: () => client.invalidateUserMembership(id, { subject: 'alice' }),
      listAgentIdentityPresets: () => client.listAgentIdentityPresets(),
      verifyAgentIdentityToken: () => client.verifyAgentIdentityToken({ token: 'tok' }),
      listAgentIdentities: () => client.listAgentIdentities(clientId),
      getAgentIdentity: () => client.getAgentIdentity(clientId, id),
      putAgentIdentity: () => client.putAgentIdentity(clientId, id, { preset: 'gcp', inputs: { issuer: 'https://accounts.google.com' } }, 3),
      deleteAgentIdentity: () => client.deleteAgentIdentity(clientId, id, 3),
      planAgentIdentity: () => client.planAgentIdentity(clientId, id),
      listDelegations: () => client.listDelegations(),
      getDelegation: () => client.getDelegation(id),
      getDelegationChain: () => client.getDelegationChain(id),
      listSharedAgents: () => client.listSharedAgents(),
      getSharedAgent: () => client.getSharedAgent(id),
      invokeSharedAgent: () => client.invokeSharedAgent(id, { input: 'hi' }),
      getAccessPointAgentCard: () => client.getAccessPointAgentCard(apid),
      callA2AGateway: () => client.callA2aGateway(apid, agent, { jsonrpc: '2.0', id: 1, method: 'tasks/send' }),
      getToolConnection: () => client.getToolConnection(id),
      callConnectionTool: () => client.callConnectionTool(id, { jsonrpc: '2.0', id: 1, method: 'tools/call' }),
      testToolRules: () => client.testToolRules(id, { tool: 'search', subject: { principal: 'alice' } }),
      startToolAuthorization: () => client.startToolAuthorization(id),
      completeToolAuthorization: () => client.completeToolAuthorization(id, { flow_id: 'f1', state: 's1', code: 'c1' }),
      getToolAuthorization: () => client.getToolAuthorization(id),
      revokeToolAuthorization: () => client.revokeToolAuthorization(id),
      listSkillInvocations: () => client.listSkillInvocations(),
      recordSkillInvocation: () => client.recordSkillInvocation({ agent_id: 'a1', instance_id: 'i1', skill_name: 'review' }),
      getAuditCheckpoint: () => client.getAuditCheckpoint(),
      listApprovals: () => client.listApprovals(),
      getApproval: () => client.getApproval(id),
      approveRequest: () => client.approveRequest(id, 'approved'),
      denyRequest: () => client.denyRequest(id, 'denied'),
      revokeApproval: () => client.revokeApproval(id, 'revoked'),
      listMemoryNamespaces: () => client.listMemoryNamespaces(),
      createMemoryNamespace: () => client.createMemoryNamespace({ id: 'team-notes', visibility: 'tenant' }),
      getMemoryNamespace: () => client.getMemoryNamespace(id),
      updateMemoryNamespace: () => client.updateMemoryNamespace(id, { display_name: 'Team Notes' }, 3),
      updateMemoryNamespaceShares: () => client.updateMemoryNamespaceShares(id, { visibility: 'shared', grants: [] }, 3),
      deleteMemoryNamespace: () => client.deleteMemoryNamespace(id, 3),
      listMemoryEntries: () => client.listMemoryEntries(id),
      getMemoryEntry: () => client.getMemoryEntry(id, adjId),
      putMemoryEntry: () => client.putMemoryEntry(id, adjId, { text: 'hello' }, 3),
      deleteMemoryEntry: () => client.deleteMemoryEntry(id, adjId, 3),
      searchMemory: () => client.searchMemory(id, { query: 'hello' }),
      createAttestation: () => client.createAttestation({ run_id: 'run-1', workspace: {}, sandbox: {} }),
      listAttestations: () => client.listAttestations(),
      getAttestation: () => client.getAttestation(id),
      bulkBudgetAdjustments: () => client.bulkBudgetAdjustments(id, { idempotency_key: 'ik-1', mode: 'top_up', unit: 'usd', items: [{ scope_key: 'user:alice', amount: '10.00' }] }),
      getMyBudgets: () => client.getMyBudgets(),
      getMyUsage: () => client.getMyUsage(),
      listMyTopUpRequests: () => client.listMyTopUpRequests(),
      createMyTopUpRequest: () => client.createMyTopUpRequest({ budget_id: id, requested_amount: '25.00', justification: 'release deadline' }),
      listTopUpRequests: () => client.listTopUpRequests(),
      getTopUpRequest: () => client.getTopUpRequest(id),
      decideTopUpRequest: () => client.decideTopUpRequest(id, { decision: 'approve' }),
      exportUsage: () => client.exportUsage(),
      recordUsageProductivity: () => client.recordUsageProductivity({ client_request_id: 'cr-1', tool_calls_accepted: 3 }),
      listContractDiscounts: () => client.listContractDiscounts(),
      getContractDiscount: () => client.getContractDiscount(id),
      putContractDiscount: () => client.putContractDiscount({ id, effective_from: '2026-01-01T00:00:00Z', discount_pct: '15.0' }, 3),
      deleteContractDiscount: () => client.deleteContractDiscount(id, 3),
      listLicensedSeats: () => client.listLicensedSeats(),
      bulkPutLicensedSeats: () => client.bulkPutLicensedSeats({ seats: [{ principal_id: 'alice', active: true }] }),
      getLicensedSeat: () => client.getLicensedSeat(id),
      putLicensedSeat: () => client.putLicensedSeat(id, { principal_id: 'alice', active: true }, 3),
      deleteLicensedSeat: () => client.deleteLicensedSeat(id, 3),
    };
    const fleetCalls: Record<string, () => Promise<unknown>> = {
      listFleetRings: () => client.listFleetRings(),
      getFleetRing: () => client.getFleetRing(id),
      putFleetRing: () => client.putFleetRing({ id, gate: {} }, 3),
      deleteFleetRing: () => client.deleteFleetRing(id, 3),
      listFleetRollouts: () => client.listFleetRollouts(),
      getFleetRollout: () => client.getFleetRollout(id),
      putFleetRollout: () => client.putFleetRollout({ id, access_point: 'ap1', bundles: [], rings: [], required_evidence: [], freshness: {} }, 3),
      deleteFleetRollout: () => client.deleteFleetRollout(id, 3),
      getFleetRolloutStatus: () => client.getFleetRolloutStatus(id),
      decideFleetRollout: () => client.decideFleetRollout(id, { action: 'promote', reason: 'ok' }, 3),
      listFleetDevices: () => client.listFleetDevices(),
      getFleetDevice: () => client.getFleetDevice(id),
      enrollFleetDevice: () => client.enrollFleetDevice({ agent: 'claude-code', binding: {}, ring: 'canary', os: 'macos' }),
      updateFleetDevice: () => client.updateFleetDevice(id, { ring: 'stable', os: 'macos' }, 3),
      deleteFleetDevice: () => client.deleteFleetDevice(id, 3),
      submitFleetReceipt: () => client.submitFleetReceipt({ receipt_id: 'r1', kind: 'presence', observed_at: '2026-01-01T00:00:00Z' }),
    };
    const resolveTemplate = (tmpl: string) =>
      tmpl
        .replace('{id}', encodeURIComponent(id))
        .replace('{run_id}', encodeURIComponent(id))
        .replace('{kind}', encodeURIComponent(kind))
        .replace('{apid}', encodeURIComponent(apid))
        .replace('{agent}', encodeURIComponent(agent))
        .replace('{group}', encodeURIComponent(group))
        .replace('{adj_id}', encodeURIComponent(adjId))
        .replace('{key}', encodeURIComponent(adjId))
        .replace('{clientId}', encodeURIComponent(clientId))
        .replace('{roster_id}', encodeURIComponent(id))
        .replace(/\/$/, '');
    const seen: string[] = [];
    const withoutMethod: string[] = [];
    for (const [path, methods] of Object.entries(schema.paths) as [string, Record<string, any>][]) {
      for (const [method, operation] of Object.entries(methods)) {
        if (!operation['x-aiplex-clients'].typescript) {
          expect(operation.operationId, 'only Fleet operations may lack a TypeScript method').toMatch(/Fleet/);
          withoutMethod.push(operation.operationId);
          const fleetCall = fleetCalls[operation.operationId];
          expect(fleetCall, operation.operationId).toBeTypeOf('function');
          await expect(fleetCall!()).rejects.toMatchObject({ code: 'CONTRACT_PROBE' });
          const [fUrl, fInit] = fetcher.mock.lastCall!;
          expect(fInit.method).toBe(method.toUpperCase());
          expect(new URL(fUrl).pathname.replace(/\/$/, '')).toBe(resolveTemplate(path));
          continue;
        }
        expect(operation['x-aiplex-clients'].typescript, operation.operationId).toBeTypeOf('string');
        expect(client[operation['x-aiplex-clients'].typescript as keyof typeof client], operation.operationId).toBeTypeOf('function');
        const call = calls[operation.operationId];
        expect(call, operation.operationId).toBeTypeOf('function');
        await expect(call!()).rejects.toMatchObject({ code: 'CONTRACT_PROBE' });
        const [url, init] = fetcher.mock.lastCall!;
        expect(init.method).toBe(method.toUpperCase());
        expect(new URL(url).pathname.replace(/\/$/, '')).toBe(resolveTemplate(path));
        seen.push(operation.operationId);
      }
    }
    expect(seen.sort()).toEqual(Object.keys(calls).sort());
    expect(withoutMethod.length, 'the Fleet operations are in the schema').toBe(16);
    expect(withoutMethod.sort()).toEqual(Object.keys(fleetCalls).sort());
  });
});
