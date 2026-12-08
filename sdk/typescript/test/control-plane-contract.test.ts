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
});

describe('operation route conformance', () => {
  it('sends every declared stable operation to its manifest method and path', async () => {
    const fetcher = vi.fn().mockImplementation(async () => new Response('{"code":"CONTRACT_PROBE","message":"probe"}', { status: 418 }));
    const client = new AiplexClient({ baseUrl: 'https://aiplex.invalid', token: 'session', fetch: fetcher });
    const id = 'contract?probe';
    const accessPoint = parseAccessPointSpec({ ...fixture('access-point'), id });
    const budget = parseBudgetSpec({ ...fixture('budget'), id });
    const policy: AccessPolicy = { id, scope: { kind: 'tenant' }, mode: 'enforce', default_effect: 'allow' };
    const calls: Record<string, () => Promise<unknown>> = {
      listAccessPoints: () => client.listAccessPoints(), getAccessPoint: () => client.getAccessPoint(id),
      putAccessPoint: () => client.putAccessPoint(accessPoint, 3), deleteAccessPoint: () => client.deleteAccessPoint(id, 3),
      listBudgets: () => client.listBudgets(), getBudget: () => client.getBudget(id), putBudget: () => client.putBudget(budget, 3), deleteBudget: () => client.deleteBudget(id, 3),
      getBudgetStatus: () => client.getBudgetStatus(id), previewBudget: () => client.previewBudget({ subject: { principal: 'user' } }),
      explainRequest: () => client.explainRequest(id), inspectionCoverage: () => client.inspectionCoverage(), previewInspection: () => client.previewInspection({surface:"demo"}),
      queryUsageRecords: () => client.listUsageRecords(), getUsageRecord: () => client.getUsageRecord(id), summarizeUsage: () => client.usageSummary(), listCapabilities: () => client.listCapabilities(),
      listAccessPolicies: () => client.listPolicies(), getAccessPolicy: () => client.getPolicy(id),
      putAccessPolicy: () => client.putPolicy(policy, 3), deleteAccessPolicy: () => client.deletePolicy(id, 3),
      explainAccessPolicy: () => client.explainPolicy({ input: { plane: 'model', caller: { groups_known: true } } }),
      projectAccessPolicies: () => client.projectPolicies({ access_point_id: 'ap', group: { id: 'eng' } }),
      testAccessPolicy: () => client.testPolicy(id, { input: { plane: 'model', caller: { groups_known: true } } }),
    };
    const seen: string[] = [];
    const withoutMethod: string[] = [];
    for (const [path, methods] of Object.entries(schema.paths) as [string, Record<string, any>][]) {
      for (const [method, operation] of Object.entries(methods)) {
        // An operation with no TypeScript method yet is reached through the
        // transport; the Fleet test below covers it.
        if (!operation['x-aiplex-clients'].typescript) {
          expect(operation.operationId, 'only Fleet operations may lack a TypeScript method').toMatch(/Fleet/);
          withoutMethod.push(operation.operationId);
          continue;
        }
        expect(operation['x-aiplex-clients'].typescript, operation.operationId).toBeTypeOf('string');
        expect(client[operation['x-aiplex-clients'].typescript as keyof typeof client], operation.operationId).toBeTypeOf('function');
        const call = calls[operation.operationId];
        expect(call, operation.operationId).toBeTypeOf('function');
        await expect(call!()).rejects.toMatchObject({ code: 'CONTRACT_PROBE' });
        const [url, init] = fetcher.mock.lastCall!;
        expect(init.method).toBe(method.toUpperCase());
        expect(new URL(url).pathname.replace(/\/$/, '')).toBe(path.replace('{id}', encodeURIComponent(id)).replace(/\/$/, ''));
        seen.push(operation.operationId);
      }
    }
    expect(seen.sort()).toEqual(Object.keys(calls).sort());
    expect(withoutMethod.length, 'the Fleet operations are in the schema').toBe(16);
  });
});
