"""Tests for audit checkpoints, JIT approvals, MemPlex, and workspace attestations."""

from __future__ import annotations

import asyncio
import json
import unittest

import httpx

from aiplex import (
    AccessPointSpec,
    AsyncClient,
    Client,
    CreateAttestationRequest,
    CreateMemoryNamespaceRequest,
    Plane,
    PutMemoryEntryRequest,
    SandboxPosture,
    SearchMemoryRequest,
    UsagePlane,
    WorkspaceSnapshot,
)


class TestTrustConsentMemPlexAndAttestations(unittest.TestCase):
    def test_plane_enums_and_access_point_memory_namespaces(self) -> None:
        self.assertEqual(Plane.MEMORY.value, "memory")
        self.assertEqual(UsagePlane.MEMPLEX.value, "memplex")
        ap = AccessPointSpec.from_wire(
            {
                "id": "team-ap",
                "models": [{"name": "gpt-4o", "surface_ref": "openai", "native_model": "gpt-4o"}],
                "memory_namespaces": ["dev-team-notes"],
            }
        )
        self.assertEqual(ap.memory_namespaces, ["dev-team-notes"])
        self.assertEqual(ap.to_wire()["memory_namespaces"], ["dev-team-notes"])

    def test_sync_and_async_clients(self) -> None:
        seen: list[tuple[str, str, dict[str, str]]] = []

        def handler(req: httpx.Request) -> httpx.Response:
            seen.append((req.method, str(req.url), {k.lower(): v for k, v in req.headers.items()}))
            path = req.url.path
            if (req.method, path) == ("GET", "/api/v1/audit/checkpoint"):
                return httpx.Response(
                    200,
                    json={
                        "tenant_id": "acme",
                        "key_id": "k1",
                        "algorithm": "Ed25519",
                        "chain_seq": 3,
                        "head_hash": "sha256:abc",
                        "event_count": 3,
                        "signature": "sig",
                    },
                )
            if (req.method, path) == ("GET", "/api/v1/approvals"):
                return httpx.Response(
                    200,
                    json={
                        "approvals": [
                            {
                                "id": "elev_1",
                                "tenant_id": "acme",
                                "plane": "tool",
                                "status": "pending",
                                "policy_context_hash": "sha256:" + "b" * 64,
                                "approver_requirements": [
                                    {
                                        "policy_id": "p1",
                                        "rule_id": "r1",
                                        "approver_roles": ["admin"],
                                        "approver_groups": ["secops"],
                                    }
                                ],
                            }
                        ]
                    },
                )
            if (req.method, path) == ("POST", "/api/v1/approvals/elev_1/approve"):
                body = json.loads(req.content)
                return httpx.Response(
                    200,
                    json={"id": "elev_1", "tenant_id": "acme", "plane": "tool", "status": "approved", "decision_reason": body.get("reason")},
                )
            if (req.method, path) == ("POST", "/api/v1/memory/namespaces"):
                return httpx.Response(
                    201,
                    json={"id": "team-notes", "tenant_id": "acme", "visibility": "tenant", "max_entries": 100, "max_value_bytes": 4096, "max_ttl_seconds": 3600, "revision": 1},
                )
            if (req.method, path) == ("GET", "/api/v1/memory/namespaces"):
                return httpx.Response(
                    200,
                    json={"namespaces": [{"id": "team-notes", "visibility": "tenant", "max_entries": 100, "max_value_bytes": 4096, "max_ttl_seconds": 3600, "revision": 1}]},
                )
            if (req.method, path) == ("PUT", "/api/v1/memory/namespaces/team-notes/entries/runbook/deploy"):
                return httpx.Response(
                    200,
                    json={"namespace": "team-notes", "key": "runbook/deploy", "text": "hello", "revision": 2},
                )
            if (req.method, path) == ("GET", "/api/v1/memory/namespaces/team-notes/entries"):
                return httpx.Response(
                    200,
                    json={"entries": [{"namespace": "team-notes", "key": "runbook/deploy", "text": "hello", "revision": 2}]},
                )
            if (req.method, path) == ("POST", "/api/v1/memory/namespaces/team-notes/search"):
                return httpx.Response(
                    200,
                    json={"results": [{"score": 0.95, "entry": {"namespace": "team-notes", "key": "runbook/deploy", "text": "hello", "revision": 2}}]},
                )
            if (req.method, path) == ("DELETE", "/api/v1/memory/namespaces/team-notes/entries/runbook/deploy"):
                return httpx.Response(204)
            if (req.method, path) == ("POST", "/api/v1/attestations"):
                return httpx.Response(
                    201,
                    json={
                        "id": "att_1",
                        "tenant_id": "acme",
                        "run_id": "run-1",
                        "workspace": {"before_tree_hash": "sha256:" + "a" * 64},
                        "sandbox": {"runtime": "bwrap", "isolation_level": "kernel", "network_policy": "deny_all"},
                        "signature_status": "unverified",
                    },
                )
            if (req.method, path) == ("GET", "/api/v1/attestations"):
                return httpx.Response(
                    200,
                    json={
                        "attestations": [
                            {
                                "id": "att_1",
                                "tenant_id": "acme",
                                "run_id": "run-1",
                                "workspace": {},
                                "sandbox": {},
                                "signature_status": "unverified",
                            }
                        ]
                    },
                )
            raise AssertionError(f"unexpected {req.method} {req.url}")

        with httpx.Client(transport=httpx.MockTransport(handler)) as transport:
            c = Client("https://aiplex.invalid", "tok", http_client=transport)
            cp = c.get_audit_checkpoint()
            self.assertEqual(cp.head_hash, "sha256:abc")

            apps = c.list_approvals(status="pending", plane="tool", limit=10)
            self.assertEqual(apps[0].id, "elev_1")
            self.assertEqual(apps[0].policy_context_hash, "sha256:" + "b" * 64)
            self.assertEqual(apps[0].approver_requirements[0].policy_id, "p1")
            self.assertEqual(apps[0].approver_requirements[0].approver_groups, ["secops"])
            decided = c.approve_request("elev_1", "INC-7")
            self.assertEqual(decided.decision_reason, "INC-7")

            ns = c.create_memory_namespace(CreateMemoryNamespaceRequest(id="team-notes", visibility="tenant"))
            self.assertEqual(ns.revision, 1)
            listed = c.list_memory_namespaces(tags={"env": "prod"})
            self.assertEqual(len(listed), 1)
            self.assertIn("tags=env%3Dprod", seen[-1][1])

            entry = c.put_memory_entry("team-notes", "runbook/deploy", PutMemoryEntryRequest(text="hello"), expected_revision=1)
            self.assertEqual(entry.revision, 2)
            self.assertEqual(seen[-1][2].get("if-match"), "1")

            hits = c.search_memory("team-notes", SearchMemoryRequest(query="hello", limit=5))
            self.assertEqual(hits[0].score, 0.95)
            c.delete_memory_entry("team-notes", "runbook/deploy", expected_revision=2)

            att = c.create_attestation(
                CreateAttestationRequest(
                    run_id="run-1",
                    workspace=WorkspaceSnapshot(before_tree_hash="sha256:" + "a" * 64),
                    sandbox=SandboxPosture(runtime="bwrap", isolation_level="kernel", network_policy="deny_all"),
                )
            )
            self.assertIsNone(att.workspace.changed_files)
            self.assertIsNone(att.sandbox.seccomp_enforced)

        async def run_async() -> None:
            async with httpx.AsyncClient(transport=httpx.MockTransport(handler)) as raw:
                ac = AsyncClient("https://aiplex.invalid", "tok", http_client=raw)
                self.assertEqual((await ac.get_audit_checkpoint()).head_hash, "sha256:abc")
                self.assertEqual((await ac.list_approvals())[0].id, "elev_1")
                self.assertEqual((await ac.list_memory_entries("team-notes")).entries[0].key, "runbook/deploy")
                self.assertEqual((await ac.list_attestations())[0].id, "att_1")

        asyncio.run(run_async())

    def test_memory_key_validation(self) -> None:
        with httpx.Client(transport=httpx.MockTransport(lambda _r: httpx.Response(500))) as transport:
            c = Client("https://aiplex.invalid", "tok", http_client=transport)
            for bad in ("", "/leading", "trailing/", "a/../b", "a\\b"):
                with self.assertRaises(ValueError):
                    c.get_memory_entry("team-notes", bad)


if __name__ == "__main__":
    unittest.main()
