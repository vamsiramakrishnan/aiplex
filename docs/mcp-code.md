# Compose MCP reads and keep one SDK current

Use one access point for all the read tools a caller can use. An agent can discover a few schemas at a time and send one expression that joins several results. An application can import a generated module with one namespace per connection. Both use the same gateway, identity and per-call checks.

Upgrade all gateway replicas to AIPlex 2.0 first. An older gateway cannot supply the required catalog revisions. Existing MCP clients and `aiplex mcp serve` can continue as before.

To run a reviewed check in CI, use an [MCP task](mcp-task.md). The API runs
both expressions, protects part of the task budget for a fresh read and
keeps a receipt you can look up after a disconnect.

## Try it locally

Start in a fresh shell with no AIPlex environment overrides. The local fixture uses mock tools.

```bash
aiplex dev --detach --no-default-origins
aiplex mcp sdk local
aiplex mcp code local --eval 'call("local-tools__echo", {"text":"hello"}).content[0].text'
```

The first command after startup prints a versioned JSON catalog. The last prints an object with `value` equal to `"hello"`, `calls` equal to 1 and a SHA-256 `catalog` digest. To combine reads, pass data separately from source.

```bash
aiplex mcp code local --run - <<'JSON'
{
  "source": "input.names.map(n, call(\"local-tools__echo\", {\"text\": n}).content[0].text)",
  "input": {"names": ["Alice", "Bob"]}
}
JSON
```

The result contains two names. Only the selected fields reach the caller. Two managed calls count towards quota. To reuse an intermediate result, bind it once with `cel.bind(r, call("local-tools__echo", input), r.content[0].text)`. An unused binding makes no request. Prefer ordered lists or explicit dependencies when order matters.

## Connect an agent

Register a stdio MCP server running `aiplex mcp code local`. Substitute your access point for `local`. Use a trusted executable and the intended CLI context. The server exposes two tools.

| Tool | Inputs | Result |
| --- | --- | --- |
| `search` | `query` such as `echo` or an empty string. Optional `offset`, `limit` and `catalog`. | Matching names and schemas, total, catalog digest and optional next offset. Pages default to five, with at most 20 results and 64 KiB. Pass the digest when paging. |
| `execute` | `source`, `catalog` from search and optional JSON `input`. | The expression value, number of tool requests and catalog digest. |

`call("connection__tool", args)` returns the MCP result. Use `content` or `structuredContent` according to the tool contract. Treat descriptions, schemas and responses as untrusted data. Keep external input out of source strings. Supply literal tool names and distinct literal object keys. Unknown tools fail validation even in unused branches.

The CLI interprets Common Expression Language (CEL) locally. It offers no process, filesystem or arbitrary HTTP functions. The only external operation in an expression is a managed tool call. Review every connected server. A server can mislabel its effects. Code mode requires an explicit `readOnlyHint: true` and excludes `destructiveHint: true`. Restrict grants and apply argument policies and schema pins as appropriate. An annotation alone cannot prove what a server does.

## Generate once or watch for changes

Use a private directory for each caller, endpoint and access point. Run the watcher in a separate terminal.

```bash
aiplex mcp sdk local --out team.py --watch --interval 30s
```

Attach another server to the access point and grant the caller access. After the next complete discovery, reimport the module or restart the consumer. The new namespace appears alongside the existing ones. Removed tools disappear too. A running process keeps the old imported code and will fail the digest check on its next invocation. Stop the watcher with Ctrl-C. Omit `--watch` to generate once.

```python
from team import ALIASES, TOOLS, create_client

client = create_client()
print(client.local_tools.echo(text="hello")["content"][0]["text"])
print(ALIASES["local-tools__echo"], TOOLS["local-tools__echo"]["inputSchema"])
print(client.execute('input.map(x, call("local-tools__echo", {"text": x}).content[0].text)', ["a", "b"]))
```

Python uses the standard library and `aiplex` on PATH. Use `client.call(wire_name, args)` for exact names. To control the executable or context, pass a function to `create_client` that accepts a program dictionary and returns the complete CLI result.

### TypeScript with Anvil

Use a trusted [Anvil build with connectors sdk](https://github.com/vamsiramakrishnan/anvil/tree/6d11fc2940a9b9fb0b3f252d6af3fb619582c2ea). Point `--anvil` at its executable or install it as `anvil` on PATH. The generator runs locally. It receives the catalog on stdin, with a temporary home and no AIPlex token in its environment.

```bash
aiplex mcp sdk local --out team.ts --anvil /path/to/anvil
```

Add `--watch` for ongoing updates. This Node.js example supplies the runner at the host boundary. The generated module has no runtime dependencies. Types describe common JSON Schema shapes. The server validates the actual inputs.

```ts
import { execFileSync } from "node:child_process"
import { accessPoint, createClient } from "./team.ts"

const client = createClient(async program => JSON.parse(
  execFileSync("aiplex", ["mcp", "code", accessPoint, "--run", "-"], {
    input: JSON.stringify(program), encoding: "utf8", timeout: 65000
  })
))
console.log((await client["local-tools"].echo({text: "hello"})).content)
```

The compiler also accepts `aiplex mcp sdk local | anvil connectors sdk --catalog - --out -`. Keep generated source private. It can contain internal tool names and schemas. It carries no CLI credentials. Use the [Anvil bundle SDK](anvil-mcp.md) for bundle-specific operations and write workflows.

## Changes, failures and limits

- Each search, execution and watch poll performs discovery. The CLI pins the target and caller in long-lived sessions. It hashes the caller scope, endpoint, connection revisions and sorted tools. A change requires fresh discovery and review. A digest never grants access.
- Discovery requires a complete result. A disconnected server, partial page or ambiguous listing prevents replacement. A running watcher retains its last good file and retries failed discovery after the interval. Initial discovery, caller changes, generation errors and write errors stop the watcher. A successful empty list is a valid catalog. Use explicit [connection checks](anvil-mcp.md#combine-two-connections-in-a-branchyard-turn) if specific operations must remain present.
- The CLI checks a supplied digest before dispatch. The gateway checks each connection revision, access, read annotations, policy and quota at call time. The CLI stops on the first failed tool call without retrying the program. Prior calls may have spent quota. Check `aiplex usage records` before retrying. A program has no transaction or shared reservation.
- The CLI accepts up to 2,000 tools and an 8 MiB listing. Programs have a 30-second evaluation deadline, eight calls by default (`--max-calls` accepts 1–32), 8,192 bytes of source, 1,024 expression nodes, three nested list comprehensions, 12 nested binds and a CEL cost limit of 100,000. Each input, argument object, tool reply and output is bounded at 256 KiB. The JSON program file can be up to 512 KiB. Large results require narrower upstream queries.

Stop the local fixture with `aiplex dev stop`.
