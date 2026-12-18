# Check Anvil’s generated SDKs against AIPlex

This optional check runs a real Anvil HTTP fleet with one payments bundle, the AIPlex API and CLI, and the bundle’s Python and TypeScript clients. Use a trusted checkout and generated code. The check builds AIPlex, starts local processes and stops them on exit. It uses the existing Anvil build and needs no provider credentials.

## Prepare the fixture

We verified [Anvil 91770d95](https://github.com/vamsiramakrishnan/anvil/tree/91770d95efe7c8d011ec452044a697f0be075b34). In a built Anvil checkout, generate the example and compile its TypeScript SDK with the checkout’s compiler. Use a fresh output directory.

```bash
node packages/cli/dist/bin-anvil.js compile examples/payments/openapi.yaml \
  --manifest examples/payments/anvil.yaml --service payments --out generated/payments
packages/cli/node_modules/.bin/tsc -p generated/payments/sdk/typescript/tsconfig.json
```

## Run from the AIPlex repository

With Go, Node.js and Python 3 on your path, run the check. To use another directory for the same fixture, set `ANVIL_BUNDLE` to its path.

```bash
ANVIL_ROOT=../anvil tools/qualification/anvil/check.sh
```

The test starts `anvil serve mcp generated/payments --fleet --http PORT --host 127.0.0.1` in development mode. It supplies a temporary bearer through Anvil’s principal directory with the `payments.read` scope. Loopback here uses HTTP without inbound OIDC.

AIPlex imports only `payments_get_payment` from `sdk/manifest.json` and checks it through `/ap/finance/mcp`. Both clients use the verified gateway URL and connector to request a dry run of `payments.payments.get`. Each must decode a GET plan for `/payments/pay_123`. The test requires exactly two successful, attributed ledger entries against a two-request budget. Neither SDK sends a request to the payments provider. Kubernetes, mesh identity and provider execution require separate qualification.

## Verify a Branchyard turn with Straitjacket

Build the fixture above using [Anvil with connectors sdk](https://github.com/vamsiramakrishnan/anvil/tree/6d11fc2940a9b9fb0b3f252d6af3fb619582c2ea). Ensure `packages/cli/dist/bin-anvil.js` is executable. Use a local Unix checkout with Git, Python 3.11 or newer, the Straitjacket `ctx` CLI, and Branchyard's `by` and `fake-acp-agent`. Install the CLIs from the revisions under test. With the four repositories side by side, start in AIPlex and run the following commands.

```bash
(cd ../branchyard && cargo build --locked --bin by --bin fake-acp-agent)
python3 -m venv ../straitjacket/.venv
../straitjacket/.venv/bin/python -m pip install -e ../straitjacket
export PATH="$(cd ../branchyard && pwd)/target/debug:$(cd ../straitjacket && pwd)/.venv/bin:$PATH"
ANVIL_ROOT=../anvil tools/qualification/anvil/check.sh --companions
```

This runs the Python and TypeScript checks and an extra test with a scripted ACP harness, a mock model, and two real Anvil HTTP servers. Every file and trust decision for the turn goes into temporary directories. The test creates no remote resources.

1. Serve identical payments bundles as separate connections with different secrets. Verify each expected read tool through the same access point.
2. Run `by tools publish` against a private tool store. Check the generated connector names and compose the two harness packages into one Python client. An old cache that reuses one connector's SDK for another must fail here.
3. Run `by` with its model gateway. Reject an ambiguous operation, call the model once and generate the caller’s Python SDK and preview both payment lookups in one CEL program. Two discovery passes over two connectors must leave four unbilled list records. Check that the child has no AIPlex token in its environment. The AIPlex loopback proxy adds the session tag to SDK calls.
4. Have Straitjacket save both plans. Read each by JSON pointer and compare it with the SDK result.
5. Require the next model call to return HTTP 429 with a retry interval. Check the Branchyard refusal code, join the first model event to the ledger by request and call IDs and verify three successful managed records for the same principal and request budget. The mock model must see exactly one request.
6. Stop the archive server. Discovery must still verify payments and reject the missing archived operation. Verify that strict SDK generation refuses to replace the last complete TypeScript module.

This is an isolated development fixture. It exercises Branchyard's local model route and an explicit AIPlex route for SDK calls. Native Branchyard connector grants, delegated write approvals, container isolation, real model billing and enterprise identities need separate checks.
