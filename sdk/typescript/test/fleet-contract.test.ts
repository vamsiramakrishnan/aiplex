import { readFileSync } from 'node:fs';
import { describe, expect, it, vi } from 'vitest';
import { isRevisionConflict, isRevisionRequired } from '../src/index.js';
import { HTTPError, httpRequest, parseJSON } from '../src/transport.js';

// schemas/control-plane/testdata/fleet.json is read by the Go and Python SDK
// tests too, and the handler test in internal/api proves the server sends
// these exact responses. There are no Fleet convenience methods in this client
// yet, so the scenarios drive the transport (httpRequest, readHTTPError) the
// way a caller of the generated contract would.

interface Step {
  source: string;
  as: string;
  method: string;
  path: string;
  if_match?: string;
  body?: unknown;
  expect: { status: number; etag?: string; code?: string; fields?: Record<string, unknown> };
  schema?: string;
  response_body: unknown;
}
interface Scenario { name: string; description: string; steps: Step[] }
const fixture = JSON.parse(readFileSync(new URL('../../../schemas/control-plane/testdata/fleet.json', import.meta.url), 'utf8')) as { scenarios: Scenario[] };
const schema = JSON.parse(readFileSync(new URL('../../../schemas/control-plane/openapi.json', import.meta.url), 'utf8'));

const scenario = (name: string): Scenario => {
  const found = fixture.scenarios.find((s) => s.name === name);
  if (!found) throw new Error(`fixture has no scenario ${name}`);
  return found;
};

const field = (value: unknown, path: string): unknown =>
  path.split('.').reduce<unknown>((cur, seg) => (cur === null || typeof cur !== 'object' ? undefined : (cur as Record<string, unknown>)[seg]), value);

interface Replayed { status: number; etag: string | null; body: any }

/** Sends one fixture step through the transport against a mocked fetch. */
async function send(step: Step): Promise<{ result?: Replayed; error?: HTTPError; request: { url: string; init: RequestInit & { headers: Record<string, string> } } }> {
  const fetcher = vi.fn().mockImplementation(async () => new Response(JSON.stringify(step.response_body), {
    status: step.expect.status,
    headers: { 'Content-Type': 'application/json', ...(step.expect.etag ? { ETag: step.expect.etag } : {}) },
  }));
  const headers: Record<string, string> = {};
  if (step.if_match !== undefined) headers['If-Match'] = step.if_match;
  try {
    const result = await httpRequest<Replayed>(`https://aiplex.invalid${step.path}`, { fetch: fetcher, method: step.method, headers, token: 'fixture-token-0000', json: step.body }, async (response) => ({
      status: response.status, etag: response.headers.get('ETag'), body: parseJSON(await response.text()),
    }));
    const [url, init] = fetcher.mock.lastCall!;
    return { result, request: { url, init } };
  } catch (error) {
    if (!(error instanceof HTTPError)) throw error;
    const [url, init] = fetcher.mock.lastCall!;
    return { error, request: { url, init } };
  }
}

describe('shared Fleet fixture through the TypeScript transport', () => {
  it('has the four scenarios the contract promises', () => {
    expect(fixture.scenarios.map((s) => s.name)).toEqual(['create_read', 'stale_if_match', 'receipt_replay', 'refused_promotion']);
  });

  for (const sc of fixture.scenarios) {
    for (const [i, step] of sc.steps.entries()) {
      it(`${sc.name} step ${i}: ${step.method} ${step.path}`, async () => {
        const { result, error, request } = await send(step);
        expect(new URL(request.url).pathname).toBe(step.path);
        expect(request.init.method).toBe(step.method);
        expect(request.init.headers['If-Match']).toBe(step.if_match);
        if (step.expect.code === undefined) {
          expect(error).toBeUndefined();
          expect(result!.status).toBe(step.expect.status);
          expect(result!.etag).toBe(step.expect.etag ?? null);
          for (const [path, want] of Object.entries(step.expect.fields ?? {})) expect(field(result!.body, path), path).toEqual(want);
          // The ETag quotes the revision of the record the body carries.
          const revision = field(result!.body, 'revision') ?? field(result!.body, 'device.revision');
          if (step.expect.etag && revision !== undefined) expect(step.expect.etag).toBe(`"${revision}"`);
        } else {
          expect(result).toBeUndefined();
          expect(error!.status).toBe(step.expect.status);
          expect(error!.code).toBe(step.expect.code);
          expect(isRevisionConflict(error)).toBe(step.expect.code === 'REVISION_CONFLICT');
          expect(isRevisionRequired(error)).toBe(step.expect.code === 'REVISION_REQUIRED');
          for (const [path, want] of Object.entries(step.expect.fields ?? {})) expect(field({ details: error!.details }, path), path).toEqual(want);
        }
      });
    }
  }

  it('create and read: the rollout is active at revision 2 with the create and activate decisions', async () => {
    const [ring, create, read] = await Promise.all(scenario('create_read').steps.map(send));
    expect(ring.result!.etag).toBe('"1"');
    expect(create.result!.etag).toBe('"2"');
    expect(create.result!.body.revision).toBe(2);
    expect(create.result!.body.spec.status.state).toBe('active');
    expect(read.result!.body).toEqual(create.result!.body);
  });

  it('stale If-Match is a revision conflict, not a missing revision', async () => {
    const steps = scenario('stale_if_match').steps;
    const stale = await send(steps[2]!);
    expect(stale.request.init.headers['If-Match']).toBe('1');
    expect(stale.error!.status).toBe(409);
    expect(isRevisionConflict(stale.error)).toBe(true);
    expect(isRevisionRequired(stale.error)).toBe(false);
    const unsent = await send(steps[4]!);
    expect(unsent.request.init.headers['If-Match']).toBeUndefined();
    expect(unsent.error!.status).toBe(428);
    expect(isRevisionRequired(unsent.error)).toBe(true);
    expect(isRevisionConflict(unsent.error)).toBe(false);
  });

  it('receipt replay: the second answer says replayed, and a changed body is a conflict', async () => {
    const steps = scenario('receipt_replay').steps;
    const first = await send(steps[3]!);
    const replay = await send(steps[4]!);
    expect(first.result!.body).toMatchObject({ replayed: false, outcome: 'converged' });
    expect(replay.result!.body).toMatchObject({ replayed: true, outcome: 'converged' });
    expect(replay.result!.body.device_id).toBe(first.result!.body.device_id);
    expect(JSON.stringify(steps.map((s) => s.response_body))).not.toMatch(/Bearer|fixture-token/);
    const conflict = await send(steps[5]!);
    expect(conflict.error!.code).toBe('FLEET_RECEIPT_CONFLICT');
    expect(isRevisionConflict(conflict.error)).toBe(false);
  });

  it('refused promotion: FLEET_GATE_UNMET carries the gate result and is not a revision conflict', async () => {
    const steps = scenario('refused_promotion').steps;
    const refused = await send(steps[4]!);
    expect(refused.request.init.headers['If-Match']).toBe('2');
    expect(refused.error!.status).toBe(409);
    expect(refused.error!.code).toBe('FLEET_GATE_UNMET');
    expect(isRevisionConflict(refused.error)).toBe(false);
    const gate = (refused.error!.details as { gate: { met: boolean; rings: { ring: string; targeted: boolean }[] } }).gate;
    expect(gate.met).toBe(false);
    expect(gate.rings[0]).toMatchObject({ ring: 'canary', targeted: true });
    // Nothing was written: the rollout reads back at the same revision.
    const after = await send(steps[5]!);
    expect(after.result!.body.revision).toBe(2);
  });
});

/**
 * Operations without a TypeScript convenience method. Each is covered by a
 * scenario above or named here, so a new operation cannot appear unclassified.
 */
const fleetWithoutScenario = [
  'deleteFleetDevice', 'deleteFleetRollout', 'getFleetDevice', 'getFleetRolloutStatus',
  'listFleetDevices', 'listFleetRings', 'listFleetRollouts', 'updateFleetDevice',
];

describe('operations without a TypeScript method', () => {
  const methodLess: { id: string; method: string; path: string }[] = [];
  for (const [path, methods] of Object.entries(schema.paths) as [string, Record<string, any>][]) {
    for (const [method, operation] of Object.entries(methods)) {
      if (!operation['x-aiplex-clients'].typescript) methodLess.push({ id: operation.operationId, method: method.toUpperCase(), path });
    }
  }
  const pattern = (path: string) => new RegExp(`^${path.replace(/\{id\}/g, '[^/]+')}$`);

  it('are Fleet operations, each covered by a shared scenario or the explicit list', () => {
    expect(methodLess.length).toBe(16);
    const covered = new Set<string>();
    for (const sc of fixture.scenarios) {
      for (const step of sc.steps) {
        for (const op of methodLess) if (op.method === step.method && pattern(op.path).test(step.path)) covered.add(op.id);
      }
    }
    const uncovered = methodLess.map((op) => op.id).filter((id) => !covered.has(id)).sort();
    expect(uncovered).toEqual([...fleetWithoutScenario].sort());
    for (const op of methodLess) expect(op.id).toMatch(/Fleet/);
  });

  it('declare their If-Match semantics and refusals', () => {
    for (const [, methods] of Object.entries(schema.paths) as [string, Record<string, any>][]) {
      for (const [method, operation] of Object.entries(methods)) {
        if (!/Fleet/.test(operation.operationId)) continue;
        const header = (operation.parameters as { name: string; required: boolean }[]).find((p) => p.name === 'If-Match');
        if (method === 'delete') expect(header?.required, operation.operationId).toBe(true);
        if (operation.operationId === 'decideFleetRollout' || operation.operationId === 'updateFleetDevice') expect(header?.required, operation.operationId).toBe(true);
        if (operation.operationId === 'putFleetRing' || operation.operationId === 'putFleetRollout') expect(header?.required, operation.operationId).toBe(false);
        expect(Array.isArray(operation['x-aiplex-preconditions']), operation.operationId).toBe(true);
        if (header?.required) {
          const codes = (operation['x-aiplex-preconditions'] as { code: string }[]).map((p) => p.code);
          expect(codes, operation.operationId).toEqual(expect.arrayContaining(['REVISION_REQUIRED', 'REVISION_CONFLICT']));
        }
      }
    }
  });
});
