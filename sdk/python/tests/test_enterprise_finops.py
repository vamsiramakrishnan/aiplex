import asyncio
import json
from dataclasses import fields
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

import httpx
import pytest
from aiplex import (
    AccessPointModel,
    AccessPointModelCapabilities,
    AccessPointSpec,
    AiplexError,
    AsyncClient,
    Budget,
    BulkAdjustmentItem,
    BulkAdjustmentRequest,
    BulkLicensedSeatsRequest,
    Client,
    ContractDiscount,
    CreateTopUpRequestBody,
    DecideTopUpRequestBody,
    EgressEvaluateResponse,
    LicensedSeat,
    MDMRenderRequest,
    ProductivityReportRequest,
    TenantSpec,
    UsageFilter,
    UsageRecord,
    UsageSummaryGroup,
)

ROOT = Path(__file__).resolve().parents[3]
SCHEMA = json.loads((ROOT / "schemas/control-plane/openapi.json").read_text())


def _summary_group_wire(**overrides):
    base = {
        "key": {"billing_tier": "batch"},
        "labels": {},
        "bucket_start": None,
        "records": 4,
        "requests": 4,
        "errors": 0,
        "denied": 0,
        "unknown_status": 0,
        "distinct_principals": 1,
        "distinct_workforce_users": 1,
        "distinct_actors": 1,
        "unknown_usage_records": 0,
        "unknown_cost_records": 0,
        "tokens": {"input": 1000, "output": 200},
        "tokens_unknown": {},
        "cost": [],
        "cached_response_records": 0,
    }
    base.update(overrides)
    return base


def test_enterprise_wire_model_field_parity_and_canonical_guards():
    schemas = SCHEMA["components"]["schemas"]
    assert AccessPointModel._keys == set(
        schemas["AccessPoint"]["properties"]["models"]["items"]["properties"]
    )
    assert AccessPointModelCapabilities._keys == set(
        schemas["AccessPoint"]["properties"]["models"]["items"]["properties"]["capabilities"]["properties"]
    )
    assert {v[0] for v in Budget._FIELDS.values()} == set(schemas["Budget"]["properties"])
    assert {v[0] for v in TenantSpec._FIELDS.values()} == set(schemas["TenantSpec"]["properties"])
    assert {v[0] for v in MDMRenderRequest._FIELDS.values()} == set(schemas["MDMRenderRequest"]["properties"])
    assert {v[0] for v in ContractDiscount._FIELDS.values()} == set(schemas["ContractDiscount"]["properties"])
    assert {v[0] for v in LicensedSeat._FIELDS.values()} == set(schemas["LicensedSeat"]["properties"])
    assert {v[0] for v in BulkLicensedSeatsRequest._FIELDS.values()} == set(
        schemas["BulkLicensedSeatsRequest"]["properties"]
    )
    assert {v[0] for v in BulkAdjustmentRequest._FIELDS.values()} == set(
        schemas["BulkAdjustmentRequest"]["properties"]
    )
    assert {v[0] for v in BulkAdjustmentItem._FIELDS.values()} == set(
        schemas["BulkAdjustmentRequest"]["properties"]["items"]["items"]["properties"]
    )
    assert {v[0] for v in CreateTopUpRequestBody._FIELDS.values()} == set(
        schemas["CreateTopUpRequestBody"]["properties"]
    )
    assert {v[0] for v in DecideTopUpRequestBody._FIELDS.values()} == set(
        schemas["DecideTopUpRequestBody"]["properties"]
    )
    assert {v[0] for v in ProductivityReportRequest._FIELDS.values()} == set(
        schemas["ProductivityReportRequest"]["properties"]
    )

    budget = Budget.from_wire(
        {
            "id": "eng-usd",
            "limit": {"unit": "usd", "amount": "500.00"},
            "window": {"kind": "calendar", "unit": "month"},
            "metering_basis": "net",
        }
    )
    assert budget.metering_basis == "net"
    assert budget.to_wire()["metering_basis"] == "net"

    with pytest.raises(AiplexError, match="canonical spelling"):
        Budget.from_wire({"id": "b", "metering_basis": "net", "Metering_basis": "gross"})

    with pytest.raises(AiplexError, match="canonical spelling"):
        AccessPointSpec.from_wire(
            {
                "id": "ap",
                "models": [
                    {
                        "name": "m1",
                        "surface_ref": "s1",
                        "capabilities": {"input_token_limit": 100, "Input_token_limit": 200},
                    }
                ],
            }
        )

    ap_with_caps = AccessPointSpec.from_wire(
        {
            "id": "ap-1",
            "models": [
                {
                    "name": "gemini-2.5-pro",
                    "surface_ref": "vertex",
                    "capabilities": {
                        "input_token_limit": 1048576,
                        "output_token_limit": 65536,
                        "thinking_supported": True,
                        "default_tier": "pro",
                    },
                }
            ],
        }
    )
    caps = ap_with_caps.models[0].capabilities
    assert caps is not None
    assert caps.input_token_limit == 1048576
    assert caps.thinking_supported is True
    assert ap_with_caps.to_wire()["models"][0]["capabilities"]["default_tier"] == "pro"

    ap_without_caps = AccessPointSpec.from_wire({"id": "ap-2", "models": [{"name": "gpt-4o", "surface_ref": "openai"}]})
    assert ap_without_caps.models[0].capabilities is None
    assert "capabilities" not in ap_without_caps.to_wire()["models"][0]


def test_usage_record_summary_and_platform_finops_fields():
    schemas = SCHEMA["components"]["schemas"]
    assert set(schemas["UsageRecord"]["properties"]) <= {f.name for f in fields(UsageRecord)}

    rec = UsageRecord.from_wire(
        {
            "id": "u-1",
            "billing_tier": "batch",
            "workflow_loop": "ci",
            "actor_origin": "harness",
            "gross_cost_usd": "1.25",
            "net_cost_usd": "1.00",
            "discount_id": "ent-2026",
            "discount_pct": "20",
            "productivity": {
                "tool_calls_accepted": 5,
                "tool_calls_modified": 1,
                "tool_calls_rejected": 0,
                "pr_correlation_id": "org/repo#42",
                "pr_state": "merged",
            },
        }
    )
    assert rec.billing_tier == "batch"
    assert rec.gross_cost_usd == "1.25"
    assert rec.net_cost_usd == "1.00"
    assert rec.discount_id == "ent-2026"
    assert rec.productivity is not None
    assert rec.productivity.tool_calls_accepted == 5
    assert rec.productivity.pr_correlation_id == "org/repo#42"

    unknown_rec = UsageRecord.from_wire({"id": "u-unknown"})
    assert unknown_rec.gross_cost_usd is None
    assert unknown_rec.net_cost_usd is None
    assert unknown_rec.discount_pct is None
    assert unknown_rec.productivity is None

    grp = UsageSummaryGroup.from_wire(
        _summary_group_wire(
            gross_cost_usd="10.00",
            net_cost_usd="8.00",
            unknown_gross_cost_records=2,
            unknown_net_cost_records=2,
            productivity={
                "tool_calls_accepted": 8,
                "tool_calls_modified": 2,
                "tool_calls_rejected": 0,
                "pr_correlated_events": 1,
                "tool_acceptance_rate": None,
            },
        )
    )
    assert grp.unknown_gross_cost_records == 2
    assert grp.unknown_net_cost_records == 2
    assert grp.productivity is not None
    assert grp.productivity.tool_acceptance_rate is None

    mdm_req = MDMRenderRequest(
        access_point_id="ap-1",
        base_url="https://aiplex.invalid",
        mdm_target="jamf",
        os="macos",
        clients=["claude-code"],
        model_tiers={"flash_lite": "mock-gpt-mini"},
    )
    assert mdm_req.to_wire()["model_tiers"] == {"flash_lite": "mock-gpt-mini"}

    tenant = TenantSpec(id="acme", display_name="Acme", self_service_topup_url="https://aiplex.invalid/me/top-up-requests")
    assert tenant.to_wire()["self_service_topup_url"] == "https://aiplex.invalid/me/top-up-requests"

    egress = EgressEvaluateResponse.from_wire(
        {"decision": "deny", "self_service_top_up_url": "https://aiplex.invalid/me/top-up-requests"}
    )
    assert egress.self_service_top_up_url == "https://aiplex.invalid/me/top-up-requests"


def _enterprise_transport_handler(recorded: list[httpx.Request]):
    def handle(request: httpx.Request) -> httpx.Response:
        recorded.append(request)
        path = request.url.path
        if path == "/api/v1/budgets/b1/adjustments:bulk":
            return httpx.Response(
                200,
                json={
                    "id": "batch-1",
                    "budget_id": "b1",
                    "idempotency_key": "ik-1",
                    "request_sha256": "sha",
                    "created_at": "2026-12-01T00:00:00Z",
                    "total": 1,
                    "applied": 1,
                    "failed": 0,
                    "results": [{"row": 0, "scope_key": "user:alice", "status": "applied"}],
                },
            )
        if path == "/api/v1/me/budgets":
            return httpx.Response(
                200,
                json={
                    "principal_id": "alice",
                    "as_of": "2026-12-01T00:00:00Z",
                    "budgets": [
                        {
                            "id": "b1",
                            "tier_category": "org",
                            "unit": "usd",
                            "counters": "active",
                            "limit": None,
                            "spent": "5.00",
                            "held": None,
                            "remaining": None,
                            "can_request_top_up": True,
                        }
                    ],
                    "summary": None,
                },
            )
        if path == "/api/v1/me/usage":
            return httpx.Response(
                200,
                json={
                    "principal_id": "alice",
                    "bucket": "day",
                    "by_model": None,
                    "by_billing_tier": [_summary_group_wire()],
                    "by_workflow_loop": None,
                    "by_window": None,
                    "totals": _summary_group_wire(key={}),
                    "records_scanned": 4,
                    "truncated": False,
                    "completeness": {"complete": True, "known_write_failures": 0},
                },
            )
        if path in {"/api/v1/me/top-up-requests", "/api/v1/top-up-requests"}:
            if request.method == "GET":
                return httpx.Response(200, json={"top_up_requests": None})
            return httpx.Response(
                201,
                json={
                    "id": "tu-1",
                    "tenant_id": "t1",
                    "budget_id": "b1",
                    "scope_key": "user:alice",
                    "principal_id": "alice",
                    "unit": "usd",
                    "requested_amount": "25.00",
                    "justification": "sprint",
                    "status": "pending",
                    "created_at": "2026-12-01T00:00:00Z",
                    "updated_at": "2026-12-01T00:00:00Z",
                    "expires_at": "2026-12-08T00:00:00Z",
                },
            )
        if path in {"/api/v1/top-up-requests/tu-1", "/api/v1/top-up-requests/tu-1/decide"}:
            return httpx.Response(
                200,
                json={
                    "id": "tu-1",
                    "tenant_id": "t1",
                    "budget_id": "b1",
                    "scope_key": "user:alice",
                    "principal_id": "alice",
                    "unit": "usd",
                    "requested_amount": "25.00",
                    "approved_amount": "20.00",
                    "justification": "sprint",
                    "status": "approved",
                    "created_at": "2026-12-01T00:00:00Z",
                    "updated_at": "2026-12-01T01:00:00Z",
                    "expires_at": "2026-12-08T00:00:00Z",
                },
            )
        if path == "/api/v1/usage/summary":
            return httpx.Response(
                200,
                json={
                    "group_by": ["billing_tier", "workflow_loop", "actor_origin"],
                    "groups": [_summary_group_wire()],
                    "records_scanned": 4,
                    "truncated": False,
                },
            )
        if path == "/api/v1/usage/export":
            fmt = request.url.params.get("format")
            if fmt == "csv":
                return httpx.Response(
                    200,
                    text="principal_id,gross_cost_usd,net_cost_usd\nalice,1.50,1.20\n",
                    headers={"Content-Type": "text/csv"},
                )
            if fmt == "jsonl":
                return httpx.Response(
                    200,
                    text='{"principal_id":"alice"}\n{"principal_id":"bob"}\n',
                    headers={"Content-Type": "application/x-ndjson"},
                )
            return httpx.Response(400, json={"code": "INVALID_EXPORT", "message": "bad export params"})
        if path == "/api/v1/usage/productivity":
            return httpx.Response(
                201,
                json={
                    "id": "rec-prod",
                    "productivity": {"tool_calls_accepted": 7, "pr_correlation_id": "org/repo#9", "pr_state": "merged"},
                },
            )
        if path == "/api/v1/usage/discounts" and request.method == "GET":
            return httpx.Response(200, content=b"null", headers={"Content-Type": "application/json"})
        if path.startswith("/api/v1/usage/discounts/"):
            if request.method == "DELETE":
                return httpx.Response(204)
            return httpx.Response(
                200,
                json={
                    "id": "disc-1",
                    "revision": 2,
                    "spec": {"id": "disc-1", "effective_from": "2026-01-01T00:00:00Z", "discount_pct": "12.5"},
                },
            )
        if path == "/api/v1/usage/licensed-seats" and request.method == "GET":
            return httpx.Response(200, content=b"null", headers={"Content-Type": "application/json"})
        if path == "/api/v1/usage/licensed-seats" and request.method == "PUT":
            return httpx.Response(200, json={"total": 2, "created": 1, "updated": 1, "failed": 0, "errors": None})
        if path.startswith("/api/v1/usage/licensed-seats/"):
            if request.method == "DELETE":
                return httpx.Response(204)
            return httpx.Response(
                200,
                json={
                    "id": "alice",
                    "revision": 4,
                    "spec": {"principal_id": "alice", "active": True, "license_tier": "enterprise"},
                },
            )
        return httpx.Response(404, json={"code": "NOT_FOUND", "message": "not found"})

    return handle


def test_sync_enterprise_finops_methods_export_and_guards():
    recorded: list[httpx.Request] = []
    with httpx.Client(transport=httpx.MockTransport(_enterprise_transport_handler(recorded))) as transport:
        client = Client("https://aiplex.invalid", "tok", http_client=transport)

        summary = client.usage_summary(
            UsageFilter(billing_tier="batch", workflow_loop="ci", actor_origin="harness"),
            group_by=("billing_tier", "workflow_loop", "actor_origin"),
        )
        assert len(summary.groups) == 1
        sum_qs = parse_qs(urlsplit(str(recorded[-1].url)).query)
        assert sum_qs["billing_tier"] == ["batch"]
        assert sum_qs["workflow_loop"] == ["ci"]
        assert sum_qs["actor_origin"] == ["harness"]
        assert sum_qs["group_by"] == ["billing_tier,workflow_loop,actor_origin"]

        bulk = client.bulk_budget_adjustments(
            "b1",
            BulkAdjustmentRequest(
                idempotency_key="ik-1",
                mode="top_up",
                unit="usd",
                items=[BulkAdjustmentItem(scope_key="user:alice", amount="10.00")],
            ),
        )
        assert bulk.applied == 1

        my_budgets = client.my_budgets()
        assert my_budgets.summary == []
        assert my_budgets.budgets[0].remaining is None

        my_usage = client.my_usage(
            principal_id="alice",
            bucket="day",
            billing_tier="batch",
            workflow_loop="ci",
            merge_sources=False,
        )
        assert my_usage.by_model == []
        assert len(my_usage.by_billing_tier) == 1
        assert recorded[-1].url.params["merge_sources"] == "false"

        assert client.list_my_top_up_requests(status="pending", limit=5).top_up_requests == []
        created = client.create_my_top_up_request(
            CreateTopUpRequestBody(budget_id="b1", requested_amount="25.00", justification="sprint")
        )
        assert created.status == "pending"
        assert client.list_top_up_requests(budget_id="b1").top_up_requests == []
        assert client.get_top_up_request("tu-1").status == "approved"
        assert client.decide_top_up_request("tu-1", DecideTopUpRequestBody(decision="approve", approved_amount="20.00")).approved_amount == "20.00"

        csv_out = client.export_usage(
            UsageFilter(billing_tier="batch", workflow_loop="ci", actor_origin="harness", tags={"env": "prod"}),
            format="csv",
            group="summary",
            by=("billing_tier", "tag:env"),
            bucket="day",
            merge_sources=False,
            include_zero_usage_seats=True,
            tags={"team": "platform"},
        )
        assert csv_out == "principal_id,gross_cost_usd,net_cost_usd\nalice,1.50,1.20\n"
        exp_params = recorded[-1].url.params
        assert exp_params["tag.env"] == "prod"
        assert exp_params["tag.team"] == "platform"
        assert exp_params["merge_sources"] == "false"
        assert exp_params["include_zero_usage_seats"] == "true"

        jsonl_out = client.export_usage(format="jsonl", group_by=("model_id",))
        assert jsonl_out == '{"principal_id":"alice"}\n{"principal_id":"bob"}\n'

        with pytest.raises(ValueError, match="format"):
            client.export_usage(format="parquet")
        with pytest.raises(ValueError, match="conflicting"):
            client.export_usage(group_by=("model_id",), by=("provider",))
        with pytest.raises(AiplexError) as err:
            client.export_usage()
        assert err.value.code == "INVALID_EXPORT"

        prod = client.record_usage_productivity(
            ProductivityReportRequest(client_request_id="cr-1", tool_calls_accepted=7)
        )
        assert prod.productivity is not None
        assert prod.productivity.tool_calls_accepted == 7

        assert client.list_contract_discounts() == []
        d1 = client.put_contract_discount(
            ContractDiscount(id="disc-1", effective_from="2026-01-01T00:00:00Z", discount_pct="12.5")
        )
        assert d1.revision == 2
        assert recorded[-1].headers["If-Match"] == "0"
        client.put_contract_discount(
            "disc-1",
            ContractDiscount(id="disc-1", effective_from="2026-01-01T00:00:00Z", discount_pct="12.5"),
            2,
        )
        assert recorded[-1].headers["If-Match"] == "2"
        assert client.get_contract_discount("disc-1").id == "disc-1"
        client.delete_contract_discount("disc-1", 2)
        assert recorded[-1].headers["If-Match"] == "2"

        assert client.list_licensed_seats(active=False) == []
        assert recorded[-1].url.params["active"] == "false"
        bulk_seats = client.bulk_put_licensed_seats(
            BulkLicensedSeatsRequest(seats=[LicensedSeat(principal_id="alice", active=True)])
        )
        assert bulk_seats.created == 1
        assert "if-match" not in {k.lower() for k in recorded[-1].headers}
        seat = client.put_licensed_seat("alice", LicensedSeat(principal_id="alice", active=True))
        assert seat.spec.principal_id == "alice"
        assert recorded[-1].headers["If-Match"] == "0"
        assert client.get_licensed_seat("alice").revision == 4
        client.delete_licensed_seat("alice", 4)
        assert recorded[-1].headers["If-Match"] == "4"


def test_async_enterprise_finops_methods_match_sync():
    async def run() -> None:
        recorded: list[httpx.Request] = []
        handler = _enterprise_transport_handler(recorded)

        async def async_handler(request: httpx.Request) -> httpx.Response:
            return handler(request)

        async with httpx.AsyncClient(transport=httpx.MockTransport(async_handler)) as transport:
            client = AsyncClient("https://aiplex.invalid", "tok", http_client=transport)
            bulk = await client.bulk_budget_adjustments(
                "b1",
                {"idempotency_key": "ik-1", "mode": "top_up", "unit": "usd", "items": [{"scope_key": "user:alice", "amount": "10.00"}]},
            )
            assert bulk.applied == 1
            assert (await client.my_budgets()).budgets[0].id == "b1"
            assert (await client.my_usage(merge_sources=False)).by_billing_tier[0].records == 4
            assert (await client.list_my_top_up_requests()).top_up_requests == []
            assert (await client.create_my_top_up_request({"budget_id": "b1", "requested_amount": "25.00", "justification": "sprint"})).status == "pending"
            assert (await client.list_top_up_requests()).top_up_requests == []
            assert (await client.get_top_up_request("tu-1")).status == "approved"
            assert (await client.decide_top_up_request("tu-1", {"decision": "approve"})).approved_amount == "20.00"
            csv_out = await client.export_usage(UsageFilter(tags={"env": "prod"}), format="csv")
            assert csv_out.startswith("principal_id,gross_cost_usd")
            assert (await client.record_usage_productivity({"client_request_id": "cr-1", "tool_calls_accepted": 7})).productivity.tool_calls_accepted == 7
            assert await client.list_contract_discounts() == []
            assert (await client.put_contract_discount({"id": "disc-1", "effective_from": "2026-01-01T00:00:00Z", "discount_pct": "12.5"})).revision == 2
            assert (await client.get_contract_discount("disc-1")).id == "disc-1"
            await client.delete_contract_discount("disc-1", 2)
            assert await client.list_licensed_seats(active=True) == []
            assert (await client.bulk_put_licensed_seats({"seats": []})).created == 1
            assert (await client.put_licensed_seat("alice", {"principal_id": "alice", "active": True})).spec.principal_id == "alice"
            assert (await client.get_licensed_seat("alice")).revision == 4
            await client.delete_licensed_seat("alice", 4)

    asyncio.run(run())
