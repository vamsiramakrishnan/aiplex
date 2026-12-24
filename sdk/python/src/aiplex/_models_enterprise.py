"""Enterprise FinOps, self-service /me, top-up request, discount, and licensed-seat models."""

from __future__ import annotations

import copy
from dataclasses import dataclass, field
from typing import Any, ClassVar

from ._codec import (
    _WireModel,
    _decode_err,
    _expect_dict,
    _expect_list,
    _list_field,
    _map_field,
    _opt_bool,
    _opt_dict,
    _opt_int,
    _opt_str,
    _raw_field,
    _req_int,
    _req_str,
    _str_list,
    _str_map,
)
from .models import UsageSummaryGroup


# ---------------------------------------------------------------------------
# Bulk budget adjustments
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class BulkAdjustmentItem(_WireModel):
    """Single target row inside a :class:`BulkAdjustmentRequest`."""

    principal_id: str | None = None
    scope_key: str | None = None
    amount: str | None = None
    entry_id: str | None = None
    expected_revision: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS: ClassVar[dict[str, tuple[str, Any]]] = {
        "principal_id": ("principal_id", "str"),
        "scope_key": ("scope_key", "str"),
        "amount": ("amount", "str"),
        "entry_id": ("entry_id", "str"),
        "expected_revision": ("expected_revision", "int"),
    }


@dataclass(frozen=True)
class BulkAdjustmentRequest(_WireModel):
    """Request body for ``POST /api/v1/budgets/{id}/adjustments:bulk``."""

    idempotency_key: str | None = None
    dry_run: bool | None = None
    mode: str | None = None
    unit: str | None = None
    currency: str | None = None
    window_id: str | None = None
    model: str | None = None
    expires_at: str | None = None
    expires_in_seconds: int | None = None
    reason: str | None = None
    items: list[BulkAdjustmentItem] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _ALWAYS: ClassVar[frozenset[str]] = frozenset({"items"})
    _FIELDS: ClassVar[dict[str, tuple[str, Any]]] = {
        "idempotency_key": ("idempotency_key", "str"),
        "dry_run": ("dry_run", "bool"),
        "mode": ("mode", "str"),
        "unit": ("unit", "str"),
        "currency": ("currency", "str"),
        "window_id": ("window_id", "str"),
        "model": ("model", "str"),
        "expires_at": ("expires_at", "optional_timestamp"),
        "expires_in_seconds": ("expires_in_seconds", "int"),
        "reason": ("reason", "str"),
        "items": ("items", [BulkAdjustmentItem]),
    }


@dataclass(frozen=True)
class BulkAdjustmentRowResponse:
    """Per-item outcome inside a :class:`BulkAdjustmentResponse`."""

    row: int
    scope_key: str
    status: str
    principal_id: str | None = None
    mode: str | None = None
    amount: str | None = None
    adjustment_id: str | None = None
    entry_id: str | None = None
    error: str | None = None
    revision: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> BulkAdjustmentRowResponse:
        d = _expect_dict(data, "bulk_adjustment_row")
        return cls(
            row=_req_int(d, "row"),
            scope_key=_req_str(d, "scope_key"),
            status=_req_str(d, "status"),
            principal_id=_opt_str(d, "principal_id"),
            mode=_opt_str(d, "mode"),
            amount=_opt_str(d, "amount"),
            adjustment_id=_opt_str(d, "adjustment_id"),
            entry_id=_opt_str(d, "entry_id"),
            error=_opt_str(d, "error"),
            revision=_opt_int(d, "revision"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class BulkAdjustmentResponse:
    """Response from ``POST /api/v1/budgets/{id}/adjustments:bulk``."""

    id: str
    budget_id: str
    idempotency_key: str
    request_sha256: str
    created_at: str
    total: int
    applied: int
    failed: int
    dry_run: bool | None = None
    replayed: bool | None = None
    results_truncated: bool | None = None
    created_by: str | None = None
    valid: int | None = None
    invalid: int | None = None
    results: list[BulkAdjustmentRowResponse] = field(default_factory=list)
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> BulkAdjustmentResponse:
        d = _expect_dict(data, "bulk_adjustment_response")
        results_raw = d.get("results")
        results = (
            []
            if results_raw is None
            else [BulkAdjustmentRowResponse.from_wire(x) for x in _expect_list(results_raw, "results")]
        )
        return cls(
            id=_req_str(d, "id"),
            budget_id=_req_str(d, "budget_id"),
            idempotency_key=_req_str(d, "idempotency_key"),
            request_sha256=_req_str(d, "request_sha256"),
            created_at=_req_str(d, "created_at"),
            total=_req_int(d, "total"),
            applied=_req_int(d, "applied"),
            failed=_req_int(d, "failed"),
            dry_run=_opt_bool(d, "dry_run"),
            replayed=_opt_bool(d, "replayed"),
            results_truncated=_opt_bool(d, "results_truncated"),
            created_by=_opt_str(d, "created_by"),
            valid=_opt_int(d, "valid"),
            invalid=_opt_int(d, "invalid"),
            results=results,
            raw=copy.deepcopy(d),
        )


# ---------------------------------------------------------------------------
# Self-service /me budgets & usage
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class MeActiveTopUp:
    """Active temporary top-up visible on a caller's budget view."""

    id: str
    amount: str
    unit: str
    currency: str | None = None
    window_id: str | None = None
    model: str | None = None
    expires_at: str | None = None
    reason: str | None = None
    granted_by: str | None = None
    created_at: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MeActiveTopUp:
        d = _expect_dict(data, "me_active_top_up")
        return cls(
            id=_req_str(d, "id"),
            amount=_req_str(d, "amount"),
            unit=_req_str(d, "unit"),
            currency=_opt_str(d, "currency"),
            window_id=_opt_str(d, "window_id"),
            model=_opt_str(d, "model"),
            expires_at=_opt_str(d, "expires_at"),
            reason=_opt_str(d, "reason"),
            granted_by=_opt_str(d, "granted_by"),
            created_at=_opt_str(d, "created_at"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class MeBudgetWindow:
    """Window slice on a caller's self-service budget entry."""

    id: str | None = None
    limit: str | None = None
    spent: str | None = None
    held: str | None = None
    remaining: str | None = None
    over_limit: bool | None = None
    window_start: str | None = None
    window_end: str | None = None
    unknown_held: str | None = None
    unknown_attempts: int | None = None
    #: Requests in ``spent`` that were settled with an estimate.
    estimated_requests: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MeBudgetWindow:
        d = _expect_dict(data, "me_budget_window")
        return cls(
            id=_opt_str(d, "id"),
            limit=_opt_str(d, "limit"),
            spent=_opt_str(d, "spent"),
            held=_opt_str(d, "held"),
            remaining=_opt_str(d, "remaining"),
            over_limit=_opt_bool(d, "over_limit"),
            window_start=_opt_str(d, "window_start"),
            window_end=_opt_str(d, "window_end"),
            unknown_held=_opt_str(d, "unknown_held"),
            unknown_attempts=_opt_int(d, "unknown_attempts"),
            estimated_requests=_opt_int(d, "estimated_requests"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class MeBudget:
    """Caller-visible budget balance returned by ``GET /api/v1/me/budgets``."""

    id: str
    tier_category: str
    unit: str
    counters: str
    can_request_top_up: bool
    display_name: str | None = None
    partition: str | None = None
    scope_key: str | None = None
    override_group: str | None = None
    currency: str | None = None
    limit: str | None = None
    spent: str | None = None
    held: str | None = None
    remaining: str | None = None
    over_limit: bool | None = None
    window_id: str | None = None
    window_start: str | None = None
    window_end: str | None = None
    unknown_held: str | None = None
    unknown_attempts: int | None = None
    #: Requests in ``spent`` that were settled with an estimate.
    estimated_requests: int | None = None
    windows: list[MeBudgetWindow] = field(default_factory=list)
    active_top_ups: list[MeActiveTopUp] = field(default_factory=list)
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MeBudget:
        d = _expect_dict(data, "me_budget")
        can_req = _opt_bool(d, "can_request_top_up")
        if can_req is None:
            raise _decode_err("missing required boolean field 'can_request_top_up'")
        windows_raw = d.get("windows")
        windows = (
            []
            if windows_raw is None
            else [MeBudgetWindow.from_wire(x) for x in _expect_list(windows_raw, "windows")]
        )
        top_ups_raw = d.get("active_top_ups")
        top_ups = (
            []
            if top_ups_raw is None
            else [MeActiveTopUp.from_wire(x) for x in _expect_list(top_ups_raw, "active_top_ups")]
        )
        return cls(
            id=_req_str(d, "id"),
            tier_category=_req_str(d, "tier_category"),
            unit=_req_str(d, "unit"),
            counters=_req_str(d, "counters"),
            can_request_top_up=can_req,
            display_name=_opt_str(d, "display_name"),
            partition=_opt_str(d, "partition"),
            scope_key=_opt_str(d, "scope_key"),
            override_group=_opt_str(d, "override_group"),
            currency=_opt_str(d, "currency"),
            limit=_opt_str(d, "limit"),
            spent=_opt_str(d, "spent"),
            held=_opt_str(d, "held"),
            remaining=_opt_str(d, "remaining"),
            over_limit=_opt_bool(d, "over_limit"),
            window_id=_opt_str(d, "window_id"),
            window_start=_opt_str(d, "window_start"),
            window_end=_opt_str(d, "window_end"),
            unknown_held=_opt_str(d, "unknown_held"),
            unknown_attempts=_opt_int(d, "unknown_attempts"),
            estimated_requests=_opt_int(d, "estimated_requests"),
            windows=windows,
            active_top_ups=top_ups,
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class MeBudgetCategoryRollup:
    """Category summary row in :class:`MeBudgetsResponse`."""

    tier_category: str
    unit: str
    budget_count: int
    has_unknown: bool
    currency: str | None = None
    limit: str | None = None
    spent: str | None = None
    held: str | None = None
    remaining: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MeBudgetCategoryRollup:
        d = _expect_dict(data, "me_budget_category_rollup")
        has_unknown = _opt_bool(d, "has_unknown")
        if has_unknown is None:
            raise _decode_err("missing required boolean field 'has_unknown'")
        return cls(
            tier_category=_req_str(d, "tier_category"),
            unit=_req_str(d, "unit"),
            budget_count=_req_int(d, "budget_count"),
            has_unknown=has_unknown,
            currency=_opt_str(d, "currency"),
            limit=_opt_str(d, "limit"),
            spent=_opt_str(d, "spent"),
            held=_opt_str(d, "held"),
            remaining=_opt_str(d, "remaining"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class TopUpSurveyQuestion:
    """Survey prompt returned when requesting a budget top-up."""

    key: str
    prompt: str
    required: bool | None = None
    allowed_values: list[str] = field(default_factory=list)
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TopUpSurveyQuestion:
        d = _expect_dict(data, "top_up_survey_question")
        return cls(
            key=_req_str(d, "key"),
            prompt=_req_str(d, "prompt"),
            required=_opt_bool(d, "required"),
            allowed_values=_str_list(d, "allowed_values"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class MeBudgetsResponse:
    """Self-service caller budget view returned by ``GET /api/v1/me/budgets``."""

    principal_id: str
    as_of: str
    principal_display: str | None = None
    budgets: list[MeBudget] = field(default_factory=list)
    summary: list[MeBudgetCategoryRollup] = field(default_factory=list)
    survey_questions: list[TopUpSurveyQuestion] = field(default_factory=list)
    top_up_url: str | None = None
    #: True when ``unknown_held`` and ``unknown_attempts`` are lower bounds.
    unknown_incomplete: bool = False
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MeBudgetsResponse:
        d = _expect_dict(data, "me_budgets_response")
        budgets_raw = d.get("budgets")
        summary_raw = d.get("summary")
        questions_raw = d.get("survey_questions")
        return cls(
            principal_id=_req_str(d, "principal_id"),
            as_of=_req_str(d, "as_of"),
            principal_display=_opt_str(d, "principal_display"),
            budgets=(
                []
                if budgets_raw is None
                else [MeBudget.from_wire(x) for x in _expect_list(budgets_raw, "budgets")]
            ),
            summary=(
                []
                if summary_raw is None
                else [MeBudgetCategoryRollup.from_wire(x) for x in _expect_list(summary_raw, "summary")]
            ),
            survey_questions=(
                []
                if questions_raw is None
                else [TopUpSurveyQuestion.from_wire(x) for x in _expect_list(questions_raw, "survey_questions")]
            ),
            top_up_url=_opt_str(d, "top_up_url"),
            unknown_incomplete=bool(_opt_bool(d, "unknown_incomplete")),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class MeUsageResponse:
    """Self-service usage summary returned by ``GET /api/v1/me/usage``."""

    principal_id: str
    bucket: str
    totals: UsageSummaryGroup
    records_scanned: int
    truncated: bool
    completeness: dict[str, Any] = field(default_factory=dict)
    principal_display: str | None = None
    since: str | None = None
    until: str | None = None
    by_model: list[UsageSummaryGroup] = field(default_factory=list)
    by_billing_tier: list[UsageSummaryGroup] = field(default_factory=list)
    by_workflow_loop: list[UsageSummaryGroup] = field(default_factory=list)
    by_window: list[UsageSummaryGroup] = field(default_factory=list)
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MeUsageResponse:
        d = _expect_dict(data, "me_usage_response")
        totals_raw = d.get("totals")
        if totals_raw is None:
            raise _decode_err("missing required object field 'totals'")
        truncated = _opt_bool(d, "truncated")
        if truncated is None:
            raise _decode_err("missing required boolean field 'truncated'")
        comp_raw = _opt_dict(d, "completeness")
        if comp_raw is None:
            raise _decode_err("missing required object field 'completeness'")

        def parse_groups(key: str) -> list[UsageSummaryGroup]:
            raw = d.get(key)
            if raw is None:
                return []
            return [UsageSummaryGroup.from_wire(item) for item in _expect_list(raw, key)]

        return cls(
            principal_id=_req_str(d, "principal_id"),
            principal_display=_opt_str(d, "principal_display"),
            bucket=_req_str(d, "bucket"),
            since=_opt_str(d, "since"),
            until=_opt_str(d, "until"),
            by_model=parse_groups("by_model"),
            by_billing_tier=parse_groups("by_billing_tier"),
            by_workflow_loop=parse_groups("by_workflow_loop"),
            by_window=parse_groups("by_window"),
            totals=UsageSummaryGroup.from_wire(totals_raw),
            records_scanned=_req_int(d, "records_scanned"),
            truncated=truncated,
            completeness=copy.deepcopy(comp_raw),
            raw=copy.deepcopy(d),
        )


# ---------------------------------------------------------------------------
# Top-up requests
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class TopUpReceipt:
    """Cryptographic receipt attached to a decided top-up request."""

    signed: bool
    recorded_at: str
    key_id: str | None = None
    payload_sha256: str | None = None
    signature: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TopUpReceipt:
        d = _expect_dict(data, "top_up_receipt")
        signed = _opt_bool(d, "signed")
        if signed is None:
            raise _decode_err("missing required boolean field 'signed'")
        return cls(
            signed=signed,
            recorded_at=_req_str(d, "recorded_at"),
            key_id=_opt_str(d, "key_id"),
            payload_sha256=_opt_str(d, "payload_sha256"),
            signature=_opt_str(d, "signature"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class TopUpRequest:
    """Self-service or admin budget top-up request."""

    id: str
    tenant_id: str
    budget_id: str
    scope_key: str
    principal_id: str
    unit: str
    requested_amount: str
    justification: str
    status: str
    created_at: str
    updated_at: str
    expires_at: str
    override_group: str | None = None
    principal_display: str | None = None
    window_id: str | None = None
    window_start: str | None = None
    window_end: str | None = None
    currency: str | None = None
    approved_amount: str | None = None
    survey_responses: dict[str, str] = field(default_factory=dict)
    approver_groups: list[str] = field(default_factory=list)
    approver_roles: list[str] = field(default_factory=list)
    pending_decision: str | None = None
    decided_by: str | None = None
    decided_at: str | None = None
    approver_note: str | None = None
    adjustment_id: str | None = None
    adjustment_entry_id: str | None = None
    receipt: TopUpReceipt | None = None
    revision: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TopUpRequest:
        d = _expect_dict(data, "top_up_request")
        return cls(
            id=_req_str(d, "id"),
            tenant_id=_req_str(d, "tenant_id"),
            budget_id=_req_str(d, "budget_id"),
            scope_key=_req_str(d, "scope_key"),
            principal_id=_req_str(d, "principal_id"),
            unit=_req_str(d, "unit"),
            requested_amount=_req_str(d, "requested_amount"),
            justification=_req_str(d, "justification"),
            status=_req_str(d, "status"),
            created_at=_req_str(d, "created_at"),
            updated_at=_req_str(d, "updated_at"),
            expires_at=_req_str(d, "expires_at"),
            override_group=_opt_str(d, "override_group"),
            principal_display=_opt_str(d, "principal_display"),
            window_id=_opt_str(d, "window_id"),
            window_start=_opt_str(d, "window_start"),
            window_end=_opt_str(d, "window_end"),
            currency=_opt_str(d, "currency"),
            approved_amount=_opt_str(d, "approved_amount"),
            survey_responses=_str_map(d, "survey_responses"),
            approver_groups=_str_list(d, "approver_groups"),
            approver_roles=_str_list(d, "approver_roles"),
            pending_decision=_opt_str(d, "pending_decision"),
            decided_by=_opt_str(d, "decided_by"),
            decided_at=_opt_str(d, "decided_at"),
            approver_note=_opt_str(d, "approver_note"),
            adjustment_id=_opt_str(d, "adjustment_id"),
            adjustment_entry_id=_opt_str(d, "adjustment_entry_id"),
            receipt=TopUpReceipt.from_wire(d["receipt"]) if d.get("receipt") is not None else None,
            revision=_opt_int(d, "revision"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class TopUpRequestList:
    """List wrapper returned by top-up request list endpoints."""

    top_up_requests: list[TopUpRequest] = field(default_factory=list)
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TopUpRequestList:
        d = _expect_dict(data, "top_up_request_list")
        items_raw = d.get("top_up_requests")
        items = (
            []
            if items_raw is None
            else [TopUpRequest.from_wire(x) for x in _expect_list(items_raw, "top_up_requests")]
        )
        return cls(top_up_requests=items, raw=copy.deepcopy(d))


@dataclass(frozen=True)
class CreateTopUpRequestBody(_WireModel):
    """Request body for ``POST /api/v1/me/top-up-requests``."""

    budget_id: str | None = None
    window_id: str | None = None
    requested_amount: str | None = None
    justification: str | None = None
    survey_responses: dict[str, str] = _map_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS: ClassVar[dict[str, tuple[str, Any]]] = {
        "budget_id": ("budget_id", "str"),
        "window_id": ("window_id", "str"),
        "requested_amount": ("requested_amount", "str"),
        "justification": ("justification", "str"),
        "survey_responses": ("survey_responses", "str_map"),
    }


@dataclass(frozen=True)
class DecideTopUpRequestBody(_WireModel):
    """Request body for ``POST /api/v1/top-up-requests/{id}/decide``."""

    decision: str | None = None
    approved_amount: str | None = None
    note: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS: ClassVar[dict[str, tuple[str, Any]]] = {
        "decision": ("decision", "str"),
        "approved_amount": ("approved_amount", "str"),
        "note": ("note", "str"),
    }


# ---------------------------------------------------------------------------
# Usage productivity reporting
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class ProductivityReportRequest(_WireModel):
    """Request body for ``POST /api/v1/usage/productivity``."""

    plane: str | None = None
    provider: str | None = None
    model_id: str | None = None
    access_point_id: str | None = None
    request_id: str | None = None
    parent_request_id: str | None = None
    client_request_id: str | None = None
    trace_id: str | None = None
    session_id: str | None = None
    harness: str | None = None
    harness_version: str | None = None
    workflow_loop: str | None = None
    started_at: str | None = None
    finished_at: str | None = None
    productivity: dict[str, Any] | None = None
    tool_calls_accepted: int | None = None
    tool_calls_modified: int | None = None
    tool_calls_rejected: int | None = None
    pr_correlation_id: str | None = None
    pr_state: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS: ClassVar[dict[str, tuple[str, Any]]] = {
        "plane": ("plane", "str"),
        "provider": ("provider", "str"),
        "model_id": ("model_id", "str"),
        "access_point_id": ("access_point_id", "str"),
        "request_id": ("request_id", "str"),
        "parent_request_id": ("parent_request_id", "str"),
        "client_request_id": ("client_request_id", "str"),
        "trace_id": ("trace_id", "str"),
        "session_id": ("session_id", "str"),
        "harness": ("harness", "str"),
        "harness_version": ("harness_version", "str"),
        "workflow_loop": ("workflow_loop", "str"),
        "started_at": ("started_at", "optional_timestamp"),
        "finished_at": ("finished_at", "optional_timestamp"),
        "productivity": ("productivity", "dict"),
        "tool_calls_accepted": ("tool_calls_accepted", "int"),
        "tool_calls_modified": ("tool_calls_modified", "int"),
        "tool_calls_rejected": ("tool_calls_rejected", "int"),
        "pr_correlation_id": ("pr_correlation_id", "str"),
        "pr_state": ("pr_state", "str"),
    }


# ---------------------------------------------------------------------------
# Contract discounts
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class ContractDiscount(_WireModel):
    """Contract discount specification for FinOps net-cost metering."""

    id: str | None = None
    display_name: str | None = None
    provider: str | None = None
    surface_id: str | None = None
    model_prefix: str | None = None
    effective_from: str | None = None
    effective_to: str | None = None
    discount_pct: str | None = None
    priority: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS: ClassVar[dict[str, tuple[str, Any]]] = {
        "id": ("id", "str"),
        "display_name": ("display_name", "str"),
        "provider": ("provider", "str"),
        "surface_id": ("surface_id", "str"),
        "model_prefix": ("model_prefix", "str"),
        "effective_from": ("effective_from", "optional_timestamp"),
        "effective_to": ("effective_to", "optional_timestamp"),
        "discount_pct": ("discount_pct", "str"),
        "priority": ("priority", "int"),
    }


@dataclass(frozen=True)
class ContractDiscountRecord:
    """Stored contract discount record with optimistic concurrency revision."""

    id: str
    revision: int
    spec: ContractDiscount
    tenant_id: str | None = None
    kind: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ContractDiscountRecord:
        d = _expect_dict(data, "contract_discount_record")
        spec_raw = d.get("spec")
        if spec_raw is None:
            raise _decode_err("missing required object field 'spec'")
        return cls(
            id=_req_str(d, "id"),
            revision=_req_int(d, "revision"),
            spec=ContractDiscount.from_wire(spec_raw),
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            raw=copy.deepcopy(d),
        )


# ---------------------------------------------------------------------------
# Licensed seats
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class LicensedSeat(_WireModel):
    """Licensed-seat allocation specification."""

    principal_id: str | None = None
    display_name: str | None = None
    groups: list[str] = _list_field()
    license_tier: str | None = None
    active: bool | None = None
    updated_at: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS: ClassVar[dict[str, tuple[str, Any]]] = {
        "principal_id": ("principal_id", "str"),
        "display_name": ("display_name", "str"),
        "groups": ("groups", "strs"),
        "license_tier": ("license_tier", "str"),
        "active": ("active", "bool"),
        "updated_at": ("updated_at", "optional_timestamp"),
    }


@dataclass(frozen=True)
class LicensedSeatRecord:
    """Stored licensed-seat record with optimistic concurrency revision."""

    id: str
    revision: int
    spec: LicensedSeat
    tenant_id: str | None = None
    kind: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> LicensedSeatRecord:
        d = _expect_dict(data, "licensed_seat_record")
        spec_raw = d.get("spec")
        if spec_raw is None:
            raise _decode_err("missing required object field 'spec'")
        return cls(
            id=_req_str(d, "id"),
            revision=_req_int(d, "revision"),
            spec=LicensedSeat.from_wire(spec_raw),
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class BulkLicensedSeatsRequest(_WireModel):
    """Request body for ``PUT /api/v1/usage/licensed-seats``."""

    seats: list[LicensedSeat] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _ALWAYS: ClassVar[frozenset[str]] = frozenset({"seats"})
    _FIELDS: ClassVar[dict[str, tuple[str, Any]]] = {
        "seats": ("seats", [LicensedSeat]),
    }


@dataclass(frozen=True)
class BulkLicensedSeatsRowError:
    """Row error entry inside :class:`BulkLicensedSeatsResponse`."""

    index: int
    error: str
    seat_id: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> BulkLicensedSeatsRowError:
        d = _expect_dict(data, "bulk_licensed_seats_row_error")
        return cls(
            index=_req_int(d, "index"),
            error=_req_str(d, "error"),
            seat_id=_opt_str(d, "seat_id"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class BulkLicensedSeatsResponse:
    """Summary response from ``PUT /api/v1/usage/licensed-seats``."""

    total: int
    created: int
    updated: int
    failed: int
    errors: list[BulkLicensedSeatsRowError] = field(default_factory=list)
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> BulkLicensedSeatsResponse:
        d = _expect_dict(data, "bulk_licensed_seats_response")
        errs_raw = d.get("errors")
        errs = (
            []
            if errs_raw is None
            else [BulkLicensedSeatsRowError.from_wire(x) for x in _expect_list(errs_raw, "errors")]
        )
        return cls(
            total=_req_int(d, "total"),
            created=_req_int(d, "created"),
            updated=_req_int(d, "updated"),
            failed=_req_int(d, "failed"),
            errors=errs,
            raw=copy.deepcopy(d),
        )
