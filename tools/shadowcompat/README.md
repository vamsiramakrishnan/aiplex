# Shadow inspection across releases

Run the v2.3.3 and v2.4.0 SDKs against the current server and the old server.
Use a Git checkout containing the two release commits, the Go version in
`go.mod`, Node/npm and Python with `httpx` and `jsonschema`. The runner builds
the clients from the exact release commits, uses the locked npm dependencies
and runs local HTTP handlers, an upstream mock and SQLite.

From the repository root, use fresh output paths for the acceptance run and
the independent v2.4.0 negative control.

```bash
python3 tools/shadowcompat/run.py --evidence /tmp/shadow-candidate
python3 tools/shadowcompat/run.py --evidence /tmp/shadow-release --expect-old-writer-unsafe
```

For repeated runs, supply clean release worktrees with `--old-checkout` for
v2.3.3 and `--new-checkout` for v2.4.0. Without them the runner creates temporary
detached worktrees and removes them on exit. It injects only the tagged test
files into the release checkouts. Both runs use the two unmodified SDK and
schema versions. The negative control changes the upgrade target from the
working tree to v2.4.0 and requires the actual old Go writer to reproduce
the unsafe policy edit. It cannot turn a candidate failure into a pass.

Each scenario runs five public SDK operations per language and release.
The same resource, ledger and quota database passes through four phases.

| Phase | Server | Checks |
| --- | --- | --- |
| Baseline | v2.3.3 | Enforcing only |
| Upgrade | Target | Disabled, enabled, then disabled with history |
| Rollback | v2.3.3 | Fail closed with incompatible configuration, then serve after removal |
| Re-upgrade | Target | Read the original shadow evidence and verify the balances |

The unsafe rollback deliberately leaves a shadow policy in place. The
fixture deletes it through the store after checking both 503 responses.
In production, delete it on the newer server before rolling back.

Check `manifest.json` for version and schema identities. Each stage retains
actual responses, quota vectors, SDK outcomes, and Ajv and Python jsonschema
results. The validators check closed objects and required fields. Ajv skips
format assertions for OpenAPI-specific formats. The runner asserts each
expected failure reason, including missing scale on unknown costs in both
old schemas. It also checks the candidate's default and enforcing-only
responses against the corrected document. The extra settled-only list
isolates the shadow check from the frozen cost defect. The only synthetic
payload adds hooks to a productivity receipt to exercise the fifth schema
path. Actual productivity responses contain no hooks.

Read [the acceptance report](../../docs/shadow-cross-version-acceptance.md)
for results and limits. No live model, scanner, cloud deployment, or paid
inference is needed.
