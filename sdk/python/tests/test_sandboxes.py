import asyncio
import json

import httpx
import pytest

from aiplex import (
    AiplexError,
    AsyncClient,
    Client,
    SandboxLease,
    SandboxPolicy,
    SandboxReceipt,
    SandboxRequest,
)

POLICY = SandboxPolicy(1, 500, 512, 60, ["local"], max_storage_mib=4096)
LEASE = {
    "actor": "scheduler",
    "state": "settled",
    "policy_revision": 1,
    "reserved_at": "2026-05-01T00:00:00Z",
    "expires_at": "2026-05-01T00:01:00Z",
    "id": "lease-1",
    "generation": 9007199254740993,
    "receipt": {"id": "r1", "outcome": "destroyed", "runtime_id": "rt1", "cpu_millis_seconds": 0},
}


def test_sandbox_policy_and_usage():
    def respond(request):
        if request.method == "PUT":
            assert request.headers["If-Match"] == "0"
            assert json.loads(request.content) == POLICY.to_wire()
            return httpx.Response(200, json={**POLICY.to_wire(), "revision": 1})
        assert request.url.path.endswith("/leases/lease-1")
        return httpx.Response(200, json=LEASE)

    with httpx.Client(transport=httpx.MockTransport(respond)) as transport:
        client = Client("https://aiplex.invalid", "session", http_client=transport)
        created = client.put_sandbox_policy(POLICY, 0)
        assert created.revision == 1
        assert created.max_storage_mib == 4096
        with pytest.raises(ValueError, match="revision"):
            client.put_sandbox_policy(created, 0)
        with pytest.raises(ValueError):
            client.get_sandbox_lease("..")
        lease = client.get_sandbox_lease("lease-1")
        assert lease.storage_mib is None
        assert lease.receipt.cpu_millis_seconds == 0
        assert lease.receipt.storage_bytes_seconds is None
        with pytest.raises(AiplexError):
            SandboxLease.from_wire({**LEASE, "generation": True})


def test_reserved_storage_is_independent_of_unknown_usage():
    def respond(request):
        assert json.loads(request.content) == {
            "attempt_id": "build", "storage_mib": 1024, "parent_id": "parent", "parent_generation": 4
        }
        return httpx.Response(200, json={**LEASE, **json.loads(request.content)})

    with httpx.Client(transport=httpx.MockTransport(respond)) as transport:
        client = Client("https://aiplex.invalid", "session", http_client=transport)
        request = SandboxRequest(attempt_id="build", storage_mib=1024, parent_id="parent", parent_generation=4)
        reserved = client.reserve_sandbox(request)
        assert reserved.storage_mib == 1024
        assert reserved.parent_generation == 4
        assert reserved.receipt.storage_bytes_seconds is None


def test_async_sandbox_receipt_preserves_generation_and_missing_measurements():
    async def respond(request):
        assert json.loads(request.content) == {k: LEASE[k] for k in ("id", "generation", "receipt")}
        return httpx.Response(200, json=LEASE)

    async def run():
        async with httpx.AsyncClient(transport=httpx.MockTransport(respond)) as transport:
            client = AsyncClient("https://aiplex.invalid", "session", http_client=transport)
            receipt = SandboxReceipt("r1", "destroyed", runtime_id="rt1", cpu_millis_seconds=0)
            req = SandboxRequest(id="lease-1", generation=LEASE["generation"], receipt=receipt)
            result = await client.settle_sandbox(req)
            assert result.receipt == receipt
            assert result.generation == req.generation

    asyncio.run(run())
