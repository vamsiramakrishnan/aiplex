"""Exercise one prebuilt AIPlex binary, its local issuer and both SDKs.

Run with Python 3.10+ and httpx. --typescript also requires Node 20+ and
`npm --prefix sdk/typescript run build`. No provider keys or remote targets.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
BUDGET = "shared-engineering"
ORIGIN = re.compile(r"http://127\.0\.0\.1:([1-9][0-9]{0,4})")


class Failure(Exception):
    pass


def check(condition, message):
    if not condition:
        raise Failure(message)


def validate_state(state, pid):
    for key in ("url", "issuer_url"):
        origin = ORIGIN.fullmatch(state[key])
        check(origin and int(origin[1]) <= 65535, "expected a loopback origin")
    check(state["pid"] == pid and state["provider"] == "mock" and state["quota"] is True,
          "expected the owned mock stack with quota enabled")
    return state["url"]


def wait_stack(process, home):
    deadline = time.monotonic() + 60
    path = Path(home, ".aiplex", "dev.json")
    while time.monotonic() < deadline:
        check(process.poll() is None, "aiplex dev exited during startup")
        try:
            return validate_state(json.loads(path.read_text()), process.pid)
        except (FileNotFoundError, json.JSONDecodeError):
            time.sleep(0.05)  # State is published after seeding, possibly in multiple writes.
    raise Failure("aiplex dev did not finish seeding within 60 seconds")


def read_ledger(client):
    # Only reads can be retried. Each model request below runs exactly once.
    deadline = time.monotonic() + 5
    while True:
        page = client.list_usage_records(limit=3)
        if len(page.records) >= 2:
            check(len(page.records) == 2 and not page.next_cursor, "unexpected extra ledger rows")
            return page.records
        check(time.monotonic() < deadline, "missing ledger rows")
        time.sleep(0.05)


def verify_denial(response):
    check(response.status_code == 429
          and response.headers.get("X-Aiplex-Error-Code") == "QUOTA_BUDGET_EXHAUSTED"
          and response.headers.get("X-Aiplex-Attempts") == "0"
          and response.headers.get("Retry-After"),
          f"expected a quota refusal before dispatch, received HTTP {response.status_code}")


def verify_ledger(admin, clients, principals, ids, tokens):
    from aiplex import AiplexError

    status = admin.get_budget_status(BUDGET)
    check((status.unit, status.limit, status.spent, status.reserved, status.remaining)
          == ("requests", "1", "1", "0", "0"), "Python SDK budget mismatch")
    rows = {row.request_id: row for row in read_ledger(admin)}
    check(set(rows) == set(ids), "unexpected request IDs in ledger")
    expected = []
    for index, request_id in enumerate(ids):
        row = rows[request_id]
        check(row.id and row.principal_id == principals[index] and row.tenant_id == "development"
              and row.access_point_id == "local" and row.source == "managed"
              and row.status == ("ok", "denied")[index] and row.http_status == (200, 429)[index],
              "ledger attribution mismatch")
        check([a.outcome for a in row.attempts] == [("ok", "quota_denied")[index]],
              "unexpected routing attempts")
        total = row.usage.total_tokens if row.usage else None
        check(total == (tokens, None)[index], "reported and unknown token counts must stay distinct")
        expected.append([row.id, request_id, row.principal_id, row.status, total])
        own = clients[index].list_usage_records(limit=3)
        check([r.id for r in own.records] == [row.id] and not own.next_cursor,
              "caller must see exactly their own ledger row")
        check([a.surface_ref for a in own.records[0].attempts] == ["backend-1"],
              "caller should see only a masked backend")
        try:
            clients[index].get_usage_record(rows[ids[1 - index]].id)
        except AiplexError as error:
            check((error.status_code, error.code) == (404, "NOT_FOUND"),
                  "private record should be indistinguishable from a missing record")
        else:
            raise Failure("caller read a peer's ledger row")
    check(BUDGET in rows[ids[0]].budget_ids, "successful call missing budget attribution")
    check(expected[0][0] != expected[1][0], "duplicate usage record ID")

    return sorted(expected), status


def exercise(binary, env, url, typescript):
    # Import lazily so offline unit tests can run without SDK dependencies.
    sys.path.insert(0, str(ROOT / "sdk/python/src"))
    import httpx
    from aiplex import Budget, BudgetLimit, BudgetMembers, BudgetWindow, Client, GroupRef

    def cli(*args):
        result = subprocess.run([binary, *args, "-o", "json"], env=env, cwd=env["HOME"],
                                capture_output=True, timeout=15)
        check(result.returncode == 0, f"aiplex {args[0]} {args[1]} failed")
        return json.loads(result.stdout)

    finance = cli("dev", "token", "--user", "finance", "--role", "admin")
    members = [cli("dev", "token", "--user", name, "--groups", "eng") for name in ("alice", "bob")]
    principals = [member["principal_id"] for member in members]
    check(all(principals) and len(set(principals)) == 2, "issuer returned ambiguous identities")

    with httpx.Client(timeout=5, trust_env=False, follow_redirects=False) as http:
        admin = Client(url, finance["token"], http_client=http, timeout=5)
        source = admin.get_budget("dev-team-daily").spec.members.groups[0].source
        check(source, "seed budget has no verified membership source")
        # Anchor the window at startup so a UTC midnight cannot reset this budget.
        admin.put_budget(Budget(
            id=BUDGET, display_name="Shared engineering", limit=BudgetLimit(unit="requests", amount="1"),
            window=BudgetWindow(kind="tumbling", hours=1, anchor=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())),
            members=BudgetMembers(groups=[GroupRef(id="eng", source=source)]),
        ))
        clients = []
        for member in members:
            cli("agents", "user-scopes", "set", member["principal_id"], "--scopes",
                "llm:model:mock-gpt-ha,llm:model:mock-gpt,llm:surface:local-models:*,llm:surface:local-models-b:*")
            client = Client(url, member["token"], http_client=http, timeout=5)
            clients.append(client)
            identity = client.whoami().identity
            check(identity.principal_id == member["principal_id"], "token resolved to the wrong principal")

        def chat(member):
            return http.post(url + "/ap/local/v1/chat/completions",
                             headers={"Authorization": "Bearer " + member["token"]},
                             json={"model": "mock-gpt-ha", "messages": [{"role": "user", "content": "hello"}]})

        allowed = chat(members[0])
        check(allowed.status_code == 200 and allowed.headers.get("X-Aiplex-Attempts") == "1",
              f"expected one successful mock request, received HTTP {allowed.status_code}")
        tokens = allowed.json()["usage"]["total_tokens"]
        check(type(tokens) is int and tokens > 0, "mock usage missing")
        refused = chat(members[1])
        verify_denial(refused)
        ids = [r.headers["X-Aiplex-Request-Id"] for r in (allowed, refused)]
        check(all(ids) and len(set(ids)) == 2, "missing or duplicate request IDs")
        expected, balance = verify_ledger(admin, clients, principals, ids, tokens)

    status = cli("budgets", "status", BUDGET)
    counters = ("spent", "reserved", "remaining")
    check(all(status[key] == getattr(balance, key) for key in counters),
          "CLI budget mismatch")
    page = cli("usage", "records")
    check(not page.get("next_cursor"), "CLI returned a partial ledger")
    records = page["records"]
    check(sorted([[r["id"], r["request_id"], r["principal_id"], r["status"],
                   (r.get("usage") or {}).get("total_tokens")] for r in records]) == expected,
          "CLI ledger mismatch")
    if typescript:
        probe = Path(__file__).with_suffix(".mjs").resolve()
        result = subprocess.run(["node", probe], cwd=env["HOME"], env=env, capture_output=True,
                                input=json.dumps([url, finance["token"], BUDGET]).encode(), timeout=20)
        check(result.returncode == 0, "TypeScript SDK failed budget, revision or usage checks")
        check(sorted(json.loads(result.stdout)) == expected, "TypeScript SDK ledger mismatch")
    return {
        "clients": ["cli", "python"] + (["typescript"] if typescript else []),
        "shared_budget": {key: int(status[key]) for key in counters},
        "http_statuses": [r.status_code for r in (allowed, refused)],
        "reported_upstream_attempts": [int(r.headers["X-Aiplex-Attempts"]) for r in (allowed, refused)],
    }


def run(binary, typescript):
    binary = binary.resolve(strict=True)
    original = binary.stat()
    digest = hashlib.sha256()
    with binary.open("rb") as stream:
        for block in iter(lambda: stream.read(1 << 20), b""):
            digest.update(block)
    with tempfile.TemporaryDirectory(prefix="aiplex-qualification-") as home:
        env = {"HOME": home, "TMPDIR": home, "PATH": os.environ["PATH"],
               "AIPLEX_ENTERPRISE_CONFIG": str(Path(home, "empty.json"))}
        process = subprocess.Popen(
            [binary, "dev", "--port", "0", "--quota", "--provider", "mock",
             "--no-console", "--no-default-origins"],
            start_new_session=True, cwd=home, env=env, stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            evidence = exercise(binary, env, wait_stack(process, home), typescript)
        finally:
            process.terminate()
            try:
                process.wait(timeout=15)
            except subprocess.TimeoutExpired:
                os.killpg(process.pid, signal.SIGKILL)
                process.wait(timeout=5)
                raise Failure("aiplex dev did not stop cleanly")
        check(process.returncode == 0, "aiplex dev exited unexpectedly")
    final = binary.stat()
    check(os.path.samestat(original, final) and original.st_mtime_ns == final.st_mtime_ns,
          "binary changed during qualification")
    print(json.dumps({"evidence": "local-mock", "binary_sha256": digest.hexdigest(), **evidence}))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--typescript", action="store_true")
    args = parser.parse_args()

    def terminate(signum, frame):
        raise SystemExit(128 + signum)

    signal.signal(signal.SIGTERM, terminate)
    try:
        run(args.binary, args.typescript)
    except Failure as error:
        sys.exit(str(error))
    except Exception as error:
        # Never print SDK response bodies, CLI output or token-bearing inputs.
        sys.exit(f"cross-client qualification failed ({type(error).__name__})")
