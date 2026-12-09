"""Regression tests for Wave 4 P0/P1 bug fixes and Go/OpenAPI wire parity."""

from __future__ import annotations

import asyncio
import math
import unittest

import httpx

from aiplex import (
    AccessPointCallerView,
    AiplexError,
    AsyncClient,
    BudgetStatus,
    CapabilityList,
    Client,
    ConnectConfig,
    Cost,
    DashboardStats,
    Delegation,
    ExecutionRun,
    HEADER_CLIENT_REQUEST_ID,
    HEADER_TAGS,
    Identity,
    OverviewAccessPointDetail,
    OverviewAccessPointPage,
    OverviewAccessPointSummary,
    OverviewSubjectDetail,
    ResourcePage,
    RunsHealth,
    RunsPage,
    SkillInvocation,
    ToolConnection,
    TrustSummary,
    UsageCounters,
    UsageFilter,
    UsagePlane,
    UsageSummary,
    UsageSummaryGroup,
    Whoami,
    format_tags,
    new_client_request_uuid,
    plain_error_text,
    redact_sensitive_map,
    redact_sensitive_text,
    redact_sensitive_value,
    validate_client_request_id,
    validate_tenant_id,
)


def _mock_sync_client(
    handler,
    *,
    base_url: str = "https://aiplex.invalid",
    token: str = "secret-tok-xyz",
    timeout: float | None = 30.0,
) -> Client:
    transport = httpx.MockTransport(handler)
    raw = httpx.Client(transport=transport, follow_redirects=False)
    return Client(base_url, token, timeout=timeout, http_client=raw)


class TestWave4SecurityAndValidationFixes(unittest.TestCase):
    def test_sync_and_async_owned_clients_disable_redirects_and_refuse_3xx(self) -> None:
        with Client("  https://aiplex.invalid/  ", "secret-token-abc") as client:
            self.assertFalse(client._client.follow_redirects)

            redirect_hits: list[str] = []

            def redirect_handler(request: httpx.Request) -> httpx.Response:
                redirect_hits.append(str(request.url))
                return httpx.Response(
                    302,
                    headers={"Location": "https://evil.example/steal"},
                    content=b"redirecting",
                )

            client._client = httpx.Client(
                transport=httpx.MockTransport(redirect_handler),
                follow_redirects=False,
                event_hooks={"response": client._client.event_hooks["response"]},
            )
            with self.assertRaises(AiplexError) as caught:
                client.whoami()
            self.assertEqual(caught.exception.code, "redirect_refused")
            self.assertEqual(caught.exception.status_code, 302)
            self.assertEqual(len(redirect_hits), 1)
            self.assertNotIn("/steal", str(caught.exception))
            self.assertNotIn("secret-token-abc", str(caught.exception))

        async def run_async() -> None:
            async with AsyncClient("  https://aiplex.invalid/ ", "secret-token-abc") as ac:
                self.assertFalse(ac._client.follow_redirects)
                seen: list[str] = []

                def async_redirect(request: httpx.Request) -> httpx.Response:
                    seen.append(str(request.url))
                    return httpx.Response(
                        307,
                        headers={"Location": "https://attacker.invalid/callback"},
                    )

                ac._client = httpx.AsyncClient(
                    transport=httpx.MockTransport(async_redirect),
                    follow_redirects=False,
                    event_hooks={"response": ac._client.event_hooks["response"]},
                )
                with self.assertRaises(AiplexError) as ac_err:
                    await ac.whoami()
                self.assertEqual(ac_err.exception.code, "redirect_refused")
                self.assertEqual(ac_err.exception.status_code, 307)
                self.assertEqual(len(seen), 1)

        asyncio.run(run_async())

    def test_caller_supplied_http_client_policy_is_preserved(self) -> None:
        with httpx.Client(follow_redirects=True) as custom:
            client = Client("https://aiplex.invalid", "tok", http_client=custom)
            self.assertTrue(client._client.follow_redirects)

    def test_path_segment_quoting_and_whitespace_hygiene(self) -> None:
        recorded: list[str] = []

        def ok_handler(request: httpx.Request) -> httpx.Response:
            recorded.append(request.url.raw_path.decode("ascii"))
            return httpx.Response(200, json={"id": "x", "revision": 1, "spec": {"id": "x", "display_name": "X"}})

        with _mock_sync_client(ok_handler) as client:
            client.get_budget("team?beta#1")
            self.assertEqual(recorded[-1], "/api/v1/budgets/team%3Fbeta%231")

            client.get_overview_subject("user", "alice?x=1&y=2")
            self.assertEqual(recorded[-1], "/api/v1/overview/subjects/user/alice%3Fx%3D1%26y%3D2")

            for bad in ("", "   ", " leading", "trailing ", "team/alpha", ".", "..", "%2e%2e", "%2e", "a\nb", "a\x00b", "x" * 513):
                with self.subTest(bad=bad), self.assertRaises(ValueError):
                    client.get_budget(bad)

            for bad_tenant in ("", " bad", "UpperCase", "__system", "bad/slash"):
                with self.subTest(bad_tenant=bad_tenant), self.assertRaises(ValueError):
                    validate_tenant_id(bad_tenant)

            self.assertEqual(validate_tenant_id("acme.team-1_a"), "acme.team-1_a")

            with self.assertRaises(ValueError):
                client.delete_budget_adjustment("b", "adj?probe", 1)
            with self.assertRaises(ValueError):
                client.delete_budget_adjustment("b", "prefix/a/b", 1)

    def test_timeout_validation_allows_none_and_rejects_non_finite_or_non_positive(self) -> None:
        with Client("https://aiplex.invalid", "tok", timeout=None) as client:
            self.assertIsNone(client._timeout)
        for bad in (float("nan"), float("inf"), float("-inf"), 0, 0.0, -1.0, True):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                Client("https://aiplex.invalid", "tok", timeout=bad)  # type: ignore[arg-type]

    def test_math_isfinite_guards_requests_responses_and_models(self) -> None:
        def non_finite_resp(_: httpx.Request) -> httpx.Response:
            return httpx.Response(200, content=b'{"requests": 1, "total_tokens": NaN}')

        with _mock_sync_client(non_finite_resp) as client:
            with self.assertRaises(AiplexError) as err:
                client.whoami()
            self.assertEqual(err.exception.code, "decode_error")

        with _mock_sync_client(lambda _: httpx.Response(200, json={})) as client:
            for bad in (float("nan"), float("inf"), float("-inf")):
                with self.subTest(bad=bad), self.assertRaises(ValueError):
                    client.add_usage_feedback("rec-1", bad)
                with self.subTest(bad=bad), self.assertRaises(ValueError):
                    client.preview_budget({"subject": {"principal": "u"}, "weight": bad})
                with self.subTest(bad=bad), self.assertRaises(AiplexError):
                    TrustSummary.from_wire({"tier": "verified", "trust_score": bad})
                with self.subTest(bad=bad), self.assertRaises(AiplexError):
                    Cost.from_wire({"currency": "USD", "amount": str(bad) if math.isinf(bad) else "NaN", "exact": True})

    def test_null_arrays_become_empty_lists_while_unknown_scalars_stay_none(self) -> None:
        rp = ResourcePage.from_wire({"kind": "budgets", "records": None, "next_cursor": None}, lambda x: x)
        self.assertEqual(rp.records, [])
        self.assertIsNone(rp.next_cursor)

        cv = AccessPointCallerView.from_wire({"id": "ap", "endpoints": None, "models": None})
        self.assertEqual(cv.endpoints, [])

        with self.assertRaises(AiplexError):
            CapabilityList.from_wire({"capabilities": None})

        ug = UsageSummaryGroup.from_wire(
            {
                "key": {"model": "gpt-4o"},
                "counters": {"requests": 5},
                "cost": None,
                "cache_hit_ratio": None,
                "uncached_input_tokens": None,
            }
        )
        self.assertEqual(ug.cost, [])
        self.assertIsNone(ug.cache_hit_ratio)
        self.assertIsNone(ug.uncached_input_tokens)

        with _mock_sync_client(lambda _: httpx.Response(200, content=b"null", headers={"Content-Type": "application/json"})) as client:
            self.assertEqual(client.list_access_points(), [])

    def test_error_redaction_jsonrpc_precedence_upstream_id_and_properties(self) -> None:
        raw = (
            "Authorization: Bearer tok-secret-999 "
            "Basic YWRtaW46c2VjcmV0 "
            "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig123 "
            "sk-1234567890abcdefghijklmnop "
            "AIzaSyD-1234567890abcdef "
            "ghp_abcdefghijklmnopqrstuvwxyz123456 "
            "xoxb-123-456-abcdef "
            "AKIAIOSFODNN7EXAMPLE "
            "aiplex_pat_secretvalue1234 "
            "https://alice:hunter2@proxy.invalid/path "
            "api_key=my_secret_value"
        )
        scrubbed = redact_sensitive_text(raw)
        for leaked in (
            "tok-secret-999",
            "YWRtaW46c2VjcmV0",
            "sig123",
            "sk-1234567890",
            "AIzaSyD",
            "ghp_abcdef",
            "xoxb-123",
            "AKIAIOSFODNN7EXAMPLE",
            "aiplex_pat_secret",
            "hunter2",
            "my_secret_value",
        ):
            self.assertNotIn(leaked, scrubbed)

        details = redact_sensitive_map(
            {
                "api_key": "raw-secret",
                "secret_ref": "env:API_KEY",
                "oauth_profile_ref": "idp-main",
                "nested": {"authorization": "Bearer abc", "safe": "ok"},
            }
        )
        self.assertEqual(details["api_key"], "[REDACTED]")
        self.assertEqual(details["secret_ref"], "env:API_KEY")
        self.assertEqual(details["oauth_profile_ref"], "idp-main")
        self.assertEqual(details["nested"]["authorization"], "[REDACTED]")
        self.assertEqual(details["nested"]["safe"], "ok")
        self.assertEqual(redact_sensitive_value(["Bearer tok1234567"])[0], "Bearer [REDACTED]")
        self.assertEqual(plain_error_text(b"  \x00\n  ", "Bad Gateway"), "Bad Gateway")
        self.assertEqual(plain_error_text(b"  plain failure\nignored second line  ", "fallback"), "plain failure")

        def rpc_err(_: httpx.Request) -> httpx.Response:
            return httpx.Response(
                400,
                headers={
                    "X-Aiplex-Error-Code": "RATE_LIMITED",
                    "X-Upstream-Request-Id": "up-123",
                    "X-Aiplex-Request-Id": "req-456",
                },
                json={
                    "jsonrpc": "2.0",
                    "id": 1,
                    "error": {
                        "code": -32602,
                        "message": "bad token Bearer secret-tok-xyz",
                        "data": {"token": "secret-tok-xyz"},
                    },
                },
            )

        with _mock_sync_client(rpc_err) as client:
            with self.assertRaises(AiplexError) as err:
                client.whoami()
            e = err.exception
            self.assertEqual(e.code, "RATE_LIMITED")
            self.assertEqual(e.upstream_request_id, "up-123")
            self.assertEqual(e.request_id, "req-456")
            self.assertNotIn("secret-tok-xyz", e.message)
            self.assertEqual(e.details["token"], "[REDACTED]")

        def numeric_only(_: httpx.Request) -> httpx.Response:
            return httpx.Response(
                400,
                json={"jsonrpc": "2.0", "id": 1, "error": {"code": -32602, "message": "invalid params"}},
            )

        with _mock_sync_client(numeric_only) as client:
            with self.assertRaises(AiplexError) as err2:
                client.whoami()
            self.assertEqual(err2.exception.code, "-32602")

        self.assertTrue(AiplexError("x", code="NOT_FOUND", status_code=404).is_not_found)
        self.assertTrue(AiplexError("x", code="UNAUTHORIZED", status_code=401).is_unauthorized)
        self.assertTrue(AiplexError("x", code="FORBIDDEN", status_code=403).is_forbidden)
        self.assertTrue(AiplexError("x", code="QUOTA_BUDGET_EXHAUSTED", status_code=402).is_budget_exhausted)
        self.assertTrue(AiplexError("x", code="QUOTA_BUDGET_COST_UNKNOWN", status_code=402).is_budget_cost_unknown)
        self.assertTrue(AiplexError("x", code="QUOTA_MEMBERSHIP_UNAVAILABLE", status_code=503).is_membership_unavailable)

    def test_get_access_point_refuses_caller_view_and_visible_succeeds(self) -> None:
        caller_payload = {"id": "ap1", "display_name": "AP", "endpoints": [{"kind": "openai", "url": "http://x"}]}
        with _mock_sync_client(lambda _: httpx.Response(200, json=caller_payload)) as client:
            with self.assertRaises(AiplexError) as err:
                client.get_access_point("ap1")
            self.assertEqual(err.exception.code, "decode_error")
            view = client.get_visible_access_point("ap1")
            self.assertEqual(view.id, "ap1")
            self.assertEqual(view.endpoints, [{"kind": "openai", "url": "http://x"}])

    def test_skillsplex_plane_and_h2_to_h15_model_fields(self) -> None:
        uf = UsageFilter(plane=UsagePlane.SKILLSPLEX)
        self.assertEqual(dict(uf.to_query())["plane"], "skillsplex")

        captured: list[dict[str, str]] = []

        def capture(request: httpx.Request) -> httpx.Response:
            captured.append(dict(request.url.params))
            return httpx.Response(200, json={"group_by": ["plane"], "groups": [], "totals": {"requests": 0}})

        with _mock_sync_client(capture) as client:
            summary = client.usage_summary(UsageFilter(plane="skillsplex"))
            self.assertIsInstance(summary, UsageSummary)
        self.assertEqual(captured[0]["plane"], "skillsplex")

        wh = Whoami.from_wire(
            {
                "identity": {
                    "principal_id": "user:a",
                    "actor_id": "agent:x",
                    "groups_known": True,
                    "provider": "oidc",
                    "pool_id": "workforce",
                    "is_workforce": True,
                },
                "tenant_id": "t1",
                "roles": ["admin"],
            }
        )
        self.assertEqual(wh.identity.principal_id, "user:a")
        self.assertEqual(wh.identity.pool_id, "workforce")
        self.assertTrue(wh.identity.is_workforce)
        self.assertEqual(Identity.from_wire({"principal_id": "u", "actor_id": "a"}).actor_id, "a")

        cc = ConnectConfig.from_wire(
            {
                "access_point_id": "ap",
                "client": "claude-code",
                "mcp_catalog_url": "https://aiplex.invalid/ap/ap/mcp",
                "skills_url": "https://aiplex.invalid/ap/ap/skills",
                "models": [],
                "snippets": [],
            }
        )
        self.assertEqual(cc.access_point_id, "ap")
        self.assertEqual(cc.skills_url, "https://aiplex.invalid/ap/ap/skills")

        with _mock_sync_client(capture) as client:
            captured.clear()
            client.connect_access_point("ap", group="eng", group_source="oidc")
            self.assertEqual(captured[-1]["group"], "eng")
            self.assertEqual(captured[-1]["group_source"], "oidc")

        ds = DashboardStats.from_wire(
            {"daily_requests": 10, "daily_unknown_cost_records": 2, "policy_denials_24h": 1, "skillsplex_instances": 3}
        )
        self.assertEqual(ds.daily_requests, 10)
        self.assertEqual(ds.daily_unknown_cost_records, 2)
        self.assertEqual(ds.skillsplex_instances, 3)

        rp = RunsPage.from_wire(
            {
                "runs": [
                    {
                        "run_id": "r1",
                        "plane": "skillsplex",
                        "status": "running",
                        "unknown_effects": 0,
                        "obligations": 2,
                    }
                ],
                "scanned": 1,
                "truncated": False,
                "next_cursor": "cur-2",
            }
        )
        self.assertIsInstance(rp.runs[0], ExecutionRun)
        self.assertEqual(rp.runs[0].plane, "skillsplex")
        self.assertEqual(rp.runs[0].run_id, "r1")
        self.assertEqual(rp.next_cursor, "cur-2")

        rh = RunsHealth.from_wire(
            {"last_ingest_at": "2026-12-09T00:00:00Z", "has_runs": True, "tape_instances_count": 4, "operator_actions_available": True}
        )
        self.assertTrue(rh.has_runs)
        self.assertEqual(rh.tape_instances_count, 4)

        dl = Delegation.from_wire(
            {"id": "d1", "caller_agent_id": "a", "callee_agent_id": "b", "status": "completed", "duration_ms": None}
        )
        self.assertEqual(dl.status, "completed")
        self.assertIsNone(dl.duration_ms)

        si = SkillInvocation.from_wire({"id": "si1", "agent_id": "a", "instance_id": "i", "skill_name": "s", "status": "unknown"})
        self.assertEqual(si.status, "unknown")

        uc = UsageCounters.from_wire({"requests": 2, "input_image_tokens": 120, "output_audio_tokens": 30, "reasoning_tokens": 50})
        self.assertEqual(uc.input_image_tokens, 120)
        self.assertEqual(uc.output_audio_tokens, 30)
        self.assertEqual(uc.reasoning_tokens, 50)

        bs = BudgetStatus.from_wire(
            {
                "id": "b1",
                "unit": "cost",
                "limit": "100",
                "spent": "10",
                "reserved": "0",
                "remaining": "90",
                "scope_key": "user:a",
                "override_group": "g1",
            }
        )
        self.assertEqual(bs.scope_key, "user:a")
        self.assertEqual(bs.override_group, "g1")

        tc = ToolConnection.from_wire(
            {
                "id": "tc1",
                "revision": 1,
                "spec": {
                    "id": "tc1",
                    "resource_url": "https://mcp.invalid",
                    "client": {"id": "c1", "name": "CLI"},
                    "schema_pin": {"mode": "enforce", "pins": {"search": "sha256:abc"}},
                },
            }
        )
        self.assertEqual(tc.spec.client.name, "CLI")
        self.assertEqual(tc.spec.schema_pin.pins, {"search": "sha256:abc"})

        oap = OverviewAccessPointPage.from_wire(
            {
                "access_points": [{"id": "ap1", "display_name": "AP 1", "caller_kinds": ["user"], "quota_coverage": {"state": "partial"}}],
                "skipped_invalid": 1,
            }
        )
        self.assertIsInstance(oap.access_points[0], OverviewAccessPointSummary)
        self.assertEqual(oap.access_points[0].quota_coverage_state, "partial")
        self.assertEqual(oap.skipped_invalid, 1)
        oad = OverviewAccessPointDetail.from_wire({"id": "ap1", "display_name": "AP 1"})
        self.assertEqual(oad.id, "ap1")
        osd = OverviewSubjectDetail.from_wire({"kind": "user", "id": "u1", "display_name": "Alice", "last_seen_state": "active"})
        self.assertEqual(osd.id, "u1")
        self.assertEqual(osd.last_seen_state, "active")

    def test_idempotency_key_and_execution_correlation_headers_and_timeouts(self) -> None:
        seen: list[tuple[str, dict[str, str], float | None]] = []

        def inspect_req(request: httpx.Request) -> httpx.Response:
            timeout_ext = request.extensions.get("timeout")
            read_timeout = timeout_ext.get("read") if isinstance(timeout_ext, dict) else -1.0
            seen.append((request.url.path, dict(request.headers), read_timeout))
            if request.url.path.endswith("/invoke"):
                if "mcp" in request.url.path:
                    return httpx.Response(200, json={"jsonrpc": "2.0", "id": 1, "result": {"content": [], "isError": False}})
                return httpx.Response(200, json={"agent_id": "sa1", "version": "v1", "digest": "sha256:1", "output": "ok"})
            if "/a2a/" in request.url.path:
                return httpx.Response(200, json={"jsonrpc": "2.0", "id": 1, "result": {"status": "done"}})
            return httpx.Response(204)

        with _mock_sync_client(inspect_req, timeout=12.0) as client:
            for idx, fn in enumerate(
                [
                    lambda k: client.redrive_run("r1", idempotency_key=k),
                    lambda k: client.reconcile_run("r1", idempotency_key=k),
                    lambda k: client.cancel_run("r1", "why", idempotency_key=k),
                    lambda k: client.signal_run("r1", "gate", "{}", idempotency_key=k),
                    lambda k: client.compensate_run("r1", idempotency_key=k),
                    lambda k: client.compact_run("r1", idempotency_key=k),
                ]
            ):
                fn(f"idem-{idx}")
                self.assertEqual(seen[-1][1].get("idempotency-key"), f"idem-{idx}")
                with self.assertRaises(ValueError):
                    fn("   ")

            cid = new_client_request_uuid()
            self.assertEqual(validate_client_request_id(cid), cid)
            with self.assertRaises(ValueError):
                validate_client_request_id("bad\nid")

            with self.assertRaises(ValueError):
                format_tags({"extra": "v" * 200})

            big_tags = {f"k{i}": "x" * 100 for i in range(6)}
            with self.assertRaises(ValueError):
                format_tags(big_tags)

            tool_res = client.call_connection_tool("conn1", "search", {"q": "a"}, client_request_id=cid, tags={"by_dag": "d1"})
            self.assertEqual(tool_res.request_id, cid)
            _, hdrs, read_to = seen[-1]
            self.assertIsNone(read_to)
            self.assertEqual(hdrs[HEADER_CLIENT_REQUEST_ID.lower()], cid)
            self.assertEqual(hdrs["x-request-id"], cid)
            self.assertEqual(hdrs[HEADER_TAGS.lower()], "by_dag=d1")

            sa_res = client.invoke_shared_agent("sa1", {"input": "hi"}, client_request_id=cid, tags={"by_turn": "t1"})
            self.assertEqual(sa_res.request_id, cid)
            _, hdrs, read_to = seen[-1]
            self.assertIsNone(read_to)
            self.assertEqual(hdrs[HEADER_CLIENT_REQUEST_ID.lower()], cid)
            self.assertEqual(hdrs[HEADER_TAGS.lower()], "by_turn=t1")

            gw_res = client.call_a2a_gateway("ap1", "writer", "tasks/send", params={"x": 1}, client_request_id=cid, tags={"by_branch": "b1"})
            self.assertEqual(gw_res.request_id, cid)
            _, hdrs, read_to = seen[-1]
            self.assertIsNone(read_to)
            self.assertEqual(hdrs[HEADER_CLIENT_REQUEST_ID.lower()], cid)
            self.assertEqual(hdrs[HEADER_TAGS.lower()], "by_branch=b1")


if __name__ == "__main__":
    unittest.main()
