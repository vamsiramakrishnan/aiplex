from __future__ import annotations

import json
from dataclasses import replace
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

import aiplex
import pytest
from aiplex import (
    AccessPolicy,
    AccessPolicyDecision,
    AccessPolicyExplainRequest,
    AccessPolicyGroupProjection,
    AccessPolicyGroupRef,
    AccessPolicyModelFacts,
    AccessPolicyProjectedModel,
    AccessPolicyProjectRequest,
    AccessPolicyRecord,
    AccessPolicyRecordPage,
    AccessPolicyRule,
    AccessPolicyScope,
    AccessPolicyStackDecision,
    AccessPolicySubjectSpec,
    AccessPolicyTargetSpec,
    AccessPolicyTestRequest,
    AiplexError,
    Client,
    GroupRef,
    UsageFilter,
    UsageRecord,
)
from conftest import FakeAPI

ROOT = Path(__file__).resolve().parents[3]
SCHEMA = json.loads((ROOT / "schemas/control-plane/openapi.json").read_text())

CONFLICT = {"code": "REVISION_CONFLICT", "message": "revision mismatch"}
NOT_FOUND = {"code": "NOT_FOUND", "message": "resource not found"}

POLICY_SPEC: dict[str, Any] = {
    "id": "deny-intern-opus",
    "description": "Block intern access to frontier models",
    "scope": {"kind": "tenant"},
    "planes": ["model"],
    "mode": "enforce",
    "default_effect": "allow",
    "subjects": {"groups": [{"source": "oidc", "id": "interns"}]},
    "rules": [
        {
            "id": "no-opus",
            "description": "Deny opus models",
            "planes": ["model"],
            "effect": "deny",
            "subjects": {"roles": ["intern"], "groups": [{"source": "oidc", "id": "interns"}]},
            "except": {"principals": ["alice"]},
            "targets": {
                "models": ["claude-opus-*"],
                "model_labels": {"tier": ["frontier"]},
            },
            "when": "request.protocol == 'anthropic'",
            "message": "Opus models are disabled for interns",
            "expires_at": "2027-01-01T00:00:00Z",
        }
    ],
    "expires_at": "2027-06-01T00:00:00Z",
}


def policy_record(revision: int = 2, spec: dict[str, Any] | None = None) -> dict[str, Any]:
    return {
        "tenant_id": "t",
        "kind": "access-policy",
        "id": "deny-intern-opus",
        "revision": revision,
        "spec": spec or POLICY_SPEC,
    }


def test_access_policy_exports_and_schema_coverage() -> None:
    expected = {
        "AccessPolicy",
        "AccessPolicyDecision",
        "AccessPolicyExplainRequest",
        "AccessPolicyGroupProjection",
        "AccessPolicyGroupRef",
        "AccessPolicyModelFacts",
        "AccessPolicyProjectRequest",
        "AccessPolicyProjectedModel",
        "AccessPolicyRecord",
        "AccessPolicyRecordPage",
        "AccessPolicyRule",
        "AccessPolicyScope",
        "AccessPolicyStackDecision",
        "AccessPolicySubjectSpec",
        "AccessPolicyTargetSpec",
        "AccessPolicyTestRequest",
    }
    assert expected <= set(aiplex.__all__)
    for name in expected:
        assert hasattr(aiplex, name)
    assert AccessPolicyGroupRef is GroupRef

    schemas = SCHEMA["components"]["schemas"]
    policy_schema = schemas["AccessPolicy"]
    rule_schema = policy_schema["properties"]["rules"]["items"]
    subject_schema = policy_schema["properties"]["subjects"]
    target_schema = rule_schema["properties"]["targets"]
    decision_schema = schemas["AccessPolicyDecision"]
    stack_schema = schemas["AccessPolicyStackDecision"]
    projection_schema = schemas["AccessPolicyGroupProjection"]
    projected_schema = projection_schema["properties"]["allowed"]["items"]
    model_facts_schema = projected_schema["properties"]["model"]

    assert {w for w, _ in AccessPolicy._FIELDS.values()} == set(policy_schema["properties"])
    assert {w for w, _ in AccessPolicyRule._FIELDS.values()} == set(rule_schema["properties"])
    assert {w for w, _ in AccessPolicySubjectSpec._FIELDS.values()} == set(subject_schema["properties"])
    assert {w for w, _ in AccessPolicyTargetSpec._FIELDS.values()} == set(target_schema["properties"])
    assert {w for w, _ in AccessPolicyDecision._FIELDS.values()} == set(decision_schema["properties"])
    assert {w for w, _ in AccessPolicyStackDecision._FIELDS.values()} == set(stack_schema["properties"])
    assert {w for w, _ in AccessPolicyGroupProjection._FIELDS.values()} == set(projection_schema["properties"])
    assert {w for w, _ in AccessPolicyProjectedModel._FIELDS.values()} == set(projected_schema["properties"])
    assert {w for w, _ in AccessPolicyModelFacts._FIELDS.values()} == set(model_facts_schema["properties"])


def test_access_policy_wire_roundtrip_and_canonical_keys() -> None:
    wire = {**POLICY_SPEC, "future_policy_ext": {"v": 1}}
    policy = AccessPolicy.from_wire(wire)
    assert policy.id == "deny-intern-opus"
    assert policy.scope == AccessPolicyScope(kind="tenant", raw={"kind": "tenant"})
    assert policy.rules[0].except_subjects == AccessPolicySubjectSpec(
        principals=["alice"],
        raw={"principals": ["alice"]},
    )
    assert policy.rules[0].targets is not None
    assert policy.rules[0].targets.model_labels == {"tier": ["frontier"]}
    assert policy.to_wire() == wire

    edited = replace(policy, description="Updated description")
    assert edited.to_wire()["description"] == "Updated description"

    # Typed construction omits unset fields and serializes datetime timestamps as RFC3339 UTC.
    typed = AccessPolicy(
        id="p1",
        scope=AccessPolicyScope(kind="access_point", id="local"),
        mode="audit",
        rules=[
            AccessPolicyRule(
                id="r1",
                effect="deny",
                subjects=AccessPolicySubjectSpec(any=True),
                except_subjects=AccessPolicySubjectSpec(roles=["admin"]),
                targets=AccessPolicyTargetSpec(tools=["exec"], model_labels={"env": ["prod"]}),
                expires_at=datetime(2027, 2, 3, 4, 5, 6, tzinfo=timezone.utc),  # type: ignore[arg-type]
            )
        ],
        expires_at=datetime(2027, 3, 4, 5, 6, 7),  # type: ignore[arg-type]
    )
    typed_wire = typed.to_wire()
    assert typed_wire == {
        "id": "p1",
        "scope": {"kind": "access_point", "id": "local"},
        "mode": "audit",
        "rules": [
            {
                "id": "r1",
                "effect": "deny",
                "subjects": {"any": True},
                "except": {"roles": ["admin"]},
                "targets": {"tools": ["exec"], "model_labels": {"env": ["prod"]}},
                "expires_at": "2027-02-03T04:05:06Z",
            }
        ],
        "expires_at": "2027-03-04T05:06:07Z",
    }

    with pytest.raises(AiplexError, match="canonical spelling"):
        AccessPolicy.from_wire({**POLICY_SPEC, "Mode": "enforce"})
    with pytest.raises(AiplexError, match="canonical spelling"):
        AccessPolicyRule.from_wire({"id": "r1", "effect": "deny", "EXCEPT": {"roles": ["admin"]}})


def test_list_get_put_delete_policies(fake_api: FakeAPI, client: Client) -> None:
    fake_api.route("GET", "/api/v1/policies/", json=[policy_record()])
    fake_api.route("GET", "/api/v1/policies/", json={"records": []})
    recs = client.list_policies()
    assert len(recs) == 1
    assert isinstance(recs[0], AccessPolicyRecord)
    assert recs[0].id == "deny-intern-opus"
    assert recs[0].revision == 2
    assert recs[0].tenant_id == "t"
    assert recs[0].kind == "access-policy"
    assert recs[0].spec.rules[0].id == "no-opus"

    with pytest.raises(AiplexError) as non_array_err:
        client.list_policies()
    assert non_array_err.value.code == "decode_error"

    fake_api.route("GET", "/api/v1/policies/deny-intern-opus", json=policy_record(revision=4))
    got = client.get_policy("deny-intern-opus")
    assert got.revision == 4
    with pytest.raises(ValueError):
        client.get_policy("")
    with pytest.raises(ValueError):
        client.get_policy("../bad")

    fake_api.route("GET", "/api/v1/policies/missing", status=404, json=NOT_FOUND)
    with pytest.raises(AiplexError) as not_found_err:
        client.get_policy("missing")
    assert not_found_err.value.status_code == 404

    fake_api.route("PUT", "/api/v1/policies/deny-intern-opus", json=policy_record(revision=1))
    fake_api.route("PUT", "/api/v1/policies/deny-intern-opus", json=policy_record(revision=5))
    fake_api.route("PUT", "/api/v1/policies/deny-intern-opus", status=409, json=CONFLICT)
    spec = AccessPolicy.from_wire(POLICY_SPEC)
    created = client.put_policy(spec)
    assert created.revision == 1
    assert fake_api.requests[-1].headers["if-match"] == "0"
    assert fake_api.requests[-1].body == POLICY_SPEC

    updated = client.put_policy(spec, revision=4)
    assert updated.revision == 5
    assert fake_api.requests[-1].headers["if-match"] == "4"

    before = len(fake_api.requests)
    for bad_spec, bad_rev in [
        (replace(spec, id=None), 0),
        (replace(spec, id=""), 0),
        (replace(spec, id="bad/id"), 0),
        (spec, -1),
        (spec, True),
        ({"id": "x"}, 0),
    ]:
        with pytest.raises(ValueError):
            client.put_policy(bad_spec, revision=bad_rev)  # type: ignore[arg-type]
    assert len(fake_api.requests) == before

    with pytest.raises(AiplexError) as put_conflict:
        client.put_policy(spec, revision=2)
    assert put_conflict.value.is_revision_conflict

    fake_api.route("DELETE", "/api/v1/policies/deny-intern-opus", status=204)
    fake_api.route("DELETE", "/api/v1/policies/deny-intern-opus", status=409, json=CONFLICT)
    client.delete_policy("deny-intern-opus", 5)
    assert fake_api.requests[-1].method == "DELETE"
    assert fake_api.requests[-1].headers["if-match"] == "5"

    before_del = len(fake_api.requests)
    with pytest.raises(ValueError):
        client.delete_policy("deny-intern-opus", 0)
    with pytest.raises(ValueError):
        client.delete_policy("deny-intern-opus", -2)
    with pytest.raises(ValueError):
        client.delete_policy("", 1)
    assert len(fake_api.requests) == before_del

    with pytest.raises(AiplexError) as del_conflict:
        client.delete_policy("deny-intern-opus", 1)
    assert del_conflict.value.is_revision_conflict


def test_list_policies_page_pagination_and_validation(fake_api: FakeAPI, client: Client) -> None:
    fake_api.route(
        "GET",
        "/api/v1/policies/",
        json={"records": [policy_record(revision=2)], "next_cursor": "cur_1", "scanned": 3},
    )
    fake_api.route(
        "GET",
        "/api/v1/policies/",
        json={"records": None, "next_cursor": "", "scanned": 1},
    )
    fake_api.route(
        "GET",
        "/api/v1/policies/",
        json={"records": [], "next_cursor": "cur_2"},
    )

    page1 = client.list_policies_page()
    assert isinstance(page1, AccessPolicyRecordPage)
    assert len(page1.records) == 1 and page1.records[0].id == "deny-intern-opus"
    assert page1.next_cursor == "cur_1"
    assert page1.scanned == 3
    assert fake_api.requests[-1].query == {"limit": "100"}

    page2 = client.list_policies_page(limit=10, cursor="cur_1")
    assert page2.records == []
    assert page2.next_cursor is None
    assert page2.scanned == 1
    assert fake_api.requests[-1].query == {"limit": "10", "cursor": "cur_1"}

    page3 = client.list_policies_page(cursor="cur_1")
    assert page3.next_cursor == "cur_2"
    assert fake_api.requests[-1].query == {"cursor": "cur_1"}

    for bad_limit in (0, -1, 1001, True):
        with pytest.raises(ValueError):
            client.list_policies_page(limit=bad_limit)


def test_explain_project_and_test_policy(fake_api: FakeAPI, client: Client) -> None:
    explain_resp = {
        "allowed": False,
        "decision": "deny",
        "class": "explicit_deny",
        "reason": "denied_by_policy",
        "policy_id": "deny-intern-opus",
        "rule_id": "no-opus",
        "scope": {"kind": "tenant"},
        "message": "Opus models are disabled for interns",
        "evaluated": 2,
        "matched": [
            {
                "allowed": False,
                "decision": "deny",
                "class": "explicit_deny",
                "reason": "denied_by_policy",
                "policy_id": "deny-intern-opus",
                "rule_id": "no-opus",
                "mode": "enforce",
                "scope": {"kind": "tenant"},
                "message": "Opus models are disabled for interns",
            }
        ],
        "audit_hits": [
            {
                "allowed": False,
                "decision": "deny",
                "class": "explicit_deny",
                "reason": "denied_by_policy",
                "policy_id": "audit-models",
                "rule_id": "flag-opus",
                "mode": "audit",
                "scope": {"kind": "access_point", "id": "local"},
            }
        ],
    }
    fake_api.route("POST", "/api/v1/policies/explain", json=explain_resp)
    candidate = AccessPolicy(
        id="draft-policy",
        scope=AccessPolicyScope(kind="tenant"),
        mode="enforce",
        default_effect="deny",
    )
    req = AccessPolicyExplainRequest(
        input={"plane": "model", "caller": {"principal": "u1", "groups_known": True}},
        candidate=candidate,
    )
    dec = client.explain_policy(req)
    assert isinstance(dec, AccessPolicyStackDecision)
    assert dec.allowed is False
    assert dec.decision == "deny"
    assert dec.class_ == "explicit_deny"
    assert dec.error_class == "explicit_deny"
    assert dec.policy_id == "deny-intern-opus"
    assert dec.rule_id == "no-opus"
    assert dec.evaluated == 2
    assert dec.matched[0].mode == "enforce"
    assert dec.audit_hits[0].scope == AccessPolicyScope(
        kind="access_point", id="local", raw={"kind": "access_point", "id": "local"}
    )
    assert fake_api.requests[-1].body == {
        "input": {"plane": "model", "caller": {"principal": "u1", "groups_known": True}},
        "candidate": {"id": "draft-policy", "scope": {"kind": "tenant"}, "mode": "enforce", "default_effect": "deny"},
    }

    # Raw dict input works too.
    client.explain_policy({"input": {"plane": "tool", "caller": {"groups_known": False}}})
    assert fake_api.requests[-1].body == {"input": {"plane": "tool", "caller": {"groups_known": False}}}

    with pytest.raises(ValueError):
        client.explain_policy("bad")  # type: ignore[arg-type]

    project_resp = {
        "group": {"source": "oidc", "id": "interns"},
        "allowed": [
            {
                "model": {
                    "id": "claude-sonnet-4-5",
                    "alias": "sonnet",
                    "native_model": "claude-sonnet-4-5",
                    "provider": "anthropic",
                    "protocol": "anthropic-messages",
                    "operation": "messages",
                    "surface_id": "ant-surf",
                    "labels": {"tier": "standard"},
                },
                "allowed": True,
                "conditional": False,
                "class": "default",
                "reason": "default_allow",
            }
        ],
        "denied": [
            {
                "model": {"id": "claude-opus-4-1", "alias": "opus", "labels": {"tier": "frontier"}},
                "allowed": False,
                "conditional": True,
                "class": "explicit_deny",
                "reason": "denied_by_policy",
                "policy_id": "deny-intern-opus",
                "rule_id": "no-opus",
                "scope": {"kind": "tenant"},
                "message": "Opus models are disabled for interns",
            }
        ],
    }
    fake_api.route("POST", "/api/v1/policies/project", json=project_resp)
    proj_req = AccessPolicyProjectRequest(
        access_point_id="eng-ap",
        group=AccessPolicyGroupRef(source="oidc", id="interns"),
        now=datetime(2026, 12, 7, 12, 0, 0, tzinfo=timezone.utc),
    )
    proj = client.project_policies(proj_req)
    assert isinstance(proj, AccessPolicyGroupProjection)
    assert proj.group == AccessPolicyGroupRef(source="oidc", id="interns", raw={"source": "oidc", "id": "interns"})
    assert proj.allowed[0].model is not None
    assert proj.allowed[0].model.labels == {"tier": "standard"}
    assert proj.allowed[0].class_ == "default"
    assert proj.denied[0].conditional is True
    assert proj.denied[0].class_ == "explicit_deny"
    assert proj.denied[0].error_class == "explicit_deny"
    assert proj.denied[0].policy_id == "deny-intern-opus"
    assert fake_api.requests[-1].body == {
        "access_point_id": "eng-ap",
        "group": {"source": "oidc", "id": "interns"},
        "now": "2026-12-07T12:00:00Z",
    }

    client.project_policies({"access_point_id": "eng-ap", "group": AccessPolicyGroupRef(id="eng")})
    assert fake_api.requests[-1].body == {"access_point_id": "eng-ap", "group": {"id": "eng"}}

    with pytest.raises(ValueError):
        client.project_policies(123)  # type: ignore[arg-type]

    test_resp = {
        "allowed": False,
        "decision": "deny",
        "class": "explicit_deny",
        "reason": "denied_by_policy",
        "policy_id": "deny-intern-opus",
        "rule_id": "no-opus",
        "mode": "enforce",
        "scope": {"kind": "tenant"},
        "message": "Opus models are disabled for interns",
    }
    fake_api.route("POST", "/api/v1/policies/deny-intern-opus/test", json=test_resp)
    test_res = client.test_policy(
        "deny-intern-opus",
        AccessPolicyTestRequest(
            policy=AccessPolicy.from_wire(POLICY_SPEC),
            input={"plane": "model", "caller": {"groups_known": True}},
        ),
    )
    assert isinstance(test_res, AccessPolicyDecision)
    assert test_res.allowed is False
    assert test_res.class_ == "explicit_deny"
    assert test_res.error_class == "explicit_deny"
    assert test_res.mode == "enforce"
    assert fake_api.requests[-1].body["policy"] == POLICY_SPEC

    client.test_policy("deny-intern-opus", {"input": {"plane": "model", "caller": {"groups_known": True}}})
    assert fake_api.requests[-1].body == {"input": {"plane": "model", "caller": {"groups_known": True}}}

    with pytest.raises(ValueError):
        client.test_policy("", {"input": {"plane": "model"}})
    with pytest.raises(ValueError):
        client.test_policy("deny-intern-opus", None)  # type: ignore[arg-type]


def test_usage_filter_group_by_and_record_policy_fields(fake_api: FakeAPI, client: Client) -> None:
    # Existing positional arguments keep their meaning.
    pos = UsageFilter("llmplex", "provider", "model", "tool", "actor", "principal").to_query()
    assert pos == {
        "plane": "llmplex",
        "provider": "provider",
        "model_id": "model",
        "tool_name": "tool",
        "actor_id": "actor",
        "principal_id": "principal",
    }

    q = UsageFilter(policy_id="deny-intern-opus", policy_rule="no-opus").to_query()
    assert q == {"policy_id": "deny-intern-opus", "policy_rule": "no-opus"}
    assert UsageFilter(policy_id="", policy_rule="").to_query() == {}

    fake_api.route("GET", "/api/v1/usage/summary", json={"group_by": ["policy_id", "policy_rule"], "groups": []})
    summary = client.usage_summary(
        UsageFilter(policy_id="deny-intern-opus", policy_rule="no-opus"),
        group_by=["policy_id", "policy_rule"],
    )
    assert summary.group_by == ["policy_id", "policy_rule"]
    assert fake_api.requests[-1].query == {
        "policy_id": "deny-intern-opus",
        "policy_rule": "no-opus",
        "group_by": "policy_id,policy_rule",
    }

    rec = UsageRecord.from_wire(
        {
            "id": "ul_pol",
            "policy_id": "deny-intern-opus",
            "policy_rule": "no-opus",
            "audit_policy_rules": ["audit-1/warn", "audit-2/log"],
        }
    )
    assert rec.policy_id == "deny-intern-opus"
    assert rec.policy_rule == "no-opus"
    assert rec.audit_policy_rules == ["audit-1/warn", "audit-2/log"]

    absent = UsageRecord.from_wire({"id": "ul_none", "audit_policy_rules": None})
    assert absent.policy_id is None
    assert absent.policy_rule is None
    assert absent.audit_policy_rules == []

    with pytest.raises(AiplexError) as bad_audit:
        UsageRecord.from_wire({"id": "ul_bad", "audit_policy_rules": "not-a-list"})
    assert bad_audit.value.code == "decode_error"
