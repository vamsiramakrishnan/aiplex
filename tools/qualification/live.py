"""Live acceptance phases for one isolated staging deployment.

Each phase is opt-in and bounded. Reports carry identifiers, counts and reason
codes. They never carry a token, a prompt, a response body or a raw error from
the deployment. A phase stops at its first unexpected answer and never resends
a model call whose outcome it could not read.
"""
from decimal import Decimal, InvalidOperation
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import socket
import ssl
import time
from urllib.parse import quote, urlsplit
import uuid

import compare_billing

PHASES = ("preflight", "identity", "priced", "snapshot", "recheck", "coverage", "reconcile")
LIMIT = 1 << 20
CONTROL_READS = 40
MODEL_CALLS = 3
# The model hosts the egress preset governs by default (docs/enforced-egress.md).
GOVERNED_HOSTS = ("aiplatform.googleapis.com", "generativelanguage.googleapis.com",
                  "cloudcode-pa.googleapis.com", "businessaicode.googleapis.com",
                  "api.anthropic.com", "api.openai.com")
# Claims a caller could try to assert. The API must answer from the token alone.
FORGED = ({"X-Tenant-Id": "aiplex-live-forged"},
          {"X-Aiplex-Principal-Id": "aiplex-live-forged"},
          {"X-Forwarded-User": "aiplex-live-forged"},
          {"X-Goog-Authenticated-User-Email": "accounts.google.com:forged@example.invalid"})
PROMPT = "Reply OK"
MODEL = r"[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,127}"


class Failure(ValueError):
    """A reason code that is safe to print."""


def require(condition, code):
    if not condition:
        raise Failure(code)


def text(value):
    return isinstance(value, str) and value.strip() != ""


def fingerprint(value):
    return hashlib.sha256(value.encode()).hexdigest()[:12]


def https(host, port, method, path, headers, body=None, timeout=10):
    # Explicit HTTPS connections do not follow redirects, retry or use proxy settings.
    conn = http.client.HTTPSConnection(host, port, timeout=timeout)
    try:
        conn.request(method, path, body=body, headers=headers)
        response = conn.getresponse()
        raw = response.read(LIMIT + 1)
        return response.status, {k.lower(): v for k, v in response.getheaders()}, raw
    finally:
        conn.close()


def credential(name, file_name):
    path = os.getenv(file_name)
    value = Path(path).read_text().rstrip("\r\n") if path else os.getenv(name, "")
    require(re.fullmatch(r"[!-~]{1,16384}", value), "credential_" + name.lower())
    return value


class Deployment:
    """One deployment origin and access point, with a cap on control reads."""

    def __init__(self, url, access_point, send=https, reads=CONTROL_READS):
        target = urlsplit(url)
        require(target.scheme == "https" and target.hostname and target.username is None
                and target.path in ("", "/") and not target.query and not target.fragment, "origin")
        require(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}", access_point or ""), "access_point")
        self.host, self.port, self.access_point = target.hostname, target.port, access_point
        self.send, self.reads, self.model_calls = send, reads, 0

    def get(self, path, token, headers=None):
        require(self.reads > 0, "control_read_cap")
        self.reads -= 1
        status, _, raw = self.send(self.host, self.port, "GET", path,
                                   {"Authorization": "Bearer " + token, **(headers or {})})
        require(status == 200 and len(raw) <= LIMIT, f"read_status_{status}")
        try:
            body = json.loads(raw)
        except ValueError as exc:
            raise Failure("read_not_json") from exc
        require(isinstance(body, dict), "read_not_object")
        return body

    def model_call(self, token, model, client_request_id):
        """One fixed, unstreamed call. A lost answer stops the run: never resend it."""
        require(self.model_calls < MODEL_CALLS, "model_call_cap")
        self.model_calls += 1
        body = json.dumps({"model": model, "max_tokens": 8, "stream": False,
                           "messages": [{"role": "user", "content": PROMPT}]})
        try:
            status, headers, _ = self.send(
                self.host, self.port, "POST", f"/ap/{self.access_point}/v1/chat/completions",
                {"Authorization": "Bearer " + token, "Content-Type": "application/json",
                 "X-Client-Request-Id": client_request_id}, body, 60)
        except (OSError, http.client.HTTPException):
            return {"outcome": "unknown"}
        return {"outcome": "answered", "http_status": status,
                "request_id": headers.get("x-aiplex-request-id", ""),
                "error_code": headers.get("x-aiplex-error-code", ""),
                "attempts": headers.get("x-aiplex-attempts", "")}

    def whoami(self, token, headers=None):
        body = self.get("/api/v1/iam/whoami", token, headers)
        identity = body.get("identity") or {}
        principal, tenant = identity.get("principal_id"), body.get("tenant_id")
        require(text(principal) and text(tenant), "identity_incomplete")
        return {"principal_id": principal, "tenant_id": tenant,
                "groups_known": identity.get("groups_known") is True}

    def budgets(self, token):
        budgets = self.get("/api/v1/me/budgets", token).get("budgets")
        require(isinstance(budgets, list), "budgets_shape")
        return budgets

    def record(self, token, request_id, polls=10, pause=2.0):
        """The caller's own record of one request. Ledger writes can lag the answer."""
        require(text(request_id), "request_id_missing")
        for attempt in range(polls):
            page = self.get("/api/v1/usage/records?limit=5&request_id=" + quote(request_id, safe=""), token)
            records = [r for r in page.get("records") or [] if r.get("request_id") == request_id]
            require(len(records) <= 1, "record_duplicate")
            if records:
                return records[0]
            if attempt + 1 < polls:
                time.sleep(pause)
        raise Failure("record_missing")


def one_request_left(budgets):
    """True when a request-counting budget admits exactly one more call and none is spent."""
    if budget_spent(budgets):
        return False
    for budget in budgets:
        if budget.get("unit") != "requests" or budget.get("counters") != "available":
            continue
        try:
            remaining = Decimal(budget["remaining"])
            limit, spent, held = (Decimal(budget[k]) for k in ("limit", "spent", "held"))
        except (KeyError, TypeError, InvalidOperation):
            continue
        if remaining == 1 and limit - spent - held == 1 and not budget.get("unknown_attempts"):
            return True
    return False


def budget_spent(budgets):
    """True when an available budget of the caller admits no further call."""
    for budget in budgets:
        try:
            if budget.get("counters") == "available" and Decimal(budget["remaining"]) <= 0:
                return True
        except (KeyError, TypeError, InvalidOperation):
            return True
    return False


def shared_group(access):
    """A verified group both callers hold, from one issuer and pool, to bind once for both."""
    idents = [a.get("identity") or {} for a in access.values()]
    if not all(i.get("groups_known") is True and text(i.get("provider")) and text(i.get("pool_id"))
               for i in idents):
        return None
    if len({(i["provider"], i["pool_id"]) for i in idents}) != 1:
        return None
    common = set.intersection(*(set(g for g in i.get("groups") or [] if text(g)) for i in idents))
    if not common:
        return None
    return {"group": sorted(common)[0], "provider": idents[0]["provider"], "pool_id": idents[0]["pool_id"]}


def preflight(url, access_point, model, send=https):
    """Every prerequisite of the later phases at once, each failure with its fix. No model calls."""
    checks = []

    def check(name, ok, reason="", fix=""):
        checks.append({"check": name, "ok": True} if ok else {"check": name, "ok": False, "reason": reason, "fix": fix})
        return ok

    def done(dep=None):
        failed = [c["check"] for c in checks if not c["ok"]]
        return {"evidence": "live-preflight", "model_calls": 0, "ready": not failed, "failed": failed,
                "reads": CONTROL_READS - dep.reads if dep else 0, "checks": checks}

    try:
        dep = Deployment(url, access_point, send)
        check("settings", True)
    except Failure as failure:
        check("settings", False, str(failure),
              "Set AIPLEX_URL to the deployment's https:// origin and AIPLEX_ACCESS_POINT to the access point ID")
        return done()
    check("model_setting", re.fullmatch(MODEL, model or ""), "model",
          "Set AIPLEX_LIVE_MODEL to a model ID that the access point lists")
    tokens = {}
    for name, env, user in (("caller", "AIPLEX_TOKEN", "the first test user"),
                            ("peer", "AIPLEX_PEER_TOKEN", "the second test user")):
        try:
            tokens[name] = credential(env, env + "_FILE")
            check(name + "_token", True)
        except (Failure, OSError):
            check(name + "_token", False, "credential_missing",
                  f"Write one short-lived token of {user} to a file and set {env}_FILE to its path")
    try:
        status, _, raw = send(dep.host, dep.port, "GET", "/readyz", {})
    except (OSError, http.client.HTTPException):
        check("reachable", False, "unreachable",
              "Check that this machine resolves and reaches the origin over HTTPS, with a trusted certificate")
        return done(dep)
    check("ready", status == 200, f"readyz_status_{status}",
          "Wait for the API rollout to finish; a 503 names the dependency that is not ready")
    who, access = {}, {}
    for name, token in tokens.items():
        try:
            # One read gives the identity and the grants: the model list checks only the model grant.
            access[name] = dep.get("/api/v1/iam/whoami", token)
            ident = access[name].get("identity") or {}
            require(text(ident.get("principal_id")) and text(access[name].get("tenant_id")), "identity_incomplete")
            who[name] = {"principal_id": ident["principal_id"], "tenant_id": access[name]["tenant_id"],
                         "groups_known": ident.get("groups_known") is True}
            check(name + "_signed_in", True)
        except Failure as failure:
            check(name + "_signed_in", False, str(failure),
                  "Fetch a fresh token; its issuer and audience must be the ones the deployment trusts")
    if len(who) == 2:
        a, b = who["caller"], who["peer"]
        check("distinct_callers", a["principal_id"] != b["principal_id"], "callers_not_distinct",
              "The two token files must belong to two different users")
        check("one_tenant", a["tenant_id"] == b["tenant_id"], "callers_not_one_tenant",
              "Use two users of the same tenant")
    for name in who:
        check(name + "_membership", who[name]["groups_known"], "membership_unverified",
              "Put the user in a source-qualified group that the identity provider asserts in the token")
    # One group binding and one group budget cover every member; per-user grants are the fallback.
    group = shared_group(access) if len(who) == 2 else None
    surface = f"llm:surface:<surface>:* (the surface is in: aiplex access-points get {dep.access_point})"
    for name, me in who.items():
        pid = me["principal_id"]
        if group:
            grant = (f"As the operator, bind the group once: aiplex iam role-bindings apply -f with id: live-acceptance,"
                     f" group: {group['group']}, role: viewer, provider: {group['provider']},"
                     f" pool_id: {group['pool_id']}, scopes: llm:model:{model} and {surface}")
        else:
            grant = f"As the operator: aiplex agents user-scopes set {pid} --scopes llm:model:{model},{surface}"
        try:
            listed = [m.get("id") for m in dep.get(f"/ap/{dep.access_point}/v1/models", tokens[name]).get("data") or []
                      if isinstance(m, dict)]
            check(name + "_model_listed", model in listed, "model_not_listed", grant)
        except Failure as failure:
            check(name + "_model_listed", False, str(failure),
                  f"Check the access point with: aiplex access-points get {dep.access_point}")
        # A call also needs the grant of the surface that serves the model; this sees that
        # one is held, not that it is that surface.
        roles, scopes = access[name].get("roles") or [], access[name].get("scopes") or []
        check(name + "_surface_grant", "admin" in roles or "deployer" in roles
              or any(isinstance(g, str) and g.startswith("llm:surface:") for g in scopes),
              "surface_grant_missing", grant)
    if len(who) == 2:
        members = (f"--group {group['group']}" if group else
                   " ".join("--user " + who[n]["principal_id"] for n in ("caller", "peer")))
        for name, me in who.items():
            try:
                budgets = dep.budgets(tokens[name])
            except Failure as failure:
                check(name + "_budget", False, str(failure), "Check the user can read their own budgets")
                continue
            if budget_spent(budgets):
                check(name + "_budget", False, "budget_spent",
                      "A budget of this user is spent: wait for its next window, or remove the user from it")
            else:
                check(name + "_budget", one_request_left(budgets), "budget_not_one_request",
                      "As the operator: aiplex budgets create live-acceptance --unit requests --amount 1"
                      f" --window day --partition per_principal {members}")
    return done(dep)


def identity(dep, caller, peer):
    a, b = dep.whoami(caller), dep.whoami(peer)
    require(a["principal_id"] != b["principal_id"], "callers_not_distinct")
    require(a["tenant_id"] == b["tenant_id"], "callers_not_one_tenant")
    require(a["groups_known"] and b["groups_known"], "membership_unverified")
    for headers in FORGED:
        try:
            require(dep.whoami(peer, headers) == b, "forged_claim_changed_identity")
        except Failure as failure:
            # Refusing a forged claim fails closed; only a changed identity fails the phase.
            require(str(failure) in ("read_status_400", "read_status_401", "read_status_403"), str(failure))
    return {"evidence": "live-identity", "model_calls": 0, "reads": CONTROL_READS - dep.reads,
            "principals": [fingerprint(a["principal_id"]), fingerprint(b["principal_id"])],
            "passed": ["verified identities", "one tenant", "verified membership",
                       f"{len(FORGED)} forged claims ignored or refused"]}


def settled(record, who, dep):
    usage, cost = record.get("usage") or {}, record.get("cost") or {}
    require(record.get("principal_id") == who["principal_id"]
            and record.get("tenant_id") == who["tenant_id"], "record_wrong_caller")
    require(record.get("access_point_id") == dep.access_point, "record_wrong_access_point")
    require(record.get("status") == "ok" and record.get("not_sent") is not True, "record_not_ok")
    for meter in ("input_tokens", "output_tokens"):
        # Unknown is never zero: a missing count fails this check instead of passing as 0.
        require(type(usage.get(meter)) is int and usage[meter] > 0, "usage_unknown_" + meter)
    require(cost.get("basis") == "settled" and re.fullmatch(r"[A-Z]{3}", cost.get("currency") or "")
            and re.fullmatch(r"[0-9]{1,30}", cost.get("amount") or "")
            and type(cost.get("scale")) is int, "cost_not_settled")
    require(text(record.get("model_version")) and text(record.get("quota_attempt_id")), "record_unattributed")
    return {"record_id": record.get("id"), "quota_attempt_id": record["quota_attempt_id"],
            "model_version": record["model_version"], "input_tokens": usage["input_tokens"],
            "output_tokens": usage["output_tokens"],
            "cost": {"currency": cost["currency"], "scale": cost["scale"], "amount": cost["amount"]}}


def refused(record, who):
    require(record.get("principal_id") == who["principal_id"], "record_wrong_caller")
    require(record.get("status") == "denied", "refusal_not_recorded")
    # An admission refusal leaves no attempt and no provider status. Not every
    # refusal path marks not_sent, so the absence of an attempt is the evidence.
    require(record.get("not_sent") is True or record.get("error_class") == "quota_budget_exhausted",
            "refusal_not_recorded")
    require(not record.get("provider_status") and not record.get("quota_attempt_id")
            and not any(a.get("upstream_status") for a in record.get("attempts") or []), "refusal_dispatched")
    return {"record_id": record.get("id")}


def priced(dep, caller, peer, model, evidence, approved):
    """Two settled calls, then a refusal before dispatch. At most two reach the provider."""
    require(approved == MODEL_CALLS, "model_calls_not_approved")
    require(re.fullmatch(MODEL, model or ""), "model")
    callers = {"caller": (caller, dep.whoami(caller)), "peer": (peer, dep.whoami(peer))}
    for token, _ in callers.values():
        # A deployment that cannot bound the spend is not tested.
        require(one_request_left(dep.budgets(token)), "budget_not_one_request")
    run = {"version": 1, "access_point": dep.access_point, "model": model,
           "callers": {k: who for k, (_, who) in callers.items()}, "calls": []}
    try:
        for name, expect in (("caller", 200), ("peer", 200), ("caller", 429)):
            token, who = callers[name]
            call = {"caller": name, "client_request_id": "aiplex-live-" + uuid.uuid4().hex}
            call.update(dep.model_call(token, model, call["client_request_id"]))
            run["calls"].append(call)
            require(call["outcome"] == "answered", "model_call_outcome_unknown")
            require(call["http_status"] == expect, f"model_call_status_{call['http_status']}")
            record = dep.record(token, call["request_id"])
            if expect == 429:
                # The ledger record proves no dispatch. Not every refusal path sends the header.
                require(call["error_code"] == "QUOTA_BUDGET_EXHAUSTED" and call["attempts"] in ("", "0"),
                        "refusal_not_local")
                call.update(refused(record, who))
            else:
                call.update(settled(record, who, dep))
    finally:
        write(evidence, run)
    return {"evidence": "live-priced", "model_calls": dep.model_calls, "provider_calls_max": 2,
            "reads": CONTROL_READS - dep.reads, "evidence_file": str(evidence),
            "passed": ["two settled calls", "refusal before dispatch"]}


def standing(dep, run, tokens):
    """What a restart must keep: balances and the records of this run."""
    budgets = {}
    for name, token in tokens.items():
        budgets[name] = sorted(
            [{k: b.get(k) for k in ("id", "window_id", "counters", "limit", "spent", "held",
                                    "remaining", "unknown_attempts")} for b in dep.budgets(token)],
            key=lambda b: str(b["id"]))
    records = []
    for call in run["calls"]:
        require(text(call.get("record_id")), "run_incomplete")
        record = dep.get("/api/v1/usage/records/" + quote(call["record_id"], safe=""), tokens[call["caller"]])
        records.append({k: record.get(k) for k in ("id", "request_id", "quota_attempt_id", "status",
                                                    "not_sent", "usage", "cost", "budget_ids")})
    return {"budgets": budgets, "records": records}


def snapshot(dep, tokens, evidence):
    run = read(evidence)
    run["before_restart"] = standing(dep, run, tokens)
    write(evidence, run)
    return {"evidence": "live-snapshot", "model_calls": 0, "reads": CONTROL_READS - dep.reads,
            "passed": ["standing recorded"]}


def recheck(dep, tokens, evidence):
    run = read(evidence)
    require("before_restart" in run, "snapshot_missing")
    after = standing(dep, run, tokens)
    require(after["records"] == run["before_restart"]["records"], "records_changed_across_restart")
    require(after["budgets"] == run["before_restart"]["budgets"], "balances_changed_across_restart")
    run["after_restart"] = after
    write(evidence, run)
    return {"evidence": "live-recheck", "model_calls": 0, "reads": CONTROL_READS - dep.reads,
            "passed": ["records kept", "balances kept"]}


def direct(host, family, blocked_statuses, timeout=5.0):
    """How a direct connection from this machine to a governed host ends."""
    try:
        addresses = socket.getaddrinfo(host, 443, family, socket.SOCK_STREAM)
    except socket.gaierror:
        return "blocked_dns"
    if not addresses:
        return "no_address"
    try:
        sock = socket.create_connection(addresses[0][4][:2], timeout=timeout)
    except OSError:
        return "blocked_connect"
    try:
        with ssl.create_default_context().wrap_socket(sock, server_hostname=host) as tls:
            tls.settimeout(timeout)
            tls.sendall(f"HEAD / HTTP/1.1\r\nHost: {host}\r\nConnection: close\r\n\r\n".encode())
            line = tls.recv(64).split(b"\r\n", 1)[0].split()
    except (OSError, ssl.SSLError):
        return "blocked_tls"
    finally:
        sock.close()
    status = int(line[1]) if len(line) > 1 and line[1].isdigit() else 0
    return "blocked_proxy" if status in blocked_statuses else "open"


def coverage(dep, caller, request_id, hosts, blocked_statuses, backend=None, probe=direct):
    """Run on a managed workstation: no direct path, and a real turn was managed."""
    paths = {}
    for host in hosts:
        for family, name in ((socket.AF_INET, "ipv4"), (socket.AF_INET6, "ipv6")):
            paths[f"{host}/{name}"] = probe(host, family, blocked_statuses)
    open_paths = sorted(k for k, v in paths.items() if v == "open")
    # Host names are not secret; the operator needs them to close the path.
    require(not open_paths, "direct_path_open " + ",".join(open_paths))
    require(any(v != "no_address" for v in paths.values()), "no_host_resolved")
    passed = [f"{len(paths)} direct paths closed"]
    if backend:
        # An invalid backend address fails here, never as a closed path.
        internal = Deployment(backend, dep.access_point, dep.send, 1)
        try:
            internal.whoami(caller)
            reachable = True
        except (Failure, OSError, http.client.HTTPException):
            reachable = False
        require(not reachable, "backend_reachable")
        passed.append("backend not reachable with a caller token")
    who = dep.whoami(caller)
    record = dep.record(caller, request_id)
    require(record.get("principal_id") == who["principal_id"]
            and record.get("access_point_id") == dep.access_point, "managed_request_unverified")
    require(record.get("status") == "ok" and record.get("not_sent") is not True, "managed_request_unverified")
    passed.append("managed request verified")
    return {"evidence": "live-coverage", "model_calls": 0, "paths": paths,
            "managed_request": "verified", "process_identity": "unverified", "passed": passed}


def reconcile(dep, tokens, evidence, provider):
    """Export this run's settlements and compare them with normalized provider evidence."""
    run = read(evidence)
    quota = evidence.with_suffix(".quota.jsonl")
    lines = []
    for call in run["calls"]:
        if call.get("http_status") != 200:
            continue
        record = dep.get("/api/v1/usage/records/" + quote(call["record_id"], safe=""), tokens[call["caller"]])
        fact = settled(record, run["callers"][call["caller"]], dep)
        lines.append(json.dumps({
            "tenant_id": record["tenant_id"], "attempt_id": fact["quota_attempt_id"],
            "model_version": fact["model_version"],
            "counters": {"input_tokens": fact["input_tokens"], "output_tokens": fact["output_tokens"]},
            "money": {fact["cost"]["currency"]: {"scale": fact["cost"]["scale"],
                                                 "amount": int(fact["cost"]["amount"])}},
            "evidence_ref": fact["record_id"]}, sort_keys=True))
    require(lines, "nothing_settled")
    quota.write_text("\n".join(lines) + "\n")
    quota.chmod(0o600)
    report = compare_billing.compare(compare_billing.load(quota), compare_billing.load(provider))
    require(report["matched"], "billing_differs")
    return {"evidence": "live-reconcile", "model_calls": 0, "attempts": len(lines),
            "quota_file": str(quota), "report": report, "passed": ["provider evidence matches"]}


def read(evidence):
    try:
        run = json.loads(Path(evidence).read_text())
    except (OSError, ValueError) as exc:
        raise Failure("evidence_unreadable") from exc
    require(isinstance(run, dict) and run.get("version") == 1 and isinstance(run.get("calls"), list),
            "evidence_unreadable")
    return run


def write(evidence, run):
    path = Path(evidence)
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as stream:
        json.dump(run, stream, indent=2, sort_keys=True)
        stream.write("\n")


def run(args, send=https):
    """Run one phase named by args.phase. Credentials come from the environment."""
    if args.phase == "preflight":
        return preflight(os.getenv("AIPLEX_URL", ""), os.getenv("AIPLEX_ACCESS_POINT", ""),
                         os.getenv("AIPLEX_LIVE_MODEL", ""), send)
    dep = Deployment(os.getenv("AIPLEX_URL", ""), os.getenv("AIPLEX_ACCESS_POINT", ""), send)
    if args.phase == "coverage":
        require(args.request_id, "request_id_missing")
        return coverage(dep, credential("AIPLEX_TOKEN", "AIPLEX_TOKEN_FILE"), args.request_id,
                        tuple(args.host or GOVERNED_HOSTS), frozenset(args.blocked_status or ()),
                        os.getenv("AIPLEX_LIVE_BACKEND_URL"))
    caller, peer = credential("AIPLEX_TOKEN", "AIPLEX_TOKEN_FILE"), credential("AIPLEX_PEER_TOKEN", "AIPLEX_PEER_TOKEN_FILE")
    tokens = {"caller": caller, "peer": peer}
    if args.phase == "identity":
        return identity(dep, caller, peer)
    require(args.evidence, "evidence_path_missing")
    if args.phase == "priced":
        return priced(dep, caller, peer, os.getenv("AIPLEX_LIVE_MODEL", ""), args.evidence,
                      args.approve_model_calls)
    if args.phase == "snapshot":
        return snapshot(dep, tokens, args.evidence)
    if args.phase == "recheck":
        return recheck(dep, tokens, args.evidence)
    require(args.provider, "provider_evidence_missing")
    return reconcile(dep, tokens, args.evidence, args.provider)
