"""One scripted Branchyard turn on the AIPlex E2E stack. No provider access."""
import json
import os
import secrets
import selectors
import shlex
import shutil
import subprocess
import sys
import urllib.error
import urllib.request
from pathlib import Path
from urllib.parse import urlsplit


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def run(*args, **kwargs):
    proc = subprocess.run(args, capture_output=True, text=True, timeout=45, **kwargs)
    require(proc.returncode == 0, f"{Path(args[0]).name} {args[1]} failed: {proc.stderr[-750:]}")
    return proc.stdout


def turn(url, sdk, result, cli):
    """Runs inside the branch. Use only the local model gateway and token proxy."""
    require(not os.getenv("AIPLEX_TOKEN"), "AIPlex credential in agent environment")
    require(os.getenv("CTX_PRIVATE_LEDGERS_ALL") == "1", "missing private context ledgers")
    require(os.getenv("CTX_STATE_HOME") and os.getenv("CTX_WINDOW_FILE"), "missing ctx placement")
    model = os.environ["OPENAI_BASE_URL"] + "/chat/completions"
    for endpoint in (url, model):
        u = urlsplit(endpoint)
        require(u.scheme == "http" and u.hostname == "127.0.0.1", "expected loopback")
    os.environ.update(ANVIL_GATEWAY_URL=url, ANVIL_GATEWAY_AUTH="proxy")
    sys.path.insert(0, sdk)
    from anvil_compose import ComposeError, Composite

    def chat():
        body = {"model": "mock-gpt", "messages": [{"role": "user", "content": "check"}]}
        req = urllib.request.Request(model, data=json.dumps(body).encode(), headers={
            "Authorization": "Bearer " + os.environ["OPENAI_API_KEY"],
            "Content-Type": "application/json",
        })
        with urllib.request.urlopen(req, timeout=10) as response:
            require(json.load(response)["choices"], "empty mock response")
            require("X-Aiplex-Request-Id" not in response.headers, "gateway exposed control-plane metadata")

    chat()
    client = Composite()
    require(set(client.connectors()) == {"payments", "archive"}, "unexpected SDK")
    try:
        client.call("payments.payments.get", {"payment_id": "pay_123"}, dry_run=True)
    except ComposeError as error:
        require(error.code == "ambiguous_operation", "unexpected resolution failure")
    else:
        raise RuntimeError("composite silently chose between accounts")
    # Generate one client inside the branch, using only the loopback route.
    # Execute both lookups as one expression, with separate gateway receipts.
    os.environ["AIPLEX_URL"] = url.removesuffix("/ap/finance/mcp")
    run(cli, "mcp", "sdk", "finance", "--out", "finance.py")
    sys.path.insert(0, str(Path.cwd()))
    import finance

    require(sorted(finance.TOOLS) == ["archive__payments_get_payment", "payments__payments_get_payment"],
            "incomplete caller catalog")
    def execute(program):
        reply = json.loads(run(cli, "mcp", "code", "finance", "--run", "-", input=json.dumps(program)))
        require(reply["calls"] == 2, "expected two managed reads")
        return reply

    texts = finance.create_client(execute).execute(
        '{"payments": call("payments__payments_get_payment", input).content[0].text, '
        '"archive": call("archive__payments_get_payment", input).content[0].text}',
        {"payment_id": "pay_123", "anvil_dry_run": True})
    plans = {name: json.loads(text) for name, text in texts.items()}
    for plan in plans.values():
        require(plan["method"] == "GET" and plan["url"].endswith("/payments/pay_123"), "bad SDK plan")
    raw = json.dumps(plans, sort_keys=True)
    receipt = json.loads(run("ctx", "intake", "-", "--name", "payment-plan", "--json", input=raw))
    require(receipt["schema"] == "ctx.intake/v1", "bad context receipt")
    for name, plan in plans.items():
        selected = run("ctx", "get", receipt["address"], "--json-pointer", "/" + name)
        header, selector, payload = selected.split("\n", 2)
        require(receipt["address"] in header and selector.endswith("/" + name)
                and json.loads(payload) == plan, "context lost SDK evidence")
    try:
        chat()
    except urllib.error.HTTPError as error:
        require(error.code == 429 and int(error.headers.get("Retry-After", "0")) > 0, "wrong refusal")
    else:
        raise RuntimeError("fourth request exceeded the shared allowance")
    Path(result).write_text(json.dumps({"address": receipt["address"]}))


def publish_and_compose(repo, work, bundle, anvil):
    """Check what Branchyard actually published, including both connector defaults."""
    bundles, store, skills = work / "bundles", work / "store", work / "skills"
    sources = [shutil.copytree(bundle, bundles / name) for name in ("payments", "archive")]
    # This checkout's store is private to the qualification fixture.
    cli = json.dumps(shlex.join(["node", anvil]))
    (repo / "branchyard.toml").write_text(
        'version = 1\n[models]\nallow = ["*"]\n'
        f'[connectors]\nbundles = {json.dumps(str(bundles))}\nanvil = {cli}\n'
        f'[tools]\nstore = {json.dumps(str(store))}\n')
    local = {"HOME": str(work), "PATH": os.environ["PATH"], "GIT_CONFIG_NOSYSTEM": "1"}
    run("by", "tools", "publish", "--json", env=local)
    skills.mkdir()
    for source in sources:
        package, = (store / "connectors").glob(source.name + "@*")
        manifest = json.loads((package / "harness.json").read_text())
        require(manifest["connector"] == source.name, "package cached under another connector")
        (skills / source.name).symlink_to(package, target_is_directory=True)
    sdk = skills / "_compose"
    run("node", anvil, "connectors", "compose", "--skills-root", skills, "--workspace", bundles,
        *sources, "--out", sdk, env=local)
    return sdk


def qualify(cli, bundle, anvil):
    repo = Path.cwd()
    require(not any(repo.iterdir()) and urlsplit(os.environ["AIPLEX_URL"]).hostname == "127.0.0.1",
            "run through check.sh --companions in the isolated loopback fixture")
    session = "check-" + secrets.token_hex(6)
    agent = shutil.which("fake-acp-agent")
    require(agent, "build Branchyard's fake-acp-agent")
    work = Path.home()
    os.environ.update(CTX_STATE_HOME=str(work / "ctx"), CTX_SESSION_ID=session)
    run("git", "init", "-q", "-b", "main")
    sdk = publish_and_compose(repo, work, bundle, anvil)
    run(cli, "connect", "finance", "--client", "branchyard", "--write", "--yes")
    run("git", "add", "branchyard.toml")
    run("git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
        "commit", "-qm", "Test the local route")
    run("git", "config", "user.name", "Test")
    run("git", "config", "user.email", "test@example.invalid")
    run("by", "config", "validate")
    run("by", "config", "trust")
    result = repo / ".git" / "receipt.json"
    with subprocess.Popen([cli, "auth", "token-proxy", "finance", "--listen", "127.0.0.1:0",
                           "--default-tag", "sj_run=" + session], stdout=subprocess.PIPE,
                          text=True) as proxy:
        try:
            with selectors.DefaultSelector() as selector:
                selector.register(proxy.stdout, selectors.EVENT_READ)
                require(selector.select(10), "token proxy startup timed out")
                line = proxy.stdout.readline().strip()
            require(line.startswith("Listening on http://127.0.0.1:") and line.endswith("/ap/finance"),
                    "token proxy did not start")
            gateway = line.removeprefix("Listening on ") + "/mcp"
            prompt = "SH " + shlex.join(["python3", str(Path(__file__).resolve()), "turn", gateway,
                                         str(sdk / "python"), str(result), cli])
            run("by", "run", "--name", "invoice", "--harness", "gemini-cli", "--command", agent,
                "--model-gateway", "--yes", "--", prompt)
        finally:
            proxy.kill()
    events = json.loads(run("by", "log", "invoice", "--json"))
    if not result.exists():
        raise RuntimeError("scripted turn produced no receipt: " + "".join(
            e.get("event", {}).get("text", "") for e in events)[-1200:])
    receipt = json.loads(result.read_text())
    require(receipt["address"], "empty ctx handle")
    calls = [e["model"]["control_plane"] for e in events
             if e.get("activity") == "model" and e["model"].get("kind") == "call"]
    require(len(calls) == 2 and calls[1].get("error_code") == "QUOTA_BUDGET_EXHAUSTED",
            "unexpected Branchyard call sequence")
    records = json.loads(run(cli, "usage", "records", "--tag", "sj_run=" + session, "-o", "json"))["records"]
    # Generating the module and checking its pin each list both servers.
    # These are audited metadata operations and must never spend the budget.
    successful = [r for r in records if r["status"] == "ok"]
    discovery = [r for r in successful if r["plane"] == "mcplex" and not r.get("tool_name")]
    require(len(discovery) == 4 and all(not r.get("budget_ids") for r in discovery),
            "discovery was missing or billed")
    allowed = [r for r in successful if r not in discovery]
    require(len(allowed) == 3 and {r["plane"] for r in allowed} == {"llmplex", "mcplex"},
            "expected one model and two tools in the session")
    require(all(r["source"] == "managed" and r["principal_display"] == "developer@localhost"
                and "shared" in r["budget_ids"] and r["tags"]["sj_run"] == session
                for r in allowed), "different principal, budget or session")
    model = next(r for r in allowed if r["plane"] == "llmplex")
    tools = [r for r in allowed if r["plane"] == "mcplex"]
    require(model["tags"]["by_branch"] == "invoice" and model["access_point_id"] == "finance" and
            model["request_id"] == calls[0]["request_id"] and
            model["client_request_id"] == calls[0]["call_id"], "model receipt mismatch")
    require({r["resource_id"] for r in tools} == {"payments", "archive"} and
            all(r["access_point_id"] == "finance" and r["tool_name"] == "payments_get_payment" for r in tools),
            "wrong connector operation")
    require("pay_123" not in json.dumps(records), "tool arguments reached usage")
    print(json.dumps({"access_point": model["access_point_id"], "budget": "shared",
                      "allowed": len(allowed), "refused": calls[1]["error_code"],
                      "model_receipt_matched": True, "context_round_trip": True,
                      "ambiguous_operation_rejected": True, "reads_per_program": 2, "unbilled_lists": len(discovery),
                      "connectors": sorted(r["resource_id"] for r in tools)}, sort_keys=True))


if __name__ == "__main__":
    if sys.argv[1] == "turn":
        turn(*sys.argv[2:])
    else:
        qualify(*sys.argv[1:])
