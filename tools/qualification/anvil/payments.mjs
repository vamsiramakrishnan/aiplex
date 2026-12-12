import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";
import { join } from "node:path";

const sdk = join(process.env.ANVIL_BUNDLE, "sdk/typescript/dist/index.js");
const { PaymentsClient } = await import(pathToFileURL(sdk));
const plan = await new PaymentsClient().getPayment({ payment_id: "pay_123" }, { dryRun: true });
assert.equal(plan.operation, "payments.payments.get");
assert.equal(plan.method, "GET");
assert.ok(plan.url.endsWith("/payments/pay_123"));
