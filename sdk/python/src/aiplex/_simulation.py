"""Typed simulation reports shared by the synchronous and asynchronous clients."""

from __future__ import annotations

import re
from dataclasses import dataclass
from typing import Any, Literal, cast

from ._codec import _decode_err, _expect_dict, _expect_list, _opt_str, _req_str, _serialize_wire_value, _str_list
from .models import AccessPolicy

Verdict = Literal["eligible", "blocked", "uncertain"]


def simulation_body(model: str, candidate: AccessPolicy | dict[str, Any] | None) -> dict[str, Any]:
    if not isinstance(model, str) or not model.strip():
        raise ValueError("model is required")
    body: dict[str, Any] = {"model": model}
    if candidate is not None:
        if not isinstance(candidate, (AccessPolicy, dict)):
            raise ValueError("candidate must be an AccessPolicy or dict")
        body["candidate"] = _serialize_wire_value(candidate)
    return body


@dataclass(frozen=True)
class SimulationCandidate:
    surface_ref: str
    native_model: str
    operation: str
    reason: str
    breaker: str
    decision: Verdict
    explanation: str
    policy_id: str | None
    rule_id: str | None
    budget_ids: list[str]
    budget_known: bool
    price_known: bool
    price_amount: str | None
    price_currency: str | None
    code: str | None = None
    """The ``X-Aiplex-Error-Code`` a call would get, when a single refusal decided."""

    @classmethod
    def from_wire(cls, raw: Any) -> SimulationCandidate:
        data = _expect_dict(raw, "simulation candidate")
        fields = {k: _req_str(data, k) for k in ("surface_ref", "native_model", "reason", "explanation")}
        decision, breaker, operation = (_req_str(data, k) for k in ("decision", "breaker", "operation"))
        if (not all(v.strip() for v in fields.values()) or decision not in ("eligible", "blocked", "uncertain")
                or breaker not in ("closed", "open", "half_open", "disabled")):
            raise _decode_err("invalid simulation candidate")
        _expect_list(data.get("budget_ids"), "budget_ids")
        budgets = _str_list(data, "budget_ids")
        known, priced = data.get("budget_known"), data.get("price_known")
        if not isinstance(known, bool) or not isinstance(priced, bool) or "" in budgets or (budgets and not known):
            raise _decode_err("invalid simulation budget or price evidence")
        amount, currency = _opt_str(data, "price_amount"), _opt_str(data, "price_currency")
        if priced:
            if not re.fullmatch(r"(0|[1-9][0-9]*)(\.[0-9]{1,18})?", amount or "") or not re.fullmatch(r"[A-Z]{3}", currency or ""):
                raise _decode_err("invalid simulation comparison price")
        elif "price_amount" in data or "price_currency" in data:
            raise _decode_err("unexpected price for an unpriced simulation candidate")
        if decision == "eligible" and (not operation or not known or breaker in ("open", "half_open")
                                       or fields["reason"] == "excluded_price_unknown"):
            raise _decode_err("inconsistent eligible simulation candidate")
        return cls(**fields, operation=operation, decision=cast(Verdict, decision), breaker=breaker,
                   policy_id=_req_str(data, "policy_id") if "policy_id" in data else None,
                   rule_id=_req_str(data, "rule_id") if "rule_id" in data else None,
                   code=_req_str(data, "code") if "code" in data else None,
                   budget_ids=budgets, budget_known=known, price_known=priced, price_amount=amount, price_currency=currency)


@dataclass(frozen=True)
class Simulation:
    """Static policy and route eligibility. No quota has been reserved."""

    access_point_id: str
    model: str
    strategy: str
    outcome: Verdict
    candidates: list[SimulationCandidate]
    notes: list[str]

    @classmethod
    def from_wire(cls, raw: Any, access_point_id: str, model: str) -> Simulation:
        data = _expect_dict(raw, "simulation")
        rows = _expect_list(data.get("candidates"), "candidates")
        notes, strategy = _str_list(data, "notes"), _req_str(data, "strategy")
        if (not access_point_id or not model or data.get("access_point_id") != access_point_id
                or data.get("model") != model or not notes or "" in notes or len(rows) > 8
                or strategy not in ("priority", "weighted", "lowest_cost")):
            raise _decode_err("incomplete simulation or mismatched access point or model")
        candidates = [SimulationCandidate.from_wire(row) for row in rows]
        decisions = {c.decision for c in candidates}
        outcome: Verdict = "uncertain" if "uncertain" in decisions else "eligible" if "eligible" in decisions else "blocked"
        if data.get("outcome") != outcome:
            raise _decode_err("inconsistent simulation outcome")
        return cls(access_point_id, model, strategy, outcome, candidates, notes)
