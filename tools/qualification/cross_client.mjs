// This helper takes credentials only on stdin from cross_client.py.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { AiplexClient, isRevisionConflict } from '../../sdk/typescript/dist/index.js';

const [baseUrl, token, id] = JSON.parse(readFileSync(0, 'utf8'));
assert.match(baseUrl, /^http:\/\/127\.0\.0\.1:[1-9][0-9]{0,4}$/);
const client = new AiplexClient({ baseUrl, token, timeoutMs: 5000 });
const saved = await client.getBudget(id);
// An old client's create must not reset the already-spent Python budget.
await assert.rejects(client.putBudget(saved.spec, 0), isRevisionConflict);
const status = await client.getBudgetStatus(id);
assert.deepEqual([status.unit, status.limit, status.spent, status.reserved, status.remaining],
                 ['requests', '1', '1', '0', '0']);
const page = await client.listUsageRecords({}, { limit: 3 });
assert.ok(!page.nextCursor);
console.log(JSON.stringify(page.records.map(row => [
  row.id, row.requestId, row.principalId, row.status, row.usage?.totalTokens ?? null,
])));
