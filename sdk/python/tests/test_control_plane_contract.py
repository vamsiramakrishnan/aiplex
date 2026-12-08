import json
from dataclasses import fields, replace
from pathlib import Path
from urllib.parse import quote, urlsplit

import httpx
import pytest
from aiplex import (
    AccessPointSpec,
    AccessPolicy,
    AccessPolicyExplainRequest,
    AccessPolicyGroupRef,
    AccessPolicyProjectRequest,
    AccessPolicyScope,
    AccessPolicyTestRequest,
    AiplexError,
    Budget,
    BudgetMembers,
    BudgetPreviewRequest,
    BudgetPreviewSubject,
    BudgetWindow,
    BudgetWindowSpec,
    CapabilityList,
    Client,
    UsageFilter,
    UsageRecord,
)

ROOT = Path(__file__).resolve().parents[3]
SCHEMA = json.loads((ROOT / "schemas/control-plane/openapi.json").read_text())


def test_all_current_access_point_budget_and_filter_fields_are_exposed():
    schemas = SCHEMA["components"]["schemas"]
    assert AccessPointSpec._keys == set(schemas["AccessPoint"]["properties"])
    assert {v[0] for v in Budget._FIELDS.values()} == set(schemas["Budget"]["properties"])
    assert {v[0] for v in BudgetWindow._FIELDS.values()} == set(schemas["Budget"]["properties"]["window"]["properties"])
    assert {v[0] for v in BudgetMembers._FIELDS.values()} == set(schemas["Budget"]["properties"]["members"]["properties"])
    values = {key: (False if key == "batch" else {"experiment": "baseline"} if key == "tags" else "value") for key in schemas["UsageFilter"]["properties"]}
    values["skill_name"] = values.pop("skill")
    query = UsageFilter(**values).to_query()
    assert set(query) == (set(schemas["UsageFilter"]["properties"]) - {"tags"}) | {"tag.experiment"}
    assert query["batch"] == "false"
    for path in SCHEMA["paths"].values():
        for operation in path.values():
            name = operation["x-aiplex-clients"].get("python")
            if name is None:
                # Fleet convenience methods have not landed; test_fleet_contract.py covers them.
                assert "Fleet" in operation["operationId"]
                continue
            assert callable(getattr(Client, name))


@pytest.mark.parametrize("name", ["budget", "budget-windows"])
def test_budget_wire_roundtrip_and_explicit_edits(name):
    wire = json.loads((ROOT / f"schemas/control-plane/testdata/{name}.json").read_text())
    wire["future"] = {"integer": 9007199254740993, "unknown": None, "empty": []}
    budget = Budget.from_wire(wire)
    assert budget.to_wire() == wire
    assert replace(budget, display_name="Renamed").to_wire() == {**wire, "display_name": "Renamed"}
    if budget.members:
        edited = replace(budget, members=replace(budget.members, projects=[]))
        assert edited.to_wire()["members"]["projects"] == []


def test_resource_pages_and_capabilities_have_explicit_shapes():
    requests = []
    def handle(request):
        requests.append(request)
        if request.url.path == "/api/v1/modules/capabilities":
            return httpx.Response(200, json={"capabilities": []})
        return httpx.Response(200, json={"records": [], "next_cursor": "opaque", "scanned": 12})
    with httpx.Client(transport=httpx.MockTransport(handle)) as transport:
        client = Client("https://aiplex.invalid", "test-session", http_client=transport)
        assert client.list_access_points_page().next_cursor == "opaque"
        assert client.list_budgets_page(5, "opaque").scanned == 12
        assert requests[-1].url.params["cursor"] == "opaque"
        assert client.list_capabilities().capabilities == []


def test_capability_missing_or_contradictory_state_is_not_success():
    valid = {"id": "tape.actions", "module": "tape", "enabled": True, "configured": False, "ready": False, "simulated": True, "state": "simulated"}
    assert CapabilityList.from_wire({"capabilities": [valid]}).capabilities[0].simulated
    with pytest.raises(AiplexError):
        CapabilityList.from_wire({"capabilities": [{**valid, "ready": True}]})
    with pytest.raises(AiplexError):
        CapabilityList.from_wire({"capabilities": [{**valid, "enabled": False, "state": "disabled"}]})
    with pytest.raises(AiplexError):
        CapabilityList.from_wire({"capabilities": [{**valid, "id": ""}]})
    with pytest.raises(AiplexError):
        CapabilityList.from_wire({"capabilities": None})


def test_usage_wire_fields_and_unknown_membership_are_distinct():
    assert set(SCHEMA["components"]["schemas"]["UsageRecord"]["properties"]) <= {field.name for field in fields(UsageRecord)}
    assert UsageRecord.from_wire({"id": "u"}).caller_groups is None
    assert UsageRecord.from_wire({"id": "u", "caller_groups": []}).caller_groups == []
    assert UsageRecord.from_wire({"id": "u", "requests": 9007199254740993}).requests == 9007199254740993


def test_budget_null_empty_and_explicit_clear_stay_distinct():
    wire = {"id": "b", "thresholds": None, "windows": None, "members": {"projects": None, "principals": []}}
    parsed = Budget.from_wire(wire)
    assert parsed.to_wire() == wire
    assert replace(parsed, thresholds=[]).to_wire()["thresholds"] == []
    assert replace(parsed, members=replace(parsed.members, projects=[])).to_wire()["members"]["projects"] == []


def test_caller_view_pages_and_bounded_scan_refusal():
    responses = [
        {"records": [{"id": "team", "display_name": "Team", "endpoints": [{"kind": "openai", "url": "/ap/team/openai/v1"}]}], "next_cursor": "visible"},
        {"records": [{"id": "team", "revision": 2, "spec": {"id": "team", "display_name": "Team", "subjects": {"principals": ["private"]}}}]},
    ]
    def handle(request):
        if responses:
            return httpx.Response(200, json=responses.pop(0))
        return httpx.Response(503, json={"code": "ACCESS_POINT_PAGE_UNAVAILABLE", "message": "bounded scan could not produce a safe continuation"})
    with httpx.Client(transport=httpx.MockTransport(handle)) as transport:
        client = Client("https://aiplex.invalid", "session", http_client=transport)
        page = client.list_visible_access_points_page(1)
        assert page.scanned is None
        assert page.next_cursor == "visible"
        assert page.records[0].endpoints == [{"kind": "openai", "url": "/ap/team/openai/v1"}]
        page = client.list_visible_access_points_page(1, "visible")
        assert page.records[0].display_name == "Team"
        assert page.records[0].endpoints == []
        with pytest.raises(AiplexError) as raised:
            client.list_visible_access_points_page()
        assert raised.value.status_code == 503
        assert raised.value.code == "ACCESS_POINT_PAGE_UNAVAILABLE"


@pytest.mark.parametrize("wire", [
    {"id": "b", "Limit": {"amount": "999"}},
    {"id": "b", "members": {"Principalſ": ["restored"]}},
])
def test_budget_rejects_ambiguous_wire_aliases(wire):
    with pytest.raises(AiplexError, match="canonical spelling"):
        Budget.from_wire(wire)


def test_access_point_unicode_fold_alias_cannot_restore_cleared_policy():
    with pytest.raises(AiplexError, match="canonical spelling"):
        AccessPointSpec.from_wire({"id": "ap", "caller_kinds": ["user"], "subjects": {}, "ſubjects": {"principals": ["restored"]}})
    spec = AccessPointSpec.from_wire({"id": "ap", "caller_kinds": ["user"], "subjects": {}})
    changed = replace(spec, subjects=None, raw={**spec.raw, "ſubjects": {"principals": ["restored"]}})
    assert "ſubjects" not in changed.to_wire()


def test_existing_positional_usage_filter_arguments_keep_their_meaning():
    query = UsageFilter("llmplex", "provider", "model", "tool", "actor", "principal").to_query()
    assert query["actor_id"] == "actor"
    assert query["principal_id"] == "principal"
    assert "resource_id" not in query


def test_every_declared_operation_sends_its_manifest_method_and_path():
    requests = []
    def probe(request):
        requests.append(request)
        return httpx.Response(418, json={"code": "CONTRACT_PROBE", "message": "probe"})
    with httpx.Client(transport=httpx.MockTransport(probe)) as transport:
        client = Client("https://aiplex.invalid", "session", http_client=transport)
        resource_id = "contract?probe"
        access_point = replace(AccessPointSpec.from_wire(json.loads((ROOT / "schemas/control-plane/testdata/access-point.json").read_text())), id=resource_id)
        budget = replace(Budget.from_wire(json.loads((ROOT / "schemas/control-plane/testdata/budget.json").read_text())), id=resource_id)
        policy = AccessPolicy(id=resource_id, scope=AccessPolicyScope(kind="tenant"), mode="enforce", default_effect="deny")
        calls = {
            "listAccessPoints": client.list_access_points,
            "getAccessPoint": lambda: client.get_access_point(resource_id),
            "putAccessPoint": lambda: client.put_access_point(access_point, 3),
            "deleteAccessPoint": lambda: client.delete_access_point(resource_id, 3),
            "listAccessPolicies": client.list_policies,
            "getAccessPolicy": lambda: client.get_policy(resource_id),
            "putAccessPolicy": lambda: client.put_policy(policy, 3),
            "deleteAccessPolicy": lambda: client.delete_policy(resource_id, 3),
            "explainAccessPolicy": lambda: client.explain_policy(AccessPolicyExplainRequest(input={"plane": "model", "caller": {"groups_known": True}})),
            "projectAccessPolicies": lambda: client.project_policies(AccessPolicyProjectRequest(access_point_id="ap", group=AccessPolicyGroupRef(id="eng"))),
            "testAccessPolicy": lambda: client.test_policy(resource_id, AccessPolicyTestRequest(input={"plane": "model", "caller": {"groups_known": True}})),
            "listBudgets": client.list_budgets,
            "getBudget": lambda: client.get_budget(resource_id),
            "putBudget": lambda: client.put_budget(budget, 3),
            "deleteBudget": lambda: client.delete_budget(resource_id, 3),
            "getBudgetStatus": lambda: client.get_budget_status(resource_id),
            "previewBudget": lambda: client.preview_budget(BudgetPreviewRequest(subject=BudgetPreviewSubject(principal="user"))),
            "explainRequest": lambda: client.explain_request(resource_id),
            "inspectionCoverage": client.inspection_coverage,
            "previewInspection": lambda: client.preview_inspection(surface="demo"),
            "queryUsageRecords": client.list_usage_records,
            "getUsageRecord": lambda: client.get_usage_record(resource_id),
            "summarizeUsage": client.usage_summary,
            "listCapabilities": client.list_capabilities,
        }
        seen = set()
        without_method = set()
        for path, methods in SCHEMA["paths"].items():
            for method, operation in methods.items():
                if "python" not in operation["x-aiplex-clients"]:
                    assert "Fleet" in operation["operationId"]
                    without_method.add(operation["operationId"])
                    continue
                with pytest.raises(AiplexError) as refusal:
                    calls[operation["operationId"]]()
                assert refusal.value.code == "CONTRACT_PROBE"
                request = requests[-1]
                assert request.method == method.upper()
                assert urlsplit(str(request.url)).path.rstrip("/") == path.replace("{id}", quote(resource_id, safe="")).rstrip("/")
                seen.add(operation["operationId"])
        assert seen == set(calls)
        assert len(without_method) == 16
