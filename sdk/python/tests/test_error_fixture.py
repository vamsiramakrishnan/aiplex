"""The shared error fixture: Go, Python and TypeScript classify refusals alike."""

from __future__ import annotations

import json
import pickle
from pathlib import Path
from typing import Any

import httpx
import pytest

from aiplex import AiplexError, Client, parse_retry_after

FIXTURE = Path(__file__).resolve().parents[3] / "schemas/control-plane/testdata/errors.json"
CASES: list[dict[str, Any]] = json.loads(FIXTURE.read_text())["cases"]


def test_fixture_has_cases() -> None:
    assert CASES


@pytest.mark.parametrize("case", CASES, ids=[c["name"] for c in CASES])
def test_client_classifies_refusal(case: dict[str, Any]) -> None:
    def respond(_: httpx.Request) -> httpx.Response:
        headers = dict(case["headers"])
        if "text" in case:
            return httpx.Response(case["status"], headers=headers, content=case["text"].encode())
        headers.setdefault("Content-Type", "application/json")
        return httpx.Response(case["status"], headers=headers, content=json.dumps(case["body"]).encode())

    with httpx.Client(transport=httpx.MockTransport(respond)) as transport:
        client = Client("https://aiplex.invalid", "fixture-token-0000", http_client=transport)
        with pytest.raises(AiplexError) as caught:
            client.get_budget("b")
    err = caught.value
    want = case["expect"]
    assert err.status_code == case["status"]
    assert err.code == want["code"]
    assert err.is_budget_exhausted is (want["code"] == "QUOTA_BUDGET_EXHAUSTED")
    if "details" in want:
        assert err.details == want["details"]
    assert err.is_revision_conflict is want["revision_conflict"]
    assert err.is_revision_required is want["revision_required"]
    assert err.retry_after == want["retry_after_seconds"]
    assert err.request_id == want["request_id"]
    assert err.attempt_id == want.get("attempt_id")
    assert err.etag == want.get("etag")
    restored = pickle.loads(pickle.dumps(err))
    assert (restored.attempt_id, restored.etag) == (err.attempt_id, err.etag)
    assert (restored.code, restored.retry_after, restored.is_revision_conflict) == (err.code, err.retry_after, err.is_revision_conflict)


def test_parse_retry_after() -> None:
    now = 1796364000.0  # Fri, 04 Dec 2026 06:00:00 GMT
    assert parse_retry_after("60") == 60.0
    assert parse_retry_after(" 0 ") == 0.0
    assert parse_retry_after("Fri, 04 Dec 2026 06:00:30 GMT", now) == 30.0
    assert parse_retry_after("Fri, 04 Dec 2026 05:00:00 GMT", now) == 0.0
    for bad in (None, "", "soon", "1.5", "-5"):
        assert parse_retry_after(bad) is None


def test_nested_error_envelope() -> None:
    def respond(_: httpx.Request) -> httpx.Response:
        return httpx.Response(502, json={"error": {"code": "upstream_error", "message": "model unavailable"}})

    with httpx.Client(transport=httpx.MockTransport(respond)) as transport:
        client = Client("https://aiplex.invalid", "fixture-token-0000", http_client=transport)
        with pytest.raises(AiplexError) as caught:
            client.get_budget("b")
    assert (caught.value.code, caught.value.message) == ("upstream_error", "model unavailable")


@pytest.mark.parametrize("digits", [400, 5000])
def test_oversized_retry_after_preserves_api_refusal(digits: int) -> None:
    def respond(_: httpx.Request) -> httpx.Response:
        return httpx.Response(
            503,
            headers={"Retry-After": "9" * digits, "X-Aiplex-Request-Id": "req-authority-unavailable"},
            json={"code": "AUTHORIZATION_UNAVAILABLE", "message": "current execution authority is unavailable"},
        )

    with httpx.Client(transport=httpx.MockTransport(respond)) as transport:
        client = Client("https://aiplex.invalid", "fixture-token-0000", http_client=transport)
        with pytest.raises(AiplexError) as caught:
            client.get_budget("b")
    err = caught.value
    assert err.status_code == 503
    assert err.code == "AUTHORIZATION_UNAVAILABLE"
    assert err.message == "current execution authority is unavailable"
    assert err.request_id == "req-authority-unavailable"
    assert err.retry_after is None
