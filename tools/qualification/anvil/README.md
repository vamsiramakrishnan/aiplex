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
