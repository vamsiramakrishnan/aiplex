from __future__ import annotations

import json
from dataclasses import replace
from pathlib import Path

import pytest

from aiplex import (
    AiplexError,
    Budget,
    BudgetLimit,
    BudgetMembers,
    BudgetPreview,
    BudgetPreviewConflict,
    BudgetPreviewDraw,
    BudgetPreviewOverrideGroup,
    BudgetPreviewRequest,
    BudgetPreviewResolvedWindow,
    BudgetPreviewSubject,
    BudgetPreviewSuperseded,
    BudgetStatus,
    BudgetWindow,
    Client,
    UsageFilter,
    UsageRecord,
)
from conftest import FakeAPI

ROOT = Path(__file__).resolve().parents[3]
SCHEMA = json.loads((ROOT / "schemas/control-plane/openapi.json").read_text())

MEMBER_STATUS = {
    "id": "team",
    "display_name": "Platform",
    "unit": "cost",
    "currency": "USD",
    "limit": "250.000000",
    "spent": "12.500000",
    "reserved": "1.000000",
    "remaining": "236.500000",
    "window": {"start": "2026-11-01T00:00:00Z", "end": "2026-12-01T00:00:00Z"},
}


def test_budget_status_member_and_operator_views(fake_api: FakeAPI, client: Client) -> None:
    fake_api.route("GET", "/api/v1/budgets/team/status", json=MEMBER_STATUS)
    st = client.get_budget_status("team")
    assert isinstance(st, BudgetStatus)
    assert (st.spent, st.remaining, st.window_end) == ("12.500000", "236.500000", "2026-12-01T00:00:00Z")
    # Operator-only fields are absent for a member: unknown, never zero.
    assert st.unknown_cost_requests is None and st.estimated_requests is None and st.children == []
    fake_api.route(
        "GET",
        "/api/v1/budgets/org/status",
        json={**MEMBER_STATUS, "unknown_cost_requests": 3, "estimated_requests": 2, "children": [{"id": "c"}]},
    )
    op = client.get_budget_status("org")
    assert op.unknown_cost_requests == 3 and op.estimated_requests == 2 and op.children == [{"id": "c"}]
    with pytest.raises(ValueError):
        client.get_budget_status("")


def test_budget_status_adds_top_spenders_on_request_only(fake_api: FakeAPI, client: Client) -> None:
    fake_api.route("GET", "/api/v1/budgets/team/status", json={**MEMBER_STATUS, "top_spenders": [{"principal_id": "alice"}]})
    client.get_budget_status("team")
    assert fake_api.requests[-1].query == {}
    st = client.get_budget_status("team", include_top_spenders=True)
    assert fake_api.requests[-1].query == {"include_top_spenders": "true"}
    assert st.top_spenders == [{"principal_id": "alice"}]


def test_budget_filter_and_record_field() -> None:
    assert UsageFilter(budget_id="team").to_query() == {"budget_id": "team"}
    rec = UsageRecord.from_wire({"id": "ul_1", "budget_ids": ["org", "team"]})
    assert rec.budget_ids == ["org", "team"]
    assert UsageRecord.from_wire({"id": "ul_2"}).budget_ids == []


def test_budget_custom_window_anchor_and_1p_3p_selectors_roundtrip(fake_api: FakeAPI, client: Client) -> None:
    anchor = "2026-03-10T06:00:00Z"
    wire = {
        "id": "custom-1p",
        "limit": {"unit": "cost", "currency": "USD", "amount": "50.00"},
        "window": {"kind": "tumbling", "hours": 336, "anchor": anchor},
        "members": {
            "principals": ["alice"],
            "surfaces": ["vertex-shared"],
            "model_prefixes": ["gemini-"],
        },
        "override_group": "dev-tiers",
        "counter_scope": "override_group",
        "precedence": 50,
    }
    parsed = Budget.from_wire(wire)
    assert parsed.window is not None and parsed.window.anchor == anchor
    assert parsed.members is not None
    assert parsed.members.surfaces == ["vertex-shared"]
    assert parsed.members.model_prefixes == ["gemini-"]
    assert parsed.to_wire() == wire

    # Preserve null vs empty list vs omitted on surfaces/model_prefixes.
    with_nulls = Budget.from_wire(
        {
            "id": "null-sel",
            "members": {"surfaces": None, "model_prefixes": []},
        }
    )
    assert with_nulls.members is not None
    assert with_nulls.members.surfaces is None
    assert with_nulls.members.model_prefixes == []
    assert with_nulls.to_wire() == {"id": "null-sel", "members": {"surfaces": None, "model_prefixes": []}}
    assert replace(with_nulls, members=replace(with_nulls.members, surfaces=[])).to_wire()["members"]["surfaces"] == []

    # Reject non-canonical spellings.
    for bad in (
        {"id": "b", "window": {"kind": "tumbling", "hours": 24, "Anchor": anchor}},
        {"id": "b", "members": {"Surfaces": ["vertex-shared"]}},
        {"id": "b", "members": {"Model_prefixes": ["gemini-"]}},
    ):
        with pytest.raises(AiplexError, match="canonical spelling"):
            Budget.from_wire(bad)

    fake_api.route("PUT", "/api/v1/budgets/custom-1p", json={"id": "custom-1p", "revision": 1, "spec": wire})
    spec = Budget(
        id="custom-1p",
        limit=BudgetLimit(unit="cost", currency="USD", amount="50.00"),
        window=BudgetWindow(kind="tumbling", hours=336, anchor=anchor),
        members=BudgetMembers(principals=["alice"], surfaces=["vertex-shared"], model_prefixes=["gemini-"]),
        override_group="dev-tiers",
        counter_scope="override_group",
        precedence=50,
    )
    rec = client.put_budget(spec, revision=0)
    assert fake_api.requests[-1].body == wire
    assert rec.spec.window is not None and rec.spec.window.anchor == anchor
    assert rec.spec.members is not None and rec.spec.members.surfaces == ["vertex-shared"]


def test_budget_preview_schema_alignment_and_roundtrip(fake_api: FakeAPI, client: Client) -> None:
    schemas = SCHEMA["components"]["schemas"]
    preview_schema = schemas["BudgetPreview"]["properties"]
    draw_schema = preview_schema["draws"]["items"]["properties"]
    rw_schema = draw_schema["resolved_windows"]["items"]["properties"]
    sup_schema = preview_schema["superseded"]["items"]["properties"]
    og_schema = preview_schema["override_groups"]["items"]["properties"]
    conflict_schema = preview_schema["conflicts"]["items"]["properties"]

    assert {v[0] for v in BudgetPreviewRequest._FIELDS.values()} == set(schemas["BudgetPreviewRequest"]["properties"])
    assert {v[0] for v in BudgetPreview._FIELDS.values()} == set(preview_schema)
    assert {v[0] for v in BudgetPreviewDraw._FIELDS.values()} == set(draw_schema)
    assert {v[0] for v in BudgetPreviewResolvedWindow._FIELDS.values()} == set(rw_schema)
    assert {v[0] for v in BudgetPreviewSuperseded._FIELDS.values()} == set(sup_schema)
    assert {v[0] for v in BudgetPreviewOverrideGroup._FIELDS.values()} == set(og_schema)
    assert {v[0] for v in BudgetPreviewConflict._FIELDS.values()} == set(conflict_schema)

    start = "2026-03-10T06:00:00Z"
    end = "2026-03-24T06:00:00Z"
    preview_wire = {
        "hypothetical": True,
        "plane": "llmplex",
        "surface": "vertex-shared",
        "draws": [
            {
                "id": "custom-1p",
                "direct": True,
                "reasons": ["principal alice", "surface:vertex-shared", "model_prefix:gemini-"],
                "unit": "cost",
                "currency": "USD",
                "limit": "50.00",
                "window": {"kind": "tumbling", "hours": 336, "anchor": start},
                "window_start": start,
                "window_end": end,
                "resolved_windows": [
                    {
                        "window_id": "w14d",
                        "window_start": start,
                        "window_end": end,
                        "unit": "cost",
                        "currency": "USD",
                        "limit": "50.00",
                    }
                ],
                "partition": "per_principal",
                "override_group": "dev-tiers",
                "counter_scope": "override_group",
                "precedence": 50,
            }
        ],
        "skipped": [{"id": "old", "reason": "not applicable to plane llmplex"}],
        "superseded": [
            {
                "id": "base-1p",
                "display_name": "Base 1P",
                "override_group": "dev-tiers",
                "precedence": 0,
                "winner_id": "custom-1p",
                "winner_precedence": 50,
                "reasons": ["surface:vertex-shared"],
            }
        ],
        "override_groups": [
            {
                "override_group": "dev-tiers",
                "winner_id": "custom-1p",
                "winner_precedence": 50,
                "superseded": [
                    {
                        "id": "base-1p",
                        "override_group": "dev-tiers",
                        "precedence": 0,
                        "winner_id": "custom-1p",
                        "winner_precedence": 50,
                    }
                ],
            },
            {
                "override_group": "tie-grp",
                "conflict": {
                    "override_group": "tie-grp",
                    "precedence": 40,
                    "budget_ids": ["tie-a", "tie-b"],
                    "message": 'ambiguous override_group "tie-grp": equal precedence 40',
                },
            },
        ],
        "conflicts": [
            {
                "override_group": "tie-grp",
                "precedence": 40,
                "budget_ids": ["tie-a", "tie-b"],
                "message": 'ambiguous override_group "tie-grp": equal precedence 40',
            }
        ],
        "notes": ["hypothetical"],
    }

    fake_api.route("POST", "/api/v1/budgets/preview", json=preview_wire)
    req = BudgetPreviewRequest(
        subject=BudgetPreviewSubject(principal="alice"),
        surface="vertex-shared",
        model="gemini-2.5-pro",
    )
    assert req.to_wire() == {
        "subject": {"principal": "alice"},
        "surface": "vertex-shared",
        "model": "gemini-2.5-pro",
    }
    out = client.preview_budget(req)
    assert fake_api.requests[-1].body == req.to_wire()
    assert out.surface == "vertex-shared"
    assert out.draws[0].counter_scope == "override_group"
    assert out.draws[0].window_start == start
    assert out.draws[0].window_end == end
    assert out.draws[0].window is not None and out.draws[0].window.anchor == start
    assert len(out.draws[0].resolved_windows) == 1
    assert isinstance(out.draws[0].resolved_windows[0], BudgetPreviewResolvedWindow)
    assert out.draws[0].resolved_windows[0].window_id == "w14d"
    assert len(out.superseded) == 1
    assert isinstance(out.superseded[0], BudgetPreviewSuperseded)
    assert out.superseded[0].precedence == 0
    assert out.superseded[0].winner_id == "custom-1p"
    assert len(out.override_groups) == 2
    assert isinstance(out.override_groups[0], BudgetPreviewOverrideGroup)
    assert out.override_groups[1].conflict is not None
    assert isinstance(out.override_groups[1].conflict, BudgetPreviewConflict)
    assert out.override_groups[1].conflict.budget_ids == ["tie-a", "tie-b"]
    assert len(out.conflicts) == 1
    assert out.to_wire() == preview_wire

    # Older servers omitting all new optional fields (or sending null arrays) remain 100% compatible.
    legacy = BudgetPreview.from_wire(
        {
            "hypothetical": True,
            "plane": "llmplex",
            "draws": [
                {
                    "id": "legacy",
                    "direct": True,
                    "unit": "requests",
                    "limit": "10",
                    "window": {"kind": "calendar", "unit": "day"},
                    "resolved_windows": None,
                }
            ],
            "skipped": None,
            "superseded": None,
            "override_groups": None,
            "conflicts": None,
            "notes": None,
        }
    )
    assert legacy.surface is None
    assert legacy.skipped == []
    assert legacy.superseded == []
    assert legacy.override_groups == []
    assert legacy.conflicts == []
    assert legacy.notes == []
    assert legacy.draws[0].counter_scope is None
    assert legacy.draws[0].window_start is None
    assert legacy.draws[0].window_end is None
    assert legacy.draws[0].resolved_windows == []
    assert legacy.to_wire() == {
        "hypothetical": True,
        "plane": "llmplex",
        "draws": [
            {
                "id": "legacy",
                "direct": True,
                "unit": "requests",
                "limit": "10",
                "window": {"kind": "calendar", "unit": "day"},
            }
        ],
    }
