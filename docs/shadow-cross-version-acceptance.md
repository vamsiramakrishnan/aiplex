# Shadow inspection across versions

A v2.3.3 Go client can read a shadow policy from v2.4.0, edit only the
description and silently activate enforcement. The typed client loses
`mode` on read. Version 2.4.1 rejects the implicit change and keeps the
original policy and revision. It also offers an enforcing-only response
for readers with closed inspection schemas.

## Versions and evidence boundary

| Input | Immutable commit |
| --- | --- |
| v2.3.3 server, SDK source and schema | `f07a75f6794c3faf4c0fec4361d9aedcc000240f` |
| v2.4.0 server, SDK source and schema | `47b1a9a384b84eefdf5b36452a38ec87aabec15f` |
| PR #134 exception commit | `6e53986405a8d3d4f0fc110f74837e8be1c46946` |

The original [Contracts run](https://github.com/vamsiramakrishnan/aiplex/actions/runs/52666215558)
reported five `response-optional-property-added` errors. The
[exception commit](https://github.com/vamsiramakrishnan/aiplex/commit/6e53986405a8d3d4f0fc110f74837e8be1c46946)
was followed by [Contracts success](https://github.com/vamsiramakrishnan/aiplex/actions/runs/52666478596).
[PR #134](https://github.com/vamsiramakrishnan/aiplex/pull/134) was merged before
the [v2.4.0 release](https://github.com/vamsiramakrishnan/aiplex/releases/tag/v2.4.0).

The test uses actual release-tag SDK source and public client methods over
loopback HTTP to the real server handlers. It does not substitute today's Go
types for the old SDK. It does not establish the provenance of independently
published PyPI or npm packages. The Python and TypeScript SDK package metadata
in both Git tags remains `0.1.0`. The tests pin the release commits above.

## What the test exercises

The driver runs the same SDK methods while each server's real HTTP handlers
are listening on loopback. Each run checks six scenarios, two SDK versions,
three languages and five operations, for 180 SDK calls. A separate writer
test performs a real Go SDK read, edit and conditional save.

| Check | v2.4.0 | v2.4.1 |
| --- | --- | --- |
| Old Go policy edit with no mode | HTTP 200, revision 1 becomes 2 and the policy enforces | HTTP 400 `INVALID_SPEC`, still shadow at revision 1 |
| Legacy enforcing creates and updates | Mode defaults to enforcement | Same |
| Strict v2.3.3 inspection preview | Rejects `shadow_hooks` | Same default. Enforcing view omits the shadow list |
| Strict v2.3.3 detail, list and explanation | Rejects `shadow` on results, including history | Enforcing view omits whole shadow results |
| Productivity receipt | No hooks | No hooks. A separate synthetic payload exercises the fifth schema change |
| Unknown cost | Frozen schemas require a missing scale | Corrected schema accepts basis alone and requires scale for known amounts |

Use `X-AIPlex-Inspection-View: enforcing` for the older inspection shape.
The server cannot distinguish these SDK releases by their requests alone.
Both frozen validators still reject unknown costs on an unfiltered list
or productivity receipt. The settled-only list isolates the shadow check.
The driver fails if either validator sees any unexpected error or misses
an expected one. It never rewrites a release schema.

On the 2.4.1 run, Python jsonschema and Ajv each checked 54 HTTP responses
and one synthetic probe against three documents. Both produced these counts.

| Document | Valid | Rejected | Reason for rejection |
| --- | ---: | ---: | --- |
| v2.3.3 | 29 | 26 | Unknown costs or shadow evidence in the default view |
| v2.4.0 | 34 | 21 | Unknown costs |
| v2.4.1 | 55 | 0 | None |

For each of the four scenarios served by the candidate, the old schema
accepted the enforcing preview, record detail, explanation and settled-only
list. Only missing scale remained on the full list and productivity receipt.

The ordinary tests also interleave a shadow write between reading and saving
the policy. Both a stale and a prematurely supplied revision return 409.
A failed store lookup returns 503 without exposing the store error.

## Enforcement and accounting

The local upstream returns the same native response with shadow mode on or
off. A real enforcing denial returns 403. A replay returns 409. Neither
dispatches another call. At the token and USD limits a second request
returns 429, with no extra consumption or held funds.

Every successful fixture request settles 14 micro-USD. It reports three
input tokens including one cached, two output tokens, one reasoning token
and six total. Cache writes stay unknown. A fixed policy clock and one
SQLite database preserve quota windows across processes.

The old replica refuses model and preview requests with 503 and zero
upstream calls if the shadow policy is left in place. The test removes
that policy, performs another request on the old server, then reopens
the original record on the newer server. The upgrade recovered one settled
attempt, the rollback four and the re-upgrade five. After six successful
requests the totals were 84 micro-USD and 12 uncached input tokens with
nothing held. The [upgrade guide](compatibility.md#upgrade-from-233)
explains why production rollback must remove incompatible configuration
before routing traffic to older replicas.

Run `python3 tools/shadowcompat/run.py --evidence /tmp/shadow-candidate`
from the repository root. See `tools/shadowcompat/README.md` for the
v2.4.0 negative control and the evidence files. These tests use mock
model traffic. They do not cover live providers, paid scanners,
concurrent replicas behind a load balancer, PostgreSQL, Firestore,
in-flight reservations or rewriting historical rows with an old server.
