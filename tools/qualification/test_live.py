import json
import os
from pathlib import Path
import socket
import stat
import tempfile
import unittest
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

import live
import enterprise

TOKENS = {"Bearer alice-token": "alice", "Bearer bob-token": "bob"}


class Staging:
    """A deployment double: one request budget per caller, a ledger and a provider count."""

    def __init__(self):
        self.calls, self.provider_calls, self.records = [], 0, {}
        self.left = {"alice": 1, "bob": 1}
        self.groups_known, self.honour_forged, self.timeout_first = True, False, False
        self.output_tokens, self.refusal_code, self.peer = 2, "QUOTA_BUDGET_EXHAUSTED", "bob"
        self.refusal_attempts, self.refused_upstream, self.refuse_forged = "", 0, 0
        self.listed, self.ready = {"alice": ["model"], "bob": ["model"]}, 200
        self.groups = {"alice": ["eng", "sre"], "bob": ["eng"]}
        self.scopes = {"alice": ["llm:model:model", "llm:surface:s:*"], "bob": ["llm:model:model", "llm:surface:s:*"]}

    def __call__(self, host, port, method, path, headers, body=None, timeout=10):
        self.calls.append((method, path, dict(headers)))
        if path == "/readyz":
            return self.ready, {}, b"{}"
        who = TOKENS.get(headers.get("Authorization", ""))
        if who is None:
            return 401, {}, b"{}"
        if who == "bob":
            who = self.peer
        url = urlsplit(path)
        if url.path == "/api/v1/iam/whoami":
            if self.refuse_forged and "X-Tenant-Id" in headers:
                return self.refuse_forged, {}, b"{}"
            tenant = headers.get("X-Tenant-Id", "acme") if self.honour_forged else "acme"
            return self.ok({"tenant_id": tenant, "roles": [], "scopes": self.scopes[who],
                            "identity": {"principal_id": who + "@example.com", "groups_known": self.groups_known,
                                         "groups": self.groups[who], "provider": "https://idp.example.test",
                                         "pool_id": "workforce"}})
        if url.path == "/api/v1/me/budgets":
            spent = 1 - self.left[who]
            return self.ok({"budgets": [{"id": "seat", "unit": "requests", "counters": "available",
                                         "window_id": "w1", "limit": "1", "spent": str(spent),
                                         "held": "0", "remaining": str(self.left[who])}]})
        if method == "POST":
            if self.timeout_first:
                raise TimeoutError
            rid = f"req-{len(self.records) + 1}"
            if self.left[who] < 1:
                self.records[rid] = {"id": "rec-" + rid, "request_id": rid, "principal_id": who + "@example.com",
                                     "tenant_id": "acme", "status": "denied", "error_class": "quota_budget_exhausted",
                                     "attempts": [{"upstream_status": self.refused_upstream}]}
                return 429, {"x-aiplex-request-id": rid, "x-aiplex-error-code": self.refusal_code,
                             "x-aiplex-attempts": self.refusal_attempts}, b"{}"
            self.left[who] -= 1
            self.provider_calls += 1
            self.records[rid] = {
                "id": "rec-" + rid, "request_id": rid, "principal_id": who + "@example.com",
                "tenant_id": "acme", "access_point_id": "eng", "status": "ok",
                "model_version": "model-001", "quota_attempt_id": "qa-" + rid,
                "usage": {"input_tokens": 3, "output_tokens": self.output_tokens},
                "cost": {"basis": "settled", "currency": "USD", "amount": "11", "scale": 6}}
            return 200, {"x-aiplex-request-id": rid}, b"{}"
        if url.path == "/ap/eng/v1/models":
            return self.ok({"data": [{"id": m} for m in self.listed[who]]})
        if url.path == "/api/v1/usage/records":
            rid = parse_qs(url.query)["request_id"][0]
            mine = [r for r in self.records.values()
                    if r["request_id"] == rid and r["principal_id"].startswith(who)]
            return self.ok({"records": mine})
        if url.path.startswith("/api/v1/usage/records/"):
            record = self.records.get(url.path.rsplit("/", 1)[1][len("rec-"):])
            return self.ok(record) if record else (404, {}, b"{}")
        return 404, {}, b"{}"

    @staticmethod
    def ok(body):
        return 200, {}, json.dumps(body).encode()


def args(**kwargs):
    defaults = dict(phase=None, evidence=None, approve_model_calls=None, provider=None,
                    request_id=None, host=None, blocked_status=None)
    defaults.update(kwargs)
    return type("Args", (), defaults)


ENV = {"AIPLEX_URL": "https://staging.example.test", "AIPLEX_ACCESS_POINT": "eng",
       "AIPLEX_TOKEN": "alice-token", "AIPLEX_PEER_TOKEN": "bob-token", "AIPLEX_LIVE_MODEL": "model"}


@patch.dict(os.environ, ENV, clear=True)
@patch("time.sleep", lambda _: None)
class LiveTests(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.evidence = self.dir / "run.json"
        self.staging = Staging()

    def phase(self, name, **kwargs):
        return live.run(args(phase=name, **kwargs), self.staging)

    def priced(self):
        return self.phase("priced", evidence=self.evidence, approve_model_calls=3)

    def test_identity_reads_only_and_ignores_forged_claims(self):
        result = self.phase("identity")
        self.assertEqual(result["model_calls"], 0)
        self.assertEqual({c[0] for c in self.staging.calls}, {"GET"})
        self.assertNotIn("alice@example.com", json.dumps(result))
        self.staging.honour_forged = True
        with self.assertRaisesRegex(live.Failure, "forged_claim_changed_identity"):
            self.phase("identity")
        self.staging.honour_forged, self.staging.refuse_forged = False, 403
        self.assertIn("4 forged claims ignored or refused", self.phase("identity")["passed"])
        self.staging.refuse_forged = 500
        with self.assertRaisesRegex(live.Failure, "read_status_500"):
            self.phase("identity")

    def test_identity_needs_two_verified_callers(self):
        self.staging.groups_known = None
        with self.assertRaisesRegex(live.Failure, "membership_unverified"):
            self.phase("identity")
        self.staging.groups_known, self.staging.peer = True, "alice"
        with self.assertRaisesRegex(live.Failure, "callers_not_distinct"):
            self.phase("identity")

    def test_priced_settles_two_calls_then_refuses_before_dispatch(self):
        result = self.priced()
        self.assertEqual((result["model_calls"], self.staging.provider_calls), (3, 2))
        run = json.loads(self.evidence.read_text())
        self.assertEqual([c["http_status"] for c in run["calls"]], [200, 200, 429])
        self.assertEqual(run["calls"][0]["cost"], {"currency": "USD", "scale": 6, "amount": "11"})
        self.assertEqual(stat.S_IMODE(self.evidence.stat().st_mode), 0o600)
        for secret in ("alice-token", "bob-token", live.PROMPT):
            self.assertNotIn(secret, self.evidence.read_text())
        posts = [c for c in self.staging.calls if c[0] == "POST"]
        self.assertEqual(len({c[2]["X-Client-Request-Id"] for c in posts}), 3)

    def test_priced_sends_nothing_unless_approved_and_bounded(self):
        for approved in (None, 2, 4):
            with self.subTest(approved=approved), self.assertRaisesRegex(live.Failure, "not_approved"):
                self.phase("priced", evidence=self.evidence, approve_model_calls=approved)
        self.staging.left["bob"] = 2
        with self.assertRaisesRegex(live.Failure, "budget_not_one_request"):
            self.priced()
        spent = {"unit": "cost", "counters": "available", "remaining": "0"}
        one = {"unit": "requests", "counters": "available", "limit": "1", "spent": "0", "held": "0",
               "remaining": "1"}
        self.assertTrue(live.one_request_left([one]))
        self.assertFalse(live.one_request_left([one, spent]))
        self.assertFalse([c for c in self.staging.calls if c[0] == "POST"])

    def test_lost_answer_stops_without_resending(self):
        self.staging.timeout_first = True
        with self.assertRaisesRegex(live.Failure, "model_call_outcome_unknown"):
            self.priced()
        self.assertEqual(len([c for c in self.staging.calls if c[0] == "POST"]), 1)
        self.assertEqual(json.loads(self.evidence.read_text())["calls"][0]["outcome"], "unknown")

    def test_unknown_usage_or_a_foreign_refusal_fails(self):
        self.staging.output_tokens = None
        with self.assertRaisesRegex(live.Failure, "usage_unknown_output_tokens"):
            self.priced()
        self.staging = Staging()
        self.staging.refusal_code = "RATE_LIMITED"
        with self.assertRaisesRegex(live.Failure, "refusal_not_local"):
            self.priced()
        self.staging = Staging()
        self.staging.refusal_attempts = "1"
        with self.assertRaisesRegex(live.Failure, "refusal_not_local"):
            self.priced()
        self.staging = Staging()
        self.staging.refused_upstream = 200
        with self.assertRaisesRegex(live.Failure, "refusal_dispatched"):
            self.priced()

    def test_restart_must_keep_records_and_balances(self):
        self.priced()
        self.assertEqual(self.phase("snapshot", evidence=self.evidence)["model_calls"], 0)
        self.assertIn("records kept", self.phase("recheck", evidence=self.evidence)["passed"])
        self.staging.left["bob"] = 1
        with self.assertRaisesRegex(live.Failure, "balances_changed_across_restart"):
            self.phase("recheck", evidence=self.evidence)
        with self.assertRaisesRegex(live.Failure, "snapshot_missing"):
            live.recheck(live.Deployment(ENV["AIPLEX_URL"], "eng", self.staging),
                         {}, self.write({"version": 1, "calls": []}))

    def test_reconcile_is_exact(self):
        self.priced()
        provider = self.dir / "provider.jsonl"
        lines = [json.dumps({"tenant_id": "acme", "attempt_id": f"qa-req-{n}", "model_version": "model-001",
                             "counters": {"input_tokens": 3, "output_tokens": 2},
                             "money": {"USD": {"scale": 6, "amount": 11}}}) for n in (1, 2)]
        provider.write_text("\n".join(lines) + "\n")
        result = self.phase("reconcile", evidence=self.evidence, provider=provider)
        self.assertEqual((result["attempts"], result["report"]["matched"]), (2, True))
        provider.write_text(lines[0] + "\n" + lines[1].replace('"amount": 11', '"amount": 12') + "\n")
        with self.assertRaisesRegex(live.Failure, "billing_differs"):
            self.phase("reconcile", evidence=self.evidence, provider=provider)

    def test_coverage_fails_on_any_open_direct_path(self):
        self.priced()
        dep = live.Deployment(ENV["AIPLEX_URL"], "eng", self.staging)
        closed = lambda host, family, statuses: "blocked_connect"
        result = live.coverage(dep, "alice-token", "req-1", ("h",), frozenset(), probe=closed)
        self.assertEqual((result["managed_request"], result["process_identity"]), ("verified", "unverified"))
        for opened in ("h/ipv4", "h/ipv6"):
            probe = lambda host, family, statuses, o=opened: (
                "open" if f"{host}/{'ipv4' if family == socket.AF_INET else 'ipv6'}" == o else "blocked_dns")
            with self.subTest(opened=opened), self.assertRaisesRegex(live.Failure, "direct_path_open"):
                live.coverage(dep, "alice-token", "req-1", ("h",), frozenset(), probe=probe)
        with self.assertRaisesRegex(live.Failure, "backend_reachable"):
            live.coverage(dep, "alice-token", "req-1", ("h",), frozenset(),
                          backend="https://internal.example.test", probe=closed)
        with self.assertRaisesRegex(live.Failure, "managed_request_unverified"):
            live.coverage(dep, "alice-token", "req-3", ("h",), frozenset(), probe=closed)

    def test_direct_probe_classifies_failures(self):
        with patch("socket.getaddrinfo", side_effect=socket.gaierror):
            self.assertEqual(live.direct("h", socket.AF_INET, frozenset()), "blocked_dns")
        with patch("socket.getaddrinfo", return_value=[(0, 0, 0, "", ("192.0.2.1", 443))]), \
                patch("socket.create_connection", side_effect=OSError):
            self.assertEqual(live.direct("h", socket.AF_INET, frozenset()), "blocked_connect")

    def test_deployment_refuses_plain_http_and_caps_reads(self):
        for url in ("http://staging.example.test", "https://u@staging.example.test", "https://h/path"):
            with self.subTest(url=url), self.assertRaisesRegex(live.Failure, "origin"):
                live.Deployment(url, "eng", self.staging)
        dep = live.Deployment(ENV["AIPLEX_URL"], "eng", self.staging, reads=1)
        dep.whoami("alice-token")
        with self.assertRaisesRegex(live.Failure, "control_read_cap"):
            dep.whoami("alice-token")

    def test_preflight_passes_with_reads_only(self):
        result = self.phase("preflight")
        self.assertTrue(result["ready"], result["failed"])
        self.assertEqual((result["model_calls"], result["failed"]), (0, []))
        self.assertEqual({c[0] for c in self.staging.calls}, {"GET"})
        # One live acceptance run spends these budgets: preflight leaves them as they were.
        self.assertEqual(self.staging.left, {"alice": 1, "bob": 1})

    def test_preflight_reports_every_gap_with_its_fix(self):
        self.staging.groups_known, self.staging.left["alice"] = None, 0
        self.staging.listed["bob"], self.staging.scopes["bob"] = ["other"], ["llm:model:model"]
        result = self.phase("preflight")
        self.assertFalse(result["ready"])
        self.assertEqual(sorted(result["failed"]), ["caller_budget", "caller_membership",
                                                    "peer_membership", "peer_model_listed",
                                                    "peer_surface_grant"])
        fixes = {c["check"]: c["fix"] for c in result["checks"] if not c["ok"]}
        # Unverified membership: no group to bind, so the fix is per user.
        self.assertIn("user-scopes set bob@example.com --scopes llm:model:model,", fixes["peer_model_listed"])
        self.assertIn("next window", fixes["caller_budget"])
        self.staging.left["alice"], self.staging.groups_known = 2, True
        checks = {c["check"]: c for c in self.phase("preflight")["checks"]}
        # Verified membership in a shared group: one binding and one budget for both.
        self.assertIn("--group eng", checks["caller_budget"]["fix"])
        self.assertIn("group: eng, role: viewer, provider: https://idp.example.test, pool_id: workforce",
                      checks["peer_model_listed"]["fix"])
        self.staging.groups["bob"] = ["ops"]
        fix = {c["check"]: c for c in self.phase("preflight")["checks"]}["caller_budget"]["fix"]
        self.assertIn("--user alice@example.com --user bob@example.com", fix)
        for secret in ("alice-token", "bob-token"):
            self.assertNotIn(secret, json.dumps(result))
        self.assertNotIn("POST", {c[0] for c in self.staging.calls})

    def test_preflight_names_missing_settings_and_an_unreachable_origin(self):
        with patch.dict(os.environ, {"AIPLEX_URL": "http://staging.example.test"}):
            self.assertEqual(self.phase("preflight")["failed"], ["settings"])
        def unreachable(*_):
            raise ConnectionRefusedError
        with patch.dict(os.environ, {"AIPLEX_PEER_TOKEN": "", "AIPLEX_LIVE_MODEL": ""}):
            result = live.run(args(phase="preflight"), unreachable)
        self.assertEqual(result["failed"], ["model_setting", "peer_token", "reachable"])
        self.staging.ready = 503
        self.assertIn("ready", self.phase("preflight")["failed"])

    def test_preflight_prints_the_report_before_failing(self):
        self.staging.listed["alice"] = []
        run = live.run
        with patch("sys.argv", ["enterprise", "--live", "--phase", "preflight"]), \
                patch("live.run", lambda a: run(a, self.staging)), patch("builtins.print") as printed, \
                self.assertRaisesRegex(SystemExit, "Live preflight failed: caller_model_listed"):
            enterprise.main()
        self.assertIn('"fix"', printed.call_args[0][0])

    def test_phase_options_need_live_and_plan_lists_phases(self):
        with patch("sys.argv", ["enterprise", "--phase", "identity"]), patch("sys.stderr"), \
                self.assertRaises(SystemExit):
            enterprise.main()
        with patch("sys.argv", ["enterprise", "--plan"]):
            self.assertEqual(enterprise.main()["live"][1:], list(live.PHASES))

    def write(self, run):
        path = self.dir / "other.json"
        path.write_text(json.dumps(run))
        return path
