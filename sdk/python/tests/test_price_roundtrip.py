"""A price read and written back keeps the fields the SDK does not model."""

from __future__ import annotations

import copy
import json
from dataclasses import replace
from pathlib import Path
from typing import Any

from aiplex import Client, ModelPrice, ModelPriceRate
from conftest import FakeAPI

FIXTURE = Path(__file__).resolve().parents[3] / "schemas/control-plane/testdata/price_full.json"
PRICE: dict[str, Any] = json.loads(FIXTURE.read_text())["price"]


def test_price_round_trip_keeps_every_field() -> None:
    wire = copy.deepcopy(PRICE)
    wire["x_future_selector"] = {"region": "eu"}
    assert ModelPrice.from_wire(wire).to_wire() == wire


def test_put_price_after_get_changes_only_the_rate(fake_api: FakeAPI, client: Client) -> None:
    stored = copy.deepcopy(PRICE)
    stored["x_future_selector"] = {"region": "eu"}
    record = {"id": stored["id"], "revision": 4, "spec": stored}
    fake_api.route("GET", f"/api/v1/usage/prices/{stored['id']}", json=record)
    fake_api.route("PUT", f"/api/v1/usage/prices/{stored['id']}", json=record)

    got = client.get_price(stored["id"])
    meters = dict(got.price.meters)
    meters["input_tokens"] = ModelPriceRate(numerator=3000000, denominator=1000000)
    client.put_price(replace(got.price, meters=meters), revision=got.revision)

    sent = fake_api.requests[-1].body
    want = copy.deepcopy(stored)
    want["meters"]["input_tokens"] = {"numerator": 3000000, "denominator": 1000000}
    assert sent == want


def test_modeled_field_cleared_is_not_restored_from_raw() -> None:
    price = ModelPrice.from_wire(copy.deepcopy(PRICE))
    out = replace(price, service_tier=None, tiers=[]).to_wire()
    assert "service_tier" not in out and "tiers" not in out
    assert out["provider"] == "openai" and out["batch"] is True
