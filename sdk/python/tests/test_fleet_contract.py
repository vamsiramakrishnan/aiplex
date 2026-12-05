"""The shared Fleet fixture through the Python transport.

schemas/control-plane/testdata/fleet.json is read by the Go and TypeScript SDK
tests too, and the handler test in internal/api proves the server sends these
exact responses. This client has no Fleet convenience methods yet, so each step
goes through Client._request, the transport every method uses.
"""

from __future__ import annotations

import json
import re
from pathlib import Path
from typing import Any

import httpx
import pytest

from aiplex import AiplexError, Client

ROOT = Path(__file__).resolve().parents[3]
FIXTURE = json.loads((ROOT / "schemas/control-plane/testdata/fleet.json").read_text())
SCHEMA = json.loads((ROOT / "schemas/control-plane/openapi.json").read_text())
SCENARIOS: list[dict[str, Any]] = FIXTURE["scenarios"]
STEPS = [(sc["name"], i, step) for sc in SCENARIOS for i, step in enumerate(sc["steps"])]


def field(value: Any, path: str) -> Any:
    for seg in path.split("."):
        if isinstance(value, dict) and seg in value:
            value = value[seg]
        elif isinstance(value, list) and seg.isdigit() and int(seg) < len(value):
            value = value[int(seg)]
        else:
            return None
    return value


def send(step: dict[str, Any]) -> tuple[Any, AiplexError | None, httpx.Request]:
    """Replays one step's recorded response and returns (body, error, request)."""
    seen: list[httpx.Request] = []

    def respond(request: httpx.Request) -> httpx.Response:
        seen.append(request)
        headers = {"Content-Type": "application/json"}
        if step["expect"].get("etag"):
            headers["ETag"] = step["expect"]["etag"]
        return httpx.Response(step["expect"]["status"], headers=headers, content=json.dumps(step["response_body"]).encode())

    headers = {"If-Match": step["if_match"]} if "if_match" in step else None
    with httpx.Client(transport=httpx.MockTransport(respond)) as transport:
        client = Client("https://aiplex.invalid", "fixture-token-0000", http_client=transport)
        try:
            body = client._request(step["method"], step["path"], json_body=step.get("body"), headers=headers)
        except AiplexError as err:
            return None, err, seen[-1]
    return body, None, seen[-1]


def test_fixture_has_the_four_scenarios() -> None:
    assert [sc["name"] for sc in SCENARIOS] == ["create_read", "stale_if_match", "receipt_replay", "refused_promotion"]


@pytest.mark.parametrize(("name", "index", "step"), STEPS, ids=[f"{n}-{i}" for n, i, _ in STEPS])
def test_step(name: str, index: int, step: dict[str, Any]) -> None:
    body, error, request = send(step)
    assert request.method == step["method"]
    assert request.url.path == step["path"]
    assert request.headers.get("If-Match") == step.get("if_match")
    want = step["expect"]
    if "code" not in want:
        assert error is None
        for path, value in want.get("fields", {}).items():
            assert field(body, path) == value, path
        revision = field(body, "revision")
        if revision is None:
            revision = field(body, "device.revision")
        if want.get("etag") and revision is not None:
            assert want["etag"] == f'"{revision}"'
    else:
        assert body is None
        assert error is not None
        assert error.status_code == want["status"]
        assert error.code == want["code"]
        assert error.is_revision_conflict is (want["code"] == "REVISION_CONFLICT")
        assert error.is_revision_required is (want["code"] == "REVISION_REQUIRED")
        for path, value in want.get("fields", {}).items():
            assert field({"details": error.details}, path) == value, path


def test_create_and_read_return_the_same_active_record() -> None:
    ring, create, read = (send(s)[0] for s in SCENARIOS[0]["steps"])
    assert ring["revision"] == 1
    assert create["revision"] == 2
    assert create["spec"]["status"]["state"] == "active"
    assert [d["action"] for d in create["spec"]["status"]["decisions"]] == ["create", "activate"]
    assert read == create


def test_stale_if_match_is_a_conflict_and_a_missing_one_is_required() -> None:
    steps = SCENARIOS[1]["steps"]
    _, stale, request = send(steps[2])
    assert request.headers["If-Match"] == "1"
    assert stale is not None and stale.status_code == 409 and stale.is_revision_conflict
    assert not stale.is_revision_required
    _, unsent, request = send(steps[4])
    assert "If-Match" not in request.headers
    assert unsent is not None and unsent.status_code == 428 and unsent.is_revision_required
    assert not unsent.is_revision_conflict


def test_receipt_replay_says_replayed_and_a_changed_body_conflicts() -> None:
    steps = SCENARIOS[2]["steps"]
    first, _, _ = send(steps[3])
    replay, _, _ = send(steps[4])
    assert first["replayed"] is False and first["outcome"] == "converged"
    assert replay["replayed"] is True and replay["outcome"] == "converged"
    assert replay["device_id"] == first["device_id"]
    _, conflict, _ = send(steps[5])
    assert conflict is not None and conflict.code == "FLEET_RECEIPT_CONFLICT"
    assert not conflict.is_revision_conflict


def test_refused_promotion_carries_the_gate_and_changes_nothing() -> None:
    steps = SCENARIOS[3]["steps"]
    _, refused, request = send(steps[4])
    assert request.headers["If-Match"] == "2"
    assert refused is not None and refused.status_code == 409 and refused.code == "FLEET_GATE_UNMET"
    assert not refused.is_revision_conflict
    gate = refused.details["gate"]
    assert gate["met"] is False
    assert gate["rings"][0]["ring"] == "canary" and gate["rings"][0]["targeted"] is True
    after, _, _ = send(steps[5])
    assert after["revision"] == 2


# Operations with no Python convenience method. Each is covered by a shared
# scenario or named here, so a new operation cannot appear unclassified.
FLEET_WITHOUT_SCENARIO = {
    "deleteFleetDevice", "deleteFleetRollout", "getFleetDevice", "getFleetRolloutStatus",
    "listFleetDevices", "listFleetRings", "listFleetRollouts", "updateFleetDevice",
}


def test_operations_without_a_python_method_are_fleet_operations_covered_by_the_fixture() -> None:
    method_less = [
        (op["operationId"], method.upper(), path)
        for path, methods in SCHEMA["paths"].items()
        for method, op in methods.items()
        if not op["x-aiplex-clients"].get("python")
    ]
    assert len(method_less) == 16
    covered: set[str] = set()
    for _, _, step in STEPS:
        for op_id, method, path in method_less:
            if method == step["method"] and re.fullmatch(path.replace("{id}", "[^/]+"), step["path"]):
                covered.add(op_id)
    assert {op_id for op_id, _, _ in method_less} - covered == FLEET_WITHOUT_SCENARIO
    assert all("Fleet" in op_id for op_id, _, _ in method_less)


def test_fleet_operations_declare_if_match_and_refusals() -> None:
    for methods in SCHEMA["paths"].values():
        for method, op in methods.items():
            if "Fleet" not in op["operationId"]:
                continue
            header = next((p for p in op["parameters"] if p["name"] == "If-Match"), None)
            if method == "delete" or op["operationId"] in {"decideFleetRollout", "updateFleetDevice"}:
                assert header is not None and header["required"] is True, op["operationId"]
            if op["operationId"] in {"putFleetRing", "putFleetRollout"}:
                assert header is not None and header["required"] is False, op["operationId"]
            codes = {p["code"] for p in op["x-aiplex-preconditions"]}
            if header is not None and header["required"]:
                assert {"REVISION_REQUIRED", "REVISION_CONFLICT"} <= codes, op["operationId"]
