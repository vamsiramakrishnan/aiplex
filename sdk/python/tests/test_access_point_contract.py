"""Shared server-shaped fixture: editing a name must not erase admission policy."""
import copy
import json
from dataclasses import replace
from pathlib import Path

import pytest

from aiplex import AccessPointSpec, AiplexError, UsageFilter


FIXTURE = Path(__file__).resolve().parents[3] / "schemas/control-plane/testdata/access-point.json"


def test_access_point_full_contract_round_trip() -> None:
    wire = json.loads(FIXTURE.read_text())
    spec = AccessPointSpec.from_wire(wire)
    wire["display_name"] = "Renamed research team"
    assert replace(spec, display_name=wire["display_name"]).to_wire() == wire


def test_access_point_extensions_and_explicit_clears() -> None:
    wire = json.loads(FIXTURE.read_text())
    wire["future_policy"] = {"generation": 9007199254740993, "nullable": None, "empty": []}
    wire["models"][0]["future_route"] = {"enabled": False}
    wire["models"][0]["backends"][0]["future_weight"] = 9007199254740993
    wire["models"][0]["cache"]["future_scope"] = []
    wire["tools"][0]["future_tool"] = None
    wire["skills"][0]["future_skill"] = {}
    wire["agents"][0]["future_agent"] = "retained"
    spec = AccessPointSpec.from_wire(wire)
    assert spec.to_wire() == wire
    changed = replace(spec, project=None, labels={}, agent_rules=[], telemetry_ack_verbs=[])
    result = changed.to_wire()
    assert "project" not in result
    assert result["labels"] == {}
    assert result["agent_rules"] == []
    assert result["telemetry_ack_verbs"] == []
    assert result["future_policy"] == wire["future_policy"]
    result["future_policy"]["empty"].append("mutated")
    assert spec.raw["future_policy"]["empty"] == []


@pytest.mark.parametrize("verbs", [None, []])
def test_access_point_preserves_null_and_empty(verbs) -> None:
    wire = {"id": "ap", "caller_kinds": ["user"], "subjects": {}, "models": [], "telemetry_ack_verbs": verbs}
    assert AccessPointSpec.from_wire(wire).to_wire() == wire


def test_access_point_rejects_ambiguous_known_keys() -> None:
    wire = json.loads(FIXTURE.read_text())
    wire["PROJECT"] = "would-conflict-in-Go"
    with pytest.raises(AiplexError):
        AccessPointSpec.from_wire(wire)
    wire.pop("PROJECT")
    spec = AccessPointSpec.from_wire(wire)
    raw = copy.deepcopy(spec.raw)
    raw["PROJECT"] = "cannot-override-explicit-clear"
    assert "PROJECT" not in replace(spec, project=None, raw=raw).to_wire()


def test_usage_filter_covers_skill_resource_and_parent_correlation() -> None:
    assert UsageFilter(resource_id="r", operation="invoke", skill_name="research", resource_digest="sha256:abc", parent_request_id="parent").to_query() == {
        "resource_id": "r", "operation": "invoke", "skill": "research", "resource_digest": "sha256:abc", "parent_request_id": "parent"
    }
    with pytest.raises(ValueError, match="parent_request_id"):
        UsageFilter(parent_request_id="").to_query()
