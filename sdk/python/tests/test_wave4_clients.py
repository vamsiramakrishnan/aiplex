"""Typed parity tests for all Wave 4 Python SDK sub-clients and AsyncClient."""

from __future__ import annotations

import asyncio
import json
import unittest

import httpx

from aiplex import (
    AgentBindingRequest,
    AiplexError,
    AlertWebhookSpec,
    AsyncClient,
    BudgetAdjustment,
    BudgetTopUpRequest,
    Client,
    CreateSharedAgentInput,
    CreateSharedSkillInput,
    EgressEvaluateRequest,
    EgressSettleRequest,
    EnvoyLiteRequest,
    FleetDecisionRequest,
    FleetDeviceUpdate,
    FleetEnrollRequest,
    FleetReceipt,
    FleetRing,
    FleetRollout,
    ForkResourceInput,
    MDMRenderRequest,
    OAuthProfile,
    OIDCDiscoveryRequest,
    Plane,
    PolicyDenial,
    PriceCatalogImportRequest,
    PublishSharedAgentVersionInput,
    PublishSharedSkillVersionInput,
    RecordDelegationRequest,
    SharedAgentInvokeInput,
    SharedAgentSpec,
    TenantSpec,
    ToolAuthorizationResponse,
    ToolConnectionChange,
    ToolRulesTestRequest,
    ToolSchemaPinPolicy,
    TrustGovernanceInput,
    UpdateDelegationRequest,
    UpdateSharesInput,
    UsageBackfillRequest,
    UserProviderRequest,
)


def _client_for(router) -> tuple[Client, list[httpx.Request]]:
    seen: list[httpx.Request] = []

    def handler(request: httpx.Request) -> httpx.Response:
        seen.append(request)
        return router(request)

    raw = httpx.Client(transport=httpx.MockTransport(handler), follow_redirects=False)
    return Client("https://aiplex.invalid", "wave4-test-token", http_client=raw), seen


class TestWave4TypedClients(unittest.TestCase):
    def test_fleet_rings_rollouts_devices_and_receipts(self) -> None:
        ring_rec = {"tenant_id": "t", "kind": "fleet-ring", "id": "canary", "revision": 1, "spec": {"id": "canary"}}
        rollout_rec = {
            "tenant_id": "t",
            "kind": "fleet-rollout",
            "id": "ro-1",
            "revision": 2,
            "spec": {"id": "ro-1", "rings": ["canary"], "bundle": {"version": "1.0.0"}, "status": {"state": "active"}},
        }
        dev_rec = {"tenant_id": "t", "kind": "fleet-device", "id": "dev-1", "revision": 1, "spec": {"id": "dev-1", "ring": "canary"}}

        def router(req: httpx.Request) -> httpx.Response:
            m, p = req.method, req.url.path
            if (m, p) == ("GET", "/api/v1/fleet/rings"):
                if "limit" in req.url.params or "cursor" in req.url.params:
                    if req.url.params.get("cursor") == "c1":
                        return httpx.Response(200, json={"records": [ring_rec], "next_cursor": None})
                    return httpx.Response(200, json={"records": [ring_rec], "next_cursor": "c1"})
                return httpx.Response(200, json=[ring_rec, ring_rec])
            if (m, p) == ("GET", "/api/v1/fleet/rings/canary"):
                return httpx.Response(200, json=ring_rec)
            if (m, p) == ("PUT", "/api/v1/fleet/rings/canary"):
                return httpx.Response(200, json={**ring_rec, "revision": 2})
            if (m, p) == ("DELETE", "/api/v1/fleet/rings/canary"):
                return httpx.Response(204)
            if (m, p) == ("GET", "/api/v1/fleet/rollouts"):
                if "limit" in req.url.params or "cursor" in req.url.params:
                    return httpx.Response(200, json={"records": [rollout_rec], "next_cursor": None})
                return httpx.Response(200, json=[rollout_rec])
            if (m, p) == ("GET", "/api/v1/fleet/rollouts/ro-1"):
                return httpx.Response(200, json=rollout_rec)
            if (m, p) == ("PUT", "/api/v1/fleet/rollouts/ro-1"):
                return httpx.Response(200, json=rollout_rec)
            if (m, p) == ("DELETE", "/api/v1/fleet/rollouts/ro-1"):
                return httpx.Response(204)
            if (m, p) == ("GET", "/api/v1/fleet/rollouts/ro-1/status"):
                return httpx.Response(200, json={"rollout_id": "ro-1", "devices": []})
            if (m, p) == ("POST", "/api/v1/fleet/rollouts/ro-1/decisions"):
                return httpx.Response(
                    200,
                    json={
                        "decision": {"action": "promote", "to_state": "active", "from_stage": 0, "to_stage": 1, "from_revision": 2, "principal_id": "u1", "at": "2026-12-09T00:00:00Z", "reason": "ok"},
                        "revision": 3,
                        "rollout": {**rollout_rec, "revision": 3},
                    },
                )
            if (m, p) == ("GET", "/api/v1/fleet/devices"):
                if "limit" in req.url.params or "cursor" in req.url.params:
                    return httpx.Response(200, json={"records": [dev_rec], "next_cursor": "d2"})
                return httpx.Response(200, json=[dev_rec])
            if (m, p) == ("GET", "/api/v1/fleet/devices/dev-1"):
                return httpx.Response(200, json={"device": dev_rec, "rollout_id": "ro-1"})
            if (m, p) == ("POST", "/api/v1/fleet/devices"):
                return httpx.Response(201, json=dev_rec)
            if (m, p) == ("PUT", "/api/v1/fleet/devices/dev-1"):
                return httpx.Response(200, json={**dev_rec, "revision": 2})
            if (m, p) == ("DELETE", "/api/v1/fleet/devices/dev-1"):
                return httpx.Response(204)
            if (m, p) == ("POST", "/api/v1/fleet/receipts"):
                return httpx.Response(200, json={"device_id": "dev-1", "kind": "applied", "applied": True, "replayed": False, "outcome": "ok"})
            raise AssertionError(f"unexpected {m} {p}")

        client, reqs = _client_for(router)
        with client:
            rings_p1 = client.list_fleet_rings_page(limit=1)
            self.assertEqual(rings_p1.next_cursor, "c1")
            self.assertEqual(len(client.list_fleet_rings()), 2)
            self.assertEqual(client.get_fleet_ring("canary").id, "canary")
            self.assertEqual(client.put_fleet_ring(FleetRing(id="canary"), revision=1).revision, 2)
            client.delete_fleet_ring("canary", revision=2)

            self.assertEqual(len(client.list_fleet_rollouts_page(limit=10).records), 1)
            self.assertEqual(len(client.list_fleet_rollouts()), 1)
            self.assertEqual(client.get_fleet_rollout("ro-1").id, "ro-1")
            self.assertEqual(client.put_fleet_rollout(FleetRollout(id="ro-1", rings=["canary"])).id, "ro-1")
            self.assertEqual(client.get_fleet_rollout_status("ro-1").rollout_id, "ro-1")
            self.assertEqual(client.decide_fleet_rollout("ro-1", 2, FleetDecisionRequest(action="promote")).decision["action"], "promote")
            client.delete_fleet_rollout("ro-1", revision=2)

            dp = client.list_fleet_devices_page(limit=10)
            self.assertEqual(dp.next_cursor, "d2")
            self.assertEqual(len(client.list_fleet_devices()), 1)
            self.assertEqual(client.get_fleet_device("dev-1").device.id, "dev-1")
            self.assertEqual(client.enroll_fleet_device(FleetEnrollRequest(agent="fleet-devices", binding="dev-1", ring="canary")).id, "dev-1")
            self.assertEqual(client.update_fleet_device("dev-1", 1, FleetDeviceUpdate(ring="prod")).revision, 2)
            client.delete_fleet_device("dev-1", revision=2)
            self.assertTrue(client.submit_fleet_receipt(FleetReceipt(receipt_id="rcpt-1", kind="applied", device_id="dev-1")).applied)
        self.assertTrue(any(r.headers.get("if-match") == "1" for r in reqs))

    def test_marketplace_catalog_and_analytics_with_model_plane(self) -> None:
        def router(req: httpx.Request) -> httpx.Response:
            if req.url.path == "/api/v1/marketplace":
                self.assertEqual(req.url.params.get("plane"), "model")
                return httpx.Response(
                    200,
                    json={
                        "entries": [
                            {
                                "id": "openai/gpt-4o",
                                "plane": "model",
                                "name": "GPT-4o",
                                "trust_tier": "verified",
                                "distinct_principals": 12,
                                "distinct_workforce_users": 8,
                            }
                        ],
                        "total": 1,
                    },
                )
            if req.url.path == "/api/v1/marketplace/analytics":
                self.assertEqual(req.url.params.get("plane"), "model")
                return httpx.Response(
                    200,
                    json={
                        "plane": "model",
                        "rows": [
                            {
                                "plane": "model",
                                "resource_id": "openai/gpt-4o",
                                "unique_principals": 12,
                                "reported_unique_principals": 14,
                                "cost": [{"currency": "USD", "amount": "425", "scale": 2, "exact": "4.25"}],
                                "activations": {"reported_activations": 20, "corroborated_activations": 18},
                            }
                        ],
                    },
                )
            raise AssertionError(req.url)

        client, _ = _client_for(router)
        with client:
            cat = client.list_marketplace(plane=Plane.MODEL, limit=10)
            self.assertEqual(cat.entries[0].plane, "model")
            self.assertEqual(cat.entries[0].trust_tier, "verified")
            self.assertEqual(cat.entries[0].distinct_workforce_users, 8)
            ana = client.get_marketplace_analytics(plane=Plane.MODEL, include_reported=True)
            row = ana.rows[0]
            self.assertEqual(row.unique_principals, 12)
            self.assertEqual(row.reported_unique_principals, 14)
            self.assertEqual(row.cost[0].exact, "4.25")
            self.assertEqual(row.activations.corroborated_activations, 18)

    def test_tenants_audit_alerts_and_budget_adjustments(self) -> None:
        adj_rec = {
            "id": "adj-1",
            "tenant_id": "acme",
            "kind": "budget_adjustment",
            "revision": 5,
            "spec": {
                "id": "adj-1",
                "target_kind": "budget",
                "target_id": "team",
                "scope_key": "principal:alice",
                "entries": [{"id": "e1", "kind": "top_up", "amount": "5"}, {"id": "e2", "kind": "top_up", "amount": "5"}],
            },
        }
        adj_single = {
            **adj_rec,
            "spec": {**adj_rec["spec"], "entries": [{"id": "e1", "kind": "top_up", "amount": "5"}]},
        }
        void_phase = {"step": 0}
        budget_status_wire = {
            "id": "team",
            "unit": "cost",
            "limit": "100",
            "spent": "10",
            "reserved": "0",
            "remaining": "90",
            "scope_key": "principal:alice",
            "currency": "USD",
        }

        def router(req: httpx.Request) -> httpx.Response:
            m, p = req.method, req.url.path
            if (m, p) == ("GET", "/api/v1/tenant"):
                return httpx.Response(200, json={"tenancy_mode": "multi", "tenant": {"id": "acme", "revision": 1, "spec": {"id": "acme", "display_name": "Acme"}}})
            if (m, p) == ("GET", "/api/v1/tenants"):
                return httpx.Response(200, json={"tenancy_mode": "multi", "tenants": []})
            if (m, p) == ("GET", "/api/v1/tenants/acme"):
                return httpx.Response(200, json={"id": "acme", "revision": 1, "spec": {"id": "acme", "display_name": "Acme"}})
            if (m, p) == ("PUT", "/api/v1/tenants/acme"):
                return httpx.Response(200, json={"id": "acme", "revision": 2, "spec": {"id": "acme", "display_name": "Acme Updated"}})
            if (m, p) == ("DELETE", "/api/v1/tenants/acme"):
                return httpx.Response(204)
            if (m, p) == ("GET", "/api/v1/tenants/acme/summary"):
                return httpx.Response(200, json={"tenant": {"id": "acme", "revision": 2}, "access_points": [], "budgets": [], "recent_audit": []})
            if (m, p) == ("GET", "/api/v1/audit"):
                return httpx.Response(200, json={"events": [{"id": "ev1", "action": "put"}], "next_cursor": None})
            if (m, p) == ("GET", "/api/v1/audit/export"):
                if req.url.params.get("q") == "no-trailer":
                    return httpx.Response(200, content=b'{"id":"ev1","action":"put"}\n')
                if req.url.params.get("q") == "err-trailer":
                    return httpx.Response(200, content=b'{"export_status":"error","error":"boom"}\n')
                if req.url.params.get("q") == "truncated":
                    return httpx.Response(200, content=b'{"id":"ev1","action":"put"}\n{"export_status":"truncated","next_cursor":"next-1"}\n')
                return httpx.Response(200, content=b'{"id":"ev1","action":"put"}\n{"export_status":"complete"}\n')
            if (m, p) == ("GET", "/api/v1/alerts/event-types"):
                return httpx.Response(200, json={"events": ["budget.exhausted"], "formats": ["json"]})
            if (m, p) == ("GET", "/api/v1/alerts/webhooks"):
                return httpx.Response(200, json={"webhooks": [{"id": "wh1", "revision": 1, "spec": {"id": "wh1", "url": "https://h.invalid"}}]})
            if (m, p) == ("GET", "/api/v1/alerts/webhooks/wh1"):
                return httpx.Response(200, json={"id": "wh1", "revision": 1, "spec": {"id": "wh1", "url": "https://h.invalid"}})
            if (m, p) == ("PUT", "/api/v1/alerts/webhooks/wh1"):
                return httpx.Response(200, json={"id": "wh1", "revision": 2, "spec": {"id": "wh1", "url": "https://h.invalid"}})
            if (m, p) == ("DELETE", "/api/v1/alerts/webhooks/wh1"):
                return httpx.Response(204)
            if (m, p) == ("POST", "/api/v1/alerts/webhooks/wh1/test"):
                return httpx.Response(200, json={"delivered": True, "status_code": 200})
            if (m, p) == ("GET", "/api/v1/budgets/team/status"):
                self.assertEqual(req.url.params.get("scope_key"), "principal:alice")
                self.assertEqual(req.url.params.get("model"), "gpt-4o")
                return httpx.Response(200, json=budget_status_wire)
            if (m, p) == ("GET", "/api/v1/budgets/team/adjustments"):
                return httpx.Response(200, json=[adj_rec] if void_phase["step"] == 0 else [adj_single])
            if (m, p) == ("PUT", "/api/v1/budgets/team/adjustments"):
                return httpx.Response(200, json={**adj_rec, "revision": 6, "spec": json.loads(req.content)})
            if (m, req.url.raw_path.decode("ascii")) == ("DELETE", "/api/v1/budgets/team/adjustments/prefix/sha256%3Aabc"):
                return httpx.Response(204)
            if (m, p) == ("DELETE", "/api/v1/budgets/team/adjustments/adj-1"):
                return httpx.Response(204)
            if (m, p) == ("POST", "/api/v1/budgets/team/top-ups"):
                return httpx.Response(200, json={**adj_rec, "revision": 6})
            if (m, p) == ("GET", "/api/v1/budgets/override-groups/g1/adjustments"):
                return httpx.Response(200, json=[adj_rec])
            if (m, p) == ("PUT", "/api/v1/budgets/override-groups/g1/adjustments"):
                return httpx.Response(200, json={**adj_rec, "revision": 7})
            if (m, p) == ("DELETE", "/api/v1/budgets/override-groups/g1/adjustments/adj-1"):
                return httpx.Response(204)
            if (m, p) == ("POST", "/api/v1/budgets/override-groups/g1/top-ups"):
                return httpx.Response(200, json={**adj_rec, "revision": 7})
            raise AssertionError(f"unexpected {m} {p}")

        client, _ = _client_for(router)
        with client:
            self.assertEqual(client.current_tenant().tenant.id, "acme")
            self.assertEqual(client.list_tenants().tenancy_mode, "multi")
            self.assertEqual(client.get_tenant("acme").id, "acme")
            self.assertEqual(client.put_tenant(TenantSpec(id="acme", display_name="Acme Updated"), 1).revision, 2)
            self.assertEqual(client.get_tenant_summary("acme").tenant.id, "acme")
            client.delete_tenant("acme", 2)

            self.assertEqual(len(client.list_audit_events().events), 1)
            ok_exp = client.export_audit_events()
            self.assertFalse(ok_exp.truncated)
            self.assertEqual(len(ok_exp.events), 1)
            tr_exp = client.export_audit_events(q="truncated")
            self.assertTrue(tr_exp.truncated)
            self.assertEqual(tr_exp.next_cursor, "next-1")
            with self.assertRaises(AiplexError):
                client.export_audit_events(q="no-trailer")
            with self.assertRaises(AiplexError):
                client.export_audit_events(q="err-trailer")

            self.assertEqual(client.list_alert_event_types().formats, ["json"])
            self.assertEqual(len(client.list_alert_webhooks()), 1)
            self.assertEqual(client.get_alert_webhook("wh1").id, "wh1")
            self.assertEqual(client.put_alert_webhook(AlertWebhookSpec(id="wh1", display_name="H", enabled=True, format="json", url="https://h.invalid"), 1).revision, 2)
            self.assertTrue(client.test_alert_webhook("wh1").delivered)
            client.delete_alert_webhook("wh1", 2)

            st = client.get_budget_status("team", scope_key="principal:alice", model="gpt-4o")
            self.assertEqual(st.scope_key, "principal:alice")
            self.assertEqual(client.get_budget_adjustment("team", "principal:alice").id, "adj-1")
            void_res = client.void_budget_adjustment_entry("team", "principal:alice", "e1")
            self.assertFalse(void_res.deleted)
            self.assertEqual(len(void_res.record.adjustment.entries), 1)
            void_phase["step"] = 1
            void_last = client.void_budget_adjustment_entry("team", "principal:alice", "e1")
            self.assertTrue(void_last.deleted)
            self.assertIsNone(void_last.record)
            with self.assertRaises(AiplexError) as nf:
                client.void_budget_adjustment_entry("team", "principal:alice", "missing")
            self.assertEqual(nf.exception.status_code, 404)
            self.assertEqual(client.create_budget_top_up("team", BudgetTopUpRequest(scope_key="principal:alice", amount="10"), 5).revision, 6)
            client.delete_budget_adjustment("team", "prefix/sha256:abc", 6)

            self.assertEqual(len(client.list_override_group_adjustments("g1")), 1)
            self.assertEqual(client.get_override_group_adjustment("g1", "principal:alice").id, "adj-1")
            self.assertEqual(client.put_override_group_adjustment("g1", BudgetAdjustment(id="adj-1", scope_key="principal:alice"), 1).revision, 7)
            self.assertEqual(client.create_override_group_top_up("g1", BudgetTopUpRequest(scope_key="principal:alice", amount="5")).revision, 7)
            client.delete_override_group_adjustment("g1", "adj-1", 7)

    def test_identity_egress_price_catalog_backfill_skills_agents_a2a_tools_platform(self) -> None:
        skill_obj = {"id": "sk1", "name": "Skill 1", "latest_version": "1", "revision": 1}
        agent_obj = {"id": "ag1", "name": "Agent 1", "latest_version": "1", "revision": 1}
        run_obj = {"run_id": "run-1", "plane": "agent", "status": "running"}

        def router(req: httpx.Request) -> httpx.Response:
            m, p = req.method, req.url.path
            routes: dict[tuple[str, str], tuple[int, dict]] = {
                ("GET", "/.well-known/aiplex-auth"): (200, {"providers": [{"id": "google"}]}),
                ("POST", "/api/v1/identity/discover"): (200, {"discovery": {"issuer": "https://accounts.google.com"}}),
                ("GET", "/api/v1/identity/oauth-profiles"): (200, [{"id": "op1", "revision": 1, "spec": {"id": "op1", "issuer": "i", "authorization_endpoint": "a", "token_endpoint": "t", "client_id": "c"}}]),
                ("GET", "/api/v1/identity/oauth-profiles/op1"): (200, {"id": "op1", "revision": 1}),
                ("PUT", "/api/v1/identity/oauth-profiles/op1"): (200, {"id": "op1", "revision": 2}),
                ("DELETE", "/api/v1/identity/oauth-profiles/op1"): (204, {}),
                ("POST", "/api/v1/identity/oauth-profiles/op1/authorize"): (200, {"authorization_url": "https://idp/auth", "state": "s1"}),
                ("POST", "/api/v1/identity/oauth-profiles/op1/callback"): (200, {"profile_id": "op1", "connected": True}),
                ("GET", "/api/v1/identity/oauth-profiles/op1/status"): (200, {"profile_id": "op1", "connected": False, "has_refresh_token": False, "reason": "signed_out"}),
                ("DELETE", "/api/v1/identity/oauth-profiles/op1/session"): (204, {}),
                ("GET", "/api/v1/identity/user-provider-presets"): (200, {"presets": [{"id": "google", "display_name": "Google"}]}),
                ("POST", "/api/v1/identity/user-providers/verify"): (200, {"valid": True, "principal_id": "user:a"}),
                ("GET", "/api/v1/identity/user-providers"): (200, [{"id": "p1", "preset": "google", "revision": 1}]),
                ("GET", "/api/v1/identity/user-providers/p1"): (200, {"id": "p1", "preset": "google", "revision": 1}),
                ("PUT", "/api/v1/identity/user-providers/p1"): (200, {"id": "p1", "preset": "google", "revision": 2}),
                ("DELETE", "/api/v1/identity/user-providers/p1"): (204, {}),
                ("POST", "/api/v1/identity/user-providers/p1/plan"): (200, {"provider": {"id": "p1", "preset": "google", "revision": 1}}),
                ("POST", "/api/v1/identity/user-providers/p1/membership/invalidate"): (200, {"principal_id": "u1", "scope": "provider"}),
                ("GET", "/api/v1/agents/identity-presets"): (200, {"presets": [{"id": "gcp"}]}),
                ("POST", "/api/v1/agents/identities/verify"): (200, {"valid": True}),
                ("GET", "/api/v1/agents/c1/identities"): (200, [{"id": "b1"}]),
                ("GET", "/api/v1/agents/c1/identities/b1"): (200, {"id": "b1"}),
                ("PUT", "/api/v1/agents/c1/identities/b1"): (200, {"id": "b1", "revision": 2}),
                ("DELETE", "/api/v1/agents/c1/identities/b1"): (204, {}),
                ("POST", "/api/v1/agents/c1/identities/b1/plan"): (200, {"binding": {"id": "b1"}}),
                ("POST", "/api/v1/egress/evaluate"): (200, {"decision": "allow", "reservation_id": "res-1"}),
                ("POST", "/api/v1/egress/settle"): (200, {"settled": True}),
                ("GET", "/api/v1/usage/price-catalog"): (200, {"entries": [{"id": "openai/gpt-4o", "provider": "openai", "model": "gpt-4o"}], "total": 1}),
                ("POST", "/api/v1/usage/price-catalog/import"): (200, {"imported": 1, "results": [{"id": "openai/gpt-4o", "status": "imported"}]}),
                ("POST", "/api/v1/usage/backfill"): (200, {"scanned": 3, "eligible": 2, "updated": 2, "dry_run": False}),
                ("GET", "/api/v1/skills/servers"): (200, [{"instance_id": "inst-1", "name": "skills"}]),
                ("GET", "/api/v1/skills"): (200, {"skills": [skill_obj], "total": 1}),
                ("POST", "/api/v1/skills"): (201, skill_obj),
                ("GET", "/api/v1/skills/sk1"): (200, skill_obj),
                ("POST", "/api/v1/skills/sk1/versions"): (200, {"skill": skill_obj, "version": "2"}),
                ("GET", "/api/v1/skills/sk1/versions/1"): (200, {"id": "sk1", "version": "1", "files": []}),
                ("GET", "/api/v1/skills/sk1/bundle"): (200, {"id": "sk1", "version": "1", "files": []}),
                ("PUT", "/api/v1/skills/sk1/shares"): (200, skill_obj),
                ("POST", "/api/v1/skills/sk1/fork"): (201, {**skill_obj, "id": "sk2"}),
                ("GET", "/api/v1/skills/sk1/trust"): (200, {"tier": "verified"}),
                ("POST", "/api/v1/skills/sk1/attest"): (200, {"trust": {"attested": True}}),
                ("DELETE", "/api/v1/skills/sk1/attest"): (200, {"tier": "community"}),
                ("POST", "/api/v1/skills/sk1/quarantine"): (200, {"trust": {"quarantined": True}}),
                ("DELETE", "/api/v1/skills/sk1/quarantine"): (200, {"trust": {"tier": "community"}}),
                ("GET", "/api/v1/a2a/shared"): (200, {"shared_agents": [agent_obj], "total": 1}),
                ("GET", "/ap/ap1/agents"): (200, {"access_point_id": "ap1", "shared_agents": [agent_obj]}),
                ("POST", "/api/v1/a2a/shared"): (201, agent_obj),
                ("GET", "/api/v1/a2a/shared/ag1"): (200, agent_obj),
                ("POST", "/api/v1/a2a/shared/ag1/versions"): (200, {"agent": agent_obj, "version": "2"}),
                ("PUT", "/api/v1/a2a/shared/ag1/shares"): (200, agent_obj),
                ("POST", "/api/v1/a2a/shared/ag1/fork"): (201, {**agent_obj, "id": "ag2"}),
                ("GET", "/api/v1/a2a/shared/ag1/trust"): (200, {"tier": "trusted"}),
                ("POST", "/api/v1/a2a/shared/ag1/attest"): (200, {"trust": {"attested": True}}),
                ("DELETE", "/api/v1/a2a/shared/ag1/attest"): (200, {"tier": "community"}),
                ("POST", "/api/v1/a2a/shared/ag1/quarantine"): (200, {"trust": {"quarantined": True}}),
                ("DELETE", "/api/v1/a2a/shared/ag1/quarantine"): (200, {"trust": {"tier": "community"}}),
                ("PUT", "/api/v1/a2a/connections/conn1/shares"): (200, {"connection_id": "conn1"}),
                ("GET", "/api/v1/a2a/connections/conn1/trust"): (200, {"tier": "verified"}),
                ("POST", "/api/v1/a2a/connections/conn1/quarantine"): (200, {"trust": {"quarantined": True}}),
                ("DELETE", "/api/v1/a2a/connections/conn1/quarantine"): (200, {"trust": {"tier": "community"}}),
                ("GET", "/ap/ap1/.well-known/agent.json"): (200, {"name": "Gateway", "url": "https://aiplex.invalid/ap/ap1"}),
                ("GET", "/api/v1/mcp/auth-types"): (200, {"types": [{"type": "bearer"}]}),
                ("POST", "/api/v1/mcp/connections/tc1/registration"): (200, {"id": "tc1", "revision": 1}),
                ("GET", "/api/v1/mcp/connections/tc1"): (200, {"id": "tc1", "revision": 1, "spec": {"id": "tc1", "endpoint": "https://mcp.invalid"}}),
                ("PUT", "/api/v1/mcp/connections/tc1"): (200, {"id": "tc1", "revision": 2, "spec": {"id": "tc1", "endpoint": "https://mcp.invalid", "profile": "locked"}}),
                ("POST", "/api/v1/mcp/connections/tc1/authorization"): (200, {"flow_id": "f1", "authorization_url": "https://idp/auth"}),
                ("POST", "/api/v1/mcp/connections/tc1/authorization/complete"): (200, {"status": "authorized"}),
                ("GET", "/api/v1/mcp/connections/tc1/authorization"): (200, {"status": "authorized"}),
                ("DELETE", "/api/v1/mcp/connections/tc1/authorization"): (204, {}),
                ("POST", "/api/v1/mcp/connections/tc1/rules/test"): (200, {"decision": "allow", "connection": "tc1", "tool": "ping"}),
                ("GET", "/api/v1/platform/posture"): (200, {"posture": {"storage_backend": "sqlite", "iap_enabled": False}}),
                ("GET", "/readyz"): (200, {"status": "ready"}),
                ("GET", "/api/v1/integrations/mdm/catalog"): (200, {"mdm_targets": [{"id": "jamf", "label": "Jamf"}]}),
                ("POST", "/api/v1/integrations/mdm/render"): (200, {"artifacts": []}),
                ("POST", "/api/v1/integrations/envoylite/render"): (200, {"artifacts": []}),
                ("POST", "/api/v1/a2a/delegations"): (201, {"id": "del-1", "caller_agent_id": "a", "callee_agent_id": "b", "status": "running"}),
                ("PATCH", "/api/v1/a2a/delegations/del-1"): (200, {"id": "del-1", "status": "completed"}),
                ("GET", "/api/v1/a2a/delegations"): (200, {"delegations": [{"id": "del-1"}]}),
                ("GET", "/api/v1/a2a/delegations/del-1"): (200, {"id": "del-1"}),
                ("GET", "/api/v1/a2a/delegations/del-1/chain"): (200, {"root": {"id": "del-1"}, "children": [], "depth": 1}),
                ("GET", "/api/v1/dashboard/stats"): (200, {"daily_requests": 42}),
                ("GET", "/api/v1/dashboard/denials"): (200, {"denials": [{"id": "pd1"}]}),
                ("POST", "/api/v1/dashboard/denials"): (201, {"id": "pd1"}),
                ("GET", "/api/v1/runs"): (200, {"runs": [run_obj], "scanned": 1, "truncated": False}),
                ("GET", "/api/v1/runs/_health"): (200, {"has_runs": True}),
                ("GET", "/api/v1/runs/run-1"): (200, run_obj),
                ("GET", "/api/v1/runs/run-1/events"): (200, {"events": [{"seq": 1, "run_id": "run-1"}]}),
                ("GET", "/api/v1/runs/run-1/effects"): (200, {"events": [{"seq": 2, "run_id": "run-1"}]}),
                ("GET", "/api/v1/runs/run-1/obligations"): (200, {"events": [{"seq": 3, "run_id": "run-1"}]}),
                ("GET", "/api/v1/runs/run-1/budgets"): (200, {"events": [{"seq": 4, "run_id": "run-1"}]}),
                ("GET", "/api/v1/runs/run-1/operator-audit"): (200, {"audit": [{"id": "op1", "action": "redrive"}]}),
            }
            if (m, p) == ("POST", "/api/v1/mcp/connections/tc1/invoke"):
                payload = json.loads(req.content)
                if payload["method"] == "tools/list":
                    cur = payload.get("params", {}).get("cursor")
                    if cur is None:
                        return httpx.Response(200, json={"jsonrpc": "2.0", "id": 1, "result": {"tools": [{"name": "t1"}], "nextCursor": "c2"}})
                    return httpx.Response(200, json={"jsonrpc": "2.0", "id": 2, "result": {"tools": [{"name": "t2"}]}})
                return httpx.Response(200, json={"jsonrpc": "2.0", "id": 1, "result": {"content": [], "isError": False}})
            if (m, p) == ("POST", "/ap/ap1/a2a/ag1"):
                payload = json.loads(req.content)
                if payload["method"] == "tasks/sendSubscribe":
                    return httpx.Response(200, content=b'data: {"jsonrpc":"2.0","id":1,"result":{"state":"working"}}\n\ndata: [DONE]\n')
                return httpx.Response(200, json={"jsonrpc": "2.0", "id": 1, "result": {"id": "task-1", "method": payload["method"]}})
            if (m, p) in routes:
                st, body = routes[(m, p)]
                return httpx.Response(st, json=body)
            raise AssertionError(f"unexpected {m} {p}")

        client, _ = _client_for(router)
        with client:
            self.assertEqual(client.discover_login().providers[0]["id"], "google")
            self.assertEqual(client.discover_oidc(OIDCDiscoveryRequest(issuer="https://accounts.google.com")).discovery.issuer, "https://accounts.google.com")
            self.assertEqual(len(client.list_oauth_profiles()), 1)
            self.assertEqual(client.get_oauth_profile("op1").id, "op1")
            self.assertEqual(client.put_oauth_profile(OAuthProfile(id="op1", issuer="i", authorization_endpoint="a", token_endpoint="t", client_id="c"), 1).revision, 2)
            self.assertEqual(client.start_oauth_authorization("op1").state, "s1")
            self.assertTrue(client.complete_oauth_authorization("op1", "c", "s1").connected)
            self.assertEqual(client.get_oauth_status("op1").reason, "signed_out")
            client.revoke_oauth_session("op1")
            client.delete_oauth_profile("op1", 2)

            self.assertEqual(client.list_user_identity_presets().presets[0].id, "google")
            self.assertTrue(client.verify_user_identity_token("eyJ.eyJ.s").valid)
            self.assertEqual(len(client.list_user_identity_providers()), 1)
            self.assertEqual(client.get_user_identity_provider("p1").id, "p1")
            self.assertEqual(client.put_user_identity_provider("p1", UserProviderRequest(preset="google"), 1).revision, 2)
            self.assertEqual(client.plan_user_identity_provider("p1").provider.id, "p1")
            self.assertEqual(client.invalidate_user_membership("p1", "u1").principal_id, "u1")
            client.delete_user_identity_provider("p1", 2)

            self.assertEqual(client.list_agent_identity_presets().presets[0].id, "gcp")
            self.assertTrue(client.verify_agent_identity_token("eyJ.eyJ.s").valid)
            self.assertEqual(len(client.list_agent_identities("c1")), 1)
            self.assertEqual(client.get_agent_identity("c1", "b1").id, "b1")
            self.assertEqual(client.put_agent_identity("c1", "b1", AgentBindingRequest(preset="gcp"), 1).revision, 2)
            self.assertEqual(client.plan_agent_identity("c1", "b1").binding.id, "b1")
            client.delete_agent_identity("c1", "b1", 2)

            self.assertEqual(client.evaluate_egress(EgressEvaluateRequest(proxy_id="p", destination_host="api.openai.com", destination_path="/v1/chat/completions", method="POST", wire_format="openai-chat")).decision, "allow")
            self.assertTrue(client.settle_egress(EgressSettleRequest(reservation_id="res-1", http_status=200)).settled)

            self.assertEqual(len(client.search_price_catalog(q="gpt-4o").entries), 1)
            self.assertEqual(client.get_price_catalog_entry("openai", "gpt-4o").model, "gpt-4o")
            self.assertEqual(client.import_price_catalog(PriceCatalogImportRequest(ids=["openai/gpt-4o"])).imported, 1)
            self.assertEqual(client.backfill_usage_costs(UsageBackfillRequest(dry_run=False)).updated, 2)

            self.assertEqual(len(client.list_skill_servers()), 1)
            self.assertEqual(client.list_shared_skills()[0].id, "sk1")
            self.assertEqual(client.create_shared_skill(CreateSharedSkillInput(id="sk1", name="Skill 1")).id, "sk1")
            self.assertEqual(client.get_shared_skill("sk1").id, "sk1")
            self.assertEqual(client.publish_shared_skill_version("sk1", PublishSharedSkillVersionInput()).version, "2")
            self.assertEqual(client.get_shared_skill_bundle("sk1", version="1").id, "sk1")
            self.assertEqual(client.update_shared_skill_shares("sk1", UpdateSharesInput(visibility="shared")).id, "sk1")
            self.assertEqual(client.fork_shared_skill("sk1", ForkResourceInput(new_id="sk2", new_name="Fork")).id, "sk2")
            self.assertEqual(client.get_shared_skill_trust("sk1").tier, "verified")
            self.assertTrue(client.attest_shared_skill("sk1", TrustGovernanceInput(notes="ok")).trust.attested)
            self.assertEqual(client.revoke_shared_skill_attestation("sk1").tier, "community")
            self.assertTrue(client.quarantine_shared_skill("sk1", TrustGovernanceInput(reason="bad")).trust.quarantined)
            self.assertEqual(client.clear_shared_skill_quarantine("sk1", TrustGovernanceInput()).trust.tier, "community")

            self.assertEqual(client.list_shared_agents()[0].id, "ag1")
            self.assertEqual(client.list_access_point_agents("ap1").shared_agents[0].id, "ag1")
            self.assertEqual(client.create_shared_agent(CreateSharedAgentInput(id="ag1", spec=SharedAgentSpec(name="Agent 1"))).id, "ag1")
            self.assertEqual(client.get_shared_agent("ag1").id, "ag1")
            self.assertEqual(client.publish_shared_agent_version("ag1", PublishSharedAgentVersionInput(spec=SharedAgentSpec(name="Agent 1 v2"))).version, "2")
            self.assertEqual(client.update_shared_agent_shares("ag1", UpdateSharesInput(visibility="shared")).id, "ag1")
            self.assertEqual(client.fork_shared_agent("ag1", ForkResourceInput(new_id="ag2", new_name="Fork")).id, "ag2")
            self.assertEqual(client.get_shared_agent_trust("ag1").tier, "trusted")
            self.assertTrue(client.attest_shared_agent("ag1", TrustGovernanceInput()).trust.attested)
            self.assertEqual(client.revoke_shared_agent_attestation("ag1").tier, "community")
            self.assertTrue(client.quarantine_shared_agent("ag1", TrustGovernanceInput(reason="r")).trust.quarantined)
            self.assertEqual(client.clear_shared_agent_quarantine("ag1", TrustGovernanceInput()).trust.tier, "community")
            self.assertEqual(client.update_agent_connection_shares("conn1", UpdateSharesInput()).connection_id, "conn1")
            self.assertEqual(client.get_agent_connection_trust("conn1").tier, "verified")
            self.assertTrue(client.quarantine_agent_connection("conn1", "under review").trust.quarantined)
            self.assertEqual(client.clear_agent_connection_quarantine("conn1").trust.tier, "community")

            self.assertEqual(client.get_access_point_agent_card("ap1").name, "Gateway")
            self.assertEqual(client.send_a2a_task("ap1", "ag1", params={"a": 1}).result["method"], "tasks/send")
            self.assertEqual(client.get_a2a_task("ap1", "ag1", params={"id": "t1"}).result["method"], "tasks/get")
            self.assertEqual(client.cancel_a2a_task("ap1", "ag1", params={"id": "t1"}).result["method"], "tasks/cancel")
            streamed = list(client.stream_a2a_task("ap1", "ag1", params={"id": "t1"}))
            self.assertEqual(streamed[0]["result"]["state"], "working")

            self.assertEqual(client.list_tool_auth_types().types[0].type, "bearer")
            self.assertEqual(client.register_tool_connection("tc1").id, "tc1")
            self.assertEqual(client.update_tool_connection("tc1", ToolConnectionChange(schema_pin=ToolSchemaPinPolicy(mode="enforce", pins={"ping": "sha256:1"}))).revision, 2)
            self.assertEqual(client.start_tool_authorization("tc1").flow_id, "f1")
            self.assertEqual(client.complete_tool_authorization("tc1", ToolAuthorizationResponse(flow_id="f1", state="s", code="c")).status, "authorized")
            self.assertEqual(client.get_tool_authorization("tc1").status, "authorized")
            client.revoke_tool_authorization("tc1")
            self.assertEqual([t.name for t in client.list_connection_tools("tc1")], ["t1", "t2"])
            self.assertEqual(client.test_tool_rules("tc1", ToolRulesTestRequest(tool="ping")).decision, "allow")

            self.assertEqual(client.get_platform_posture().posture.storage_backend, "sqlite")
            self.assertEqual(client.get_readiness(verbose=True).status, "ready")
            self.assertEqual(client.get_mdm_catalog().mdm_targets[0].id, "jamf")
            self.assertEqual(client.render_mdm(MDMRenderRequest(access_point_id="ap1", base_url="https://x", mdm_target="jamf", os="macos", clients=["claude-code"])).artifacts, [])
            self.assertEqual(client.render_envoy_lite(EnvoyLiteRequest(name="gw", mode="sidecar", aiplex_upstream="http://x")).artifacts, [])

            self.assertEqual(client.record_delegation(RecordDelegationRequest(caller_agent_id="a", callee_agent_id="b")).id, "del-1")
            self.assertEqual(client.update_delegation("del-1", UpdateDelegationRequest(status="completed")).status, "completed")
            self.assertEqual(len(client.list_delegations().delegations), 1)
            self.assertEqual(client.get_delegation("del-1").id, "del-1")
            self.assertEqual(client.get_delegation_chain("del-1").root.id, "del-1")

            self.assertEqual(client.get_dashboard_stats().daily_requests, 42)
            self.assertEqual(len(client.list_policy_denials().denials), 1)
            self.assertEqual(client.record_policy_denial(PolicyDenial(id="pd1", plane="llm", agent_id="a", user_id="u", action="deny", scope="s", reason="r", request_id="req")).id, "pd1")
            self.assertEqual(len(client.list_runs().runs), 1)
            self.assertTrue(client.get_runs_health().has_runs)
            self.assertEqual(client.get_run("run-1").run_id, "run-1")
            self.assertEqual(len(client.list_run_events("run-1")), 1)
            self.assertEqual(len(client.list_run_effects("run-1")), 1)
            self.assertEqual(len(client.list_run_obligations("run-1")), 1)
            self.assertEqual(len(client.list_run_budgets("run-1")), 1)
            self.assertEqual(len(client.list_run_operator_audit("run-1")), 1)

    def test_async_client_wave4_parity(self) -> None:
        budget_status_wire = {
            "id": "b1",
            "unit": "cost",
            "limit": "100",
            "spent": "1",
            "reserved": "0",
            "remaining": "99",
            "scope_key": "u:1",
        }

        def router(req: httpx.Request) -> httpx.Response:
            m, p = req.method, req.url.path
            if (m, p) == ("GET", "/api/v1/iam/whoami"):
                return httpx.Response(200, json={"identity": {"principal_id": "user:a", "tenant": "t1"}})
            if (m, p) == ("GET", "/api/v1/tenant"):
                return httpx.Response(200, json={"tenancy_mode": "single", "tenant": {"id": "t1", "revision": 1}})
            if (m, p) == ("GET", "/api/v1/access-points/ap1"):
                return httpx.Response(200, json={"id": "ap1", "revision": 1, "spec": {"id": "ap1", "caller_kinds": ["user"], "subjects": {}}})
            if (m, p) == ("GET", "/ap/ap1"):
                return httpx.Response(200, json={"id": "ap1", "endpoints": [{"kind": "openai", "url": "http://x"}]})
            if (m, p) == ("GET", "/api/v1/budgets/b1/status"):
                self.assertEqual(dict(req.url.params), {"scope_key": "u:1", "model": "gpt-4o", "include_top_spenders": "true"})
                return httpx.Response(200, json=budget_status_wire)
            if (m, p) == ("GET", "/api/v1/marketplace"):
                return httpx.Response(200, json={"entries": [{"id": "e1", "plane": "model", "name": "E1"}]})
            if (m, p) == ("GET", "/api/v1/marketplace/analytics"):
                return httpx.Response(200, json={"plane": "model", "rows": [{"plane": "model", "resource_id": "e1"}]})
            if (m, p) == ("POST", "/api/v1/egress/evaluate"):
                return httpx.Response(200, json={"decision": "allow"})
            if (m, p) == ("POST", "/api/v1/egress/settle"):
                return httpx.Response(200, json={"settled": True})
            if (m, p) == ("POST", "/api/v1/mcp/connections/tc1/invoke"):
                return httpx.Response(200, json={"jsonrpc": "2.0", "id": 1, "result": {"content": [], "isError": False}})
            if (m, p) == ("POST", "/api/v1/a2a/shared/ag1/invoke"):
                return httpx.Response(200, json={"agent_id": "ag1", "version": "v1", "output": "ok"})
            if (m, p) == ("POST", "/ap/ap1/a2a/ag1"):
                return httpx.Response(200, json={"jsonrpc": "2.0", "id": 1, "result": {"ok": True}})
            if (m, p) == ("GET", "/api/v1/runs"):
                return httpx.Response(200, json={"runs": [{"run_id": "r1", "plane": "skillsplex"}], "scanned": 1, "truncated": False})
            if (m, p) == ("GET", "/api/v1/runs/r1"):
                return httpx.Response(200, json={"run_id": "r1", "plane": "skillsplex"})
            raise AssertionError(f"unexpected {m} {p}")

        async def run_async() -> None:
            raw = httpx.AsyncClient(transport=httpx.MockTransport(router), follow_redirects=False)
            async with AsyncClient("https://aiplex.invalid", "tok", http_client=raw) as ac:
                self.assertEqual((await ac.whoami()).identity.principal_id, "user:a")
                self.assertEqual((await ac.current_tenant()).tenant.id, "t1")
                self.assertEqual((await ac.get_access_point("ap1")).id, "ap1")
                self.assertEqual((await ac.get_visible_access_point("ap1")).id, "ap1")
                self.assertEqual((await ac.get_budget_status("b1", scope_key="u:1", model="gpt-4o", include_top_spenders=True)).scope_key, "u:1")
                self.assertEqual((await ac.list_marketplace(plane=Plane.MODEL)).entries[0].id, "e1")
                self.assertEqual((await ac.get_marketplace_analytics(plane=Plane.MODEL)).rows[0].resource_id, "e1")
                self.assertEqual((await ac.evaluate_egress(EgressEvaluateRequest(proxy_id="p", destination_host="h", destination_path="/", method="POST", wire_format="openai-chat"))).decision, "allow")
                self.assertTrue((await ac.settle_egress(EgressSettleRequest(reservation_id="r", http_status=200))).settled)
                self.assertFalse((await ac.call_connection_tool("tc1", "ping")).is_error)
                self.assertEqual((await ac.invoke_shared_agent("ag1", SharedAgentInvokeInput(input="hi"))).output, "ok")
                self.assertTrue((await ac.call_a2a_gateway("ap1", "ag1")).result["ok"])
                self.assertEqual((await ac.list_runs()).runs[0].plane, "skillsplex")
                self.assertEqual((await ac.get_run("r1")).run_id, "r1")

        asyncio.run(run_async())

    def test_egress_unit3_transform_response_text_and_stepup_parity(self) -> None:
        seen_settle_payloads: list[dict[str, Any]] = []

        def router(req: httpx.Request) -> httpx.Response:
            if req.url.path == "/api/v1/egress/evaluate":
                return httpx.Response(
                    200,
                    json={
                        "decision": "require_approval",
                        "code": "APPROVAL_REQUIRED",
                        "elevation_id": "elv-py-1",
                        "www_authenticate": 'Bearer error="insufficient_user_authentication", elevation_id="elv-py-1"',
                        "transformed_body": {"messages": [{"role": "user", "content": "[REDACTED]"}]},
                    },
                )
            if req.url.path == "/api/v1/egress/settle":
                seen_settle_payloads.append(json.loads(req.content.decode("utf-8")))
                return httpx.Response(
                    200,
                    json={
                        "settled": True,
                        "decision": "deny",
                        "hook_decision": "deny",
                        "transformed_text": 'data: {"delta":"[REDACTED]"}\n\n',
                        "transformed_body": {"output": "redacted"},
                    },
                )
            raise AssertionError(f"unexpected {req.method} {req.url.path}")

        raw = httpx.Client(transport=httpx.MockTransport(router), follow_redirects=False)
        with Client("https://aiplex.invalid", "tok", http_client=raw) as c:
            ev = c.evaluate_egress(
                EgressEvaluateRequest(
                    proxy_id="swp-1",
                    destination_host="api.openai.com",
                    destination_path="/v1/chat/completions",
                    method="POST",
                    wire_format="openai-chat",
                )
            )
            self.assertEqual(ev.decision, "require_approval")
            self.assertEqual(ev.elevation_id, "elv-py-1")
            self.assertEqual(
                ev.www_authenticate,
                'Bearer error="insufficient_user_authentication", elevation_id="elv-py-1"',
            )
            self.assertEqual(ev.transformed_body, {"messages": [{"role": "user", "content": "[REDACTED]"}]})

            stl = c.settle_egress(
                EgressSettleRequest(
                    reservation_id="res-py-1",
                    http_status=200,
                    response_content_type="text/event-stream",
                    response_text='data: {"delta":"secret"}\n\n',
                )
            )
            self.assertEqual(seen_settle_payloads[0]["response_text"], 'data: {"delta":"secret"}\n\n')
            self.assertTrue(stl.settled)
            self.assertEqual(stl.decision, "deny")
            self.assertEqual(stl.transformed_text, 'data: {"delta":"[REDACTED]"}\n\n')
            self.assertEqual(stl.transformed_body, {"output": "redacted"})


if __name__ == "__main__":
    unittest.main()
