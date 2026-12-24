"""Sync and async client mixins for Enterprise FinOps, self-service, and seats."""

from __future__ import annotations

import re
from collections.abc import Sequence
from typing import Any

from ._client_wave4 import (
    _USE_DEFAULT_TIMEOUT,
    _clean_optional_param,
    _expect_array_or_null,
    _quote_segment,
    _validate_non_negative_revision,
    _validate_positive_revision,
    _validate_usage_limit,
)
from ._codec import _serialize_wire_value
from ._models_enterprise import (
    BulkAdjustmentRequest,
    BulkAdjustmentResponse,
    BulkLicensedSeatsRequest,
    BulkLicensedSeatsResponse,
    ContractDiscount,
    ContractDiscountRecord,
    CreateTopUpRequestBody,
    DecideTopUpRequestBody,
    LicensedSeat,
    LicensedSeatRecord,
    MeBudgetsResponse,
    MeUsageResponse,
    ProductivityReportRequest,
    TopUpRequest,
    TopUpRequestList,
)
from .models import UsageFilter, UsageRecord

_VALID_BUCKETS = frozenset({"hour", "day"})
_VALID_EXPORT_FORMATS = frozenset({"csv", "jsonl"})
_TAG_GROUP = re.compile(r"^tag:[a-z][a-z0-9_.-]{0,31}$")
_VALID_EXPORT_GROUP_BY = frozenset(
    {
        "plane",
        "provider",
        "model_id",
        "tool_name",
        "resource_id",
        "operation",
        "skill",
        "resource_digest",
        "actor_id",
        "principal_id",
        "client_id",
        "access_point_id",
        "caller_kind",
        "budget",
        "status",
        "source",
        "error_class",
        "policy_id",
        "policy_rule",
        "usage_bound",
        "batch",
        "hook_decision",
        "harness",
        "billing_tier",
        "workflow_loop",
        "actor_origin",
    }
)


def _body_dict(value: Any, name: str) -> dict[str, Any]:
    if hasattr(value, "to_wire"):
        body = value.to_wire()
    elif isinstance(value, dict):
        body = _serialize_wire_value(value)
    else:
        raise ValueError(f"{name} must be a model or dict")
    if not isinstance(body, dict):
        raise ValueError(f"{name} must serialize to an object")
    return body


def _normalize_group_list(value: Sequence[str] | str | None, field: str) -> list[str] | None:
    if value is None:
        return None
    if isinstance(value, str):
        raw_items: Sequence[Any] = value.split(",")
    elif isinstance(value, Sequence):
        raw_items = value
    else:
        raise ValueError(f"{field} must be a sequence of strings or comma-separated string")
    cleaned: list[str] = []
    seen: set[str] = set()
    for raw_entry in raw_items:
        if not isinstance(raw_entry, str):
            raise ValueError(f"{field} entries must be strings")
        entry = raw_entry.strip()
        if not entry:
            continue
        if entry not in _VALID_EXPORT_GROUP_BY and not _TAG_GROUP.match(entry):
            raise ValueError(f"invalid {field} field: {entry!r}")
        if entry in seen:
            raise ValueError(f"duplicate {field} field: {entry!r}")
        seen.add(entry)
        cleaned.append(entry)
    return cleaned


def _build_my_usage_params(
    *,
    principal_id: str | None = None,
    since: str | None = None,
    until: str | None = None,
    bucket: str | None = None,
    model_id: str | None = None,
    provider: str | None = None,
    billing_tier: str | None = None,
    workflow_loop: str | None = None,
    source: str | None = None,
    merge_sources: bool | None = None,
) -> dict[str, str]:
    params: dict[str, str] = {}
    for key, val in (
        ("principal_id", principal_id),
        ("since", since),
        ("until", until),
        ("model_id", model_id),
        ("provider", provider),
        ("billing_tier", billing_tier),
        ("workflow_loop", workflow_loop),
        ("source", source),
    ):
        cleaned = _clean_optional_param(val, key)
        if cleaned is not None:
            params[key] = cleaned
    if bucket is not None and bucket != "":
        if not isinstance(bucket, str) or bucket not in _VALID_BUCKETS:
            raise ValueError(f"invalid bucket: {bucket!r}")
        params["bucket"] = bucket
    if merge_sources is not None:
        if not isinstance(merge_sources, bool):
            raise ValueError("merge_sources must be a bool")
        params["merge_sources"] = "true" if merge_sources else "false"
    return params


def _build_top_up_list_params(
    *,
    status: str | None = None,
    principal_id: str | None = None,
    budget_id: str | None = None,
    limit: int | None = None,
) -> dict[str, str]:
    _validate_usage_limit(limit)
    params: dict[str, str] = {}
    for key, val in (
        ("status", status),
        ("principal_id", principal_id),
        ("budget_id", budget_id),
    ):
        cleaned = _clean_optional_param(val, key)
        if cleaned is not None:
            params[key] = cleaned
    if limit is not None:
        params["limit"] = str(limit)
    return params


def _build_export_usage_request(
    filter: UsageFilter | None = None,
    *,
    format: str | None = None,
    group: str | None = None,
    group_by: Sequence[str] | str | None = None,
    by: Sequence[str] | str | None = None,
    bucket: str | None = None,
    merge_sources: bool | None = None,
    include_zero_usage_seats: bool | None = None,
    tags: dict[str, str] | None = None,
) -> tuple[dict[str, str], dict[str, str]]:
    if filter is not None and not isinstance(filter, UsageFilter):
        raise ValueError("filter must be a UsageFilter")
    params = filter.to_query() if filter is not None else {}
    if tags is not None:
        if not isinstance(tags, dict):
            raise ValueError("tags must be a dict of string keys and values")
        for key, value in tags.items():
            if not isinstance(key, str) or not isinstance(value, str):
                raise ValueError("tags keys and values must be strings")
            params["tag." + key] = value
    if format is not None:
        if not isinstance(format, str) or format not in _VALID_EXPORT_FORMATS:
            raise ValueError(f"invalid export format: {format!r}")
        params["format"] = format
    cleaned_group = _clean_optional_param(group, "group")
    if cleaned_group is not None:
        params["group"] = cleaned_group
    group_by_list = _normalize_group_list(group_by, "group_by")
    by_list = _normalize_group_list(by, "by")
    if group_by_list is not None and by_list is not None and group_by_list != by_list:
        raise ValueError("conflicting group_by and by values")
    if group_by_list:
        params["group_by"] = ",".join(group_by_list)
    if by_list:
        params["by"] = ",".join(by_list)
    if bucket is not None and bucket != "":
        if not isinstance(bucket, str) or bucket not in _VALID_BUCKETS:
            raise ValueError(f"invalid bucket: {bucket!r}")
        params["bucket"] = bucket
    if merge_sources is not None:
        if not isinstance(merge_sources, bool):
            raise ValueError("merge_sources must be a bool")
        params["merge_sources"] = "true" if merge_sources else "false"
    if include_zero_usage_seats is not None:
        if not isinstance(include_zero_usage_seats, bool):
            raise ValueError("include_zero_usage_seats must be a bool")
        params["include_zero_usage_seats"] = "true" if include_zero_usage_seats else "false"

    if format == "jsonl":
        accept = "application/x-ndjson, application/json;q=0.8"
    elif format == "csv":
        accept = "text/csv, application/json;q=0.8"
    else:
        accept = "text/csv, application/x-ndjson, application/json;q=0.8"
    return params, {"Accept": accept}


def _resolve_put_contract_discount_args(
    discount_or_id: ContractDiscount | dict[str, Any] | str,
    discount_or_revision: ContractDiscount | dict[str, Any] | int = 0,
    revision: int = 0,
) -> tuple[str, dict[str, Any], int]:
    if isinstance(discount_or_id, str):
        discount_id = discount_or_id
        spec_obj = discount_or_revision
        rev = revision
    else:
        spec_obj = discount_or_id
        if isinstance(discount_or_revision, bool) or not isinstance(discount_or_revision, int):
            raise ValueError("revision must be a non-negative integer")
        rev = discount_or_revision
        if hasattr(spec_obj, "id"):
            discount_id = getattr(spec_obj, "id")
        elif isinstance(spec_obj, dict):
            discount_id = spec_obj.get("id")
        else:
            discount_id = None
        if not isinstance(discount_id, str) or not discount_id.strip():
            raise ValueError("discount.id must be a non-empty string")
    quoted = _quote_segment(discount_id, "id")
    _validate_non_negative_revision(rev)
    body = _body_dict(spec_obj, "discount")
    return quoted, body, rev


class _ClientEnterpriseMixin:
    """Synchronous enterprise FinOps, self-service, and licensed-seat methods."""

    _request: Any
    _request_text: Any

    def bulk_budget_adjustments(
        self,
        budget_id: str,
        request: BulkAdjustmentRequest | dict[str, Any],
    ) -> BulkAdjustmentResponse:
        """Validate or apply per-principal budget adjustments.

        One request holds up to 20,000 rows and 16 MiB. The API carries an
        accepted request out even if the caller gives up. Send about 1,000 rows
        at a time, or raise the client's 30 s ``timeout``, and repeat a request
        that got no answer unchanged: the API applies an ``idempotency_key``
        once and answers a repeat with the first result. Until there is one, a
        repeat gets 409 ``BULK_ADJUSTMENT_PENDING``. After the ``retry_after``
        of that error, a repeat finishes a request that a stopped server left
        undone.
        """
        quoted = _quote_segment(budget_id, "budget_id")
        body = _body_dict(request, "request")
        return BulkAdjustmentResponse.from_wire(
            self._request("POST", f"/api/v1/budgets/{quoted}/adjustments:bulk", json_body=body)
        )

    def my_budgets(self) -> MeBudgetsResponse:
        """Return the authenticated caller's self-service budget balances."""
        return MeBudgetsResponse.from_wire(self._request("GET", "/api/v1/me/budgets"))

    def my_usage(
        self,
        *,
        principal_id: str | None = None,
        since: str | None = None,
        until: str | None = None,
        bucket: str | None = None,
        model_id: str | None = None,
        provider: str | None = None,
        billing_tier: str | None = None,
        workflow_loop: str | None = None,
        source: str | None = None,
        merge_sources: bool | None = None,
    ) -> MeUsageResponse:
        """Return the authenticated caller's self-service usage summary."""
        params = _build_my_usage_params(
            principal_id=principal_id,
            since=since,
            until=until,
            bucket=bucket,
            model_id=model_id,
            provider=provider,
            billing_tier=billing_tier,
            workflow_loop=workflow_loop,
            source=source,
            merge_sources=merge_sources,
        )
        return MeUsageResponse.from_wire(self._request("GET", "/api/v1/me/usage", params=params))

    def list_my_top_up_requests(
        self,
        *,
        principal_id: str | None = None,
        status: str | None = None,
        budget_id: str | None = None,
        limit: int | None = None,
    ) -> TopUpRequestList:
        """List the authenticated caller's own top-up requests."""
        params = _build_top_up_list_params(
            principal_id=principal_id,
            status=status,
            budget_id=budget_id,
            limit=limit,
        )
        return TopUpRequestList.from_wire(self._request("GET", "/api/v1/me/top-up-requests", params=params))

    def create_my_top_up_request(
        self,
        request: CreateTopUpRequestBody | dict[str, Any],
    ) -> TopUpRequest:
        """Submit a self-service top-up request for a caller-visible budget."""
        body = _body_dict(request, "request")
        return TopUpRequest.from_wire(self._request("POST", "/api/v1/me/top-up-requests", json_body=body))

    def list_top_up_requests(
        self,
        *,
        status: str | None = None,
        principal_id: str | None = None,
        budget_id: str | None = None,
        limit: int | None = None,
    ) -> TopUpRequestList:
        """List top-up requests across the tenant (operators only)."""
        params = _build_top_up_list_params(
            status=status,
            principal_id=principal_id,
            budget_id=budget_id,
            limit=limit,
        )
        return TopUpRequestList.from_wire(self._request("GET", "/api/v1/top-up-requests", params=params))

    def get_top_up_request(self, id: str) -> TopUpRequest:
        """Fetch a single top-up request by ID."""
        quoted = _quote_segment(id, "id")
        return TopUpRequest.from_wire(self._request("GET", f"/api/v1/top-up-requests/{quoted}"))

    def decide_top_up_request(
        self,
        id: str,
        request: DecideTopUpRequestBody | dict[str, Any],
    ) -> TopUpRequest:
        """Approve or deny a pending top-up request."""
        quoted = _quote_segment(id, "id")
        body = _body_dict(request, "request")
        return TopUpRequest.from_wire(
            self._request("POST", f"/api/v1/top-up-requests/{quoted}/decide", json_body=body)
        )

    def export_usage(
        self,
        filter: UsageFilter | None = None,
        *,
        format: str | None = None,
        group: str | None = None,
        group_by: Sequence[str] | str | None = None,
        by: Sequence[str] | str | None = None,
        bucket: str | None = None,
        merge_sources: bool | None = None,
        include_zero_usage_seats: bool | None = None,
        tags: dict[str, str] | None = None,
        timeout: Any = _USE_DEFAULT_TIMEOUT,
    ) -> str:
        """Export matching usage records or summaries as raw CSV or NDJSON text."""
        params, headers = _build_export_usage_request(
            filter,
            format=format,
            group=group,
            group_by=group_by,
            by=by,
            bucket=bucket,
            merge_sources=merge_sources,
            include_zero_usage_seats=include_zero_usage_seats,
            tags=tags,
        )
        return self._request_text(
            "GET",
            "/api/v1/usage/export",
            params=params,
            headers=headers,
            timeout=timeout,
        )

    def record_usage_productivity(
        self,
        request: ProductivityReportRequest | dict[str, Any],
    ) -> UsageRecord:
        """Record harness tool acceptance or PR correlation telemetry."""
        body = _body_dict(request, "request")
        return UsageRecord.from_wire(self._request("POST", "/api/v1/usage/productivity", json_body=body))

    def list_contract_discounts(self) -> list[ContractDiscountRecord]:
        """List all configured contract discounts."""
        data = self._request("GET", "/api/v1/usage/discounts")
        return [
            ContractDiscountRecord.from_wire(item)
            for item in _expect_array_or_null(data, "contract discounts list")
        ]

    def get_contract_discount(self, id: str) -> ContractDiscountRecord:
        """Fetch one contract discount record by ID."""
        quoted = _quote_segment(id, "id")
        return ContractDiscountRecord.from_wire(
            self._request("GET", f"/api/v1/usage/discounts/{quoted}")
        )

    def put_contract_discount(
        self,
        discount_or_id: ContractDiscount | dict[str, Any] | str,
        discount_or_revision: ContractDiscount | dict[str, Any] | int = 0,
        revision: int = 0,
    ) -> ContractDiscountRecord:
        """Create (revision 0) or replace a contract discount record."""
        quoted, body, rev = _resolve_put_contract_discount_args(
            discount_or_id, discount_or_revision, revision
        )
        return ContractDiscountRecord.from_wire(
            self._request(
                "PUT",
                f"/api/v1/usage/discounts/{quoted}",
                json_body=body,
                headers={"If-Match": str(rev)},
            )
        )

    def delete_contract_discount(self, id: str, revision: int) -> None:
        """Delete a contract discount record at the given positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/usage/discounts/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def list_licensed_seats(self, *, active: bool | None = None) -> list[LicensedSeatRecord]:
        """List licensed-seat allocations, optionally filtered by active flag."""
        params: dict[str, str] | None = None
        if active is not None:
            if not isinstance(active, bool):
                raise ValueError("active must be a bool")
            params = {"active": "true" if active else "false"}
        data = self._request("GET", "/api/v1/usage/licensed-seats", params=params)
        return [
            LicensedSeatRecord.from_wire(item)
            for item in _expect_array_or_null(data, "licensed seats list")
        ]

    def bulk_put_licensed_seats(
        self,
        request: BulkLicensedSeatsRequest | dict[str, Any],
    ) -> BulkLicensedSeatsResponse:
        """Bulk-upsert licensed seats without If-Match concurrency checks."""
        body = _body_dict(request, "request")
        return BulkLicensedSeatsResponse.from_wire(
            self._request("PUT", "/api/v1/usage/licensed-seats", json_body=body)
        )

    def get_licensed_seat(self, id: str) -> LicensedSeatRecord:
        """Fetch one licensed-seat record by ID."""
        quoted = _quote_segment(id, "id")
        return LicensedSeatRecord.from_wire(
            self._request("GET", f"/api/v1/usage/licensed-seats/{quoted}")
        )

    def put_licensed_seat(
        self,
        id: str,
        seat: LicensedSeat | dict[str, Any],
        revision: int = 0,
    ) -> LicensedSeatRecord:
        """Create (revision 0) or replace one licensed-seat allocation."""
        quoted = _quote_segment(id, "id")
        _validate_non_negative_revision(revision)
        body = _body_dict(seat, "seat")
        return LicensedSeatRecord.from_wire(
            self._request(
                "PUT",
                f"/api/v1/usage/licensed-seats/{quoted}",
                json_body=body,
                headers={"If-Match": str(revision)},
            )
        )

    def delete_licensed_seat(self, id: str, revision: int) -> None:
        """Delete a licensed-seat record at the given positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/usage/licensed-seats/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )


class _AsyncClientEnterpriseMixin:
    """Asynchronous enterprise FinOps, self-service, and licensed-seat methods."""

    _request: Any
    _request_text: Any

    async def bulk_budget_adjustments(
        self,
        budget_id: str,
        request: BulkAdjustmentRequest | dict[str, Any],
    ) -> BulkAdjustmentResponse:
        """Validate or apply per-principal budget adjustments.

        The limits and the rule for repeating a request are those of the
        synchronous client's method.
        """
        quoted = _quote_segment(budget_id, "budget_id")
        body = _body_dict(request, "request")
        return BulkAdjustmentResponse.from_wire(
            await self._request("POST", f"/api/v1/budgets/{quoted}/adjustments:bulk", json_body=body)
        )

    async def my_budgets(self) -> MeBudgetsResponse:
        """Return the authenticated caller's self-service budget balances asynchronously."""
        return MeBudgetsResponse.from_wire(await self._request("GET", "/api/v1/me/budgets"))

    async def my_usage(
        self,
        *,
        principal_id: str | None = None,
        since: str | None = None,
        until: str | None = None,
        bucket: str | None = None,
        model_id: str | None = None,
        provider: str | None = None,
        billing_tier: str | None = None,
        workflow_loop: str | None = None,
        source: str | None = None,
        merge_sources: bool | None = None,
    ) -> MeUsageResponse:
        """Return the authenticated caller's self-service usage summary asynchronously."""
        params = _build_my_usage_params(
            principal_id=principal_id,
            since=since,
            until=until,
            bucket=bucket,
            model_id=model_id,
            provider=provider,
            billing_tier=billing_tier,
            workflow_loop=workflow_loop,
            source=source,
            merge_sources=merge_sources,
        )
        return MeUsageResponse.from_wire(await self._request("GET", "/api/v1/me/usage", params=params))

    async def list_my_top_up_requests(
        self,
        *,
        principal_id: str | None = None,
        status: str | None = None,
        budget_id: str | None = None,
        limit: int | None = None,
    ) -> TopUpRequestList:
        """List the authenticated caller's own top-up requests asynchronously."""
        params = _build_top_up_list_params(
            principal_id=principal_id,
            status=status,
            budget_id=budget_id,
            limit=limit,
        )
        return TopUpRequestList.from_wire(
            await self._request("GET", "/api/v1/me/top-up-requests", params=params)
        )

    async def create_my_top_up_request(
        self,
        request: CreateTopUpRequestBody | dict[str, Any],
    ) -> TopUpRequest:
        """Submit a self-service top-up request for a caller-visible budget asynchronously."""
        body = _body_dict(request, "request")
        return TopUpRequest.from_wire(
            await self._request("POST", "/api/v1/me/top-up-requests", json_body=body)
        )

    async def list_top_up_requests(
        self,
        *,
        status: str | None = None,
        principal_id: str | None = None,
        budget_id: str | None = None,
        limit: int | None = None,
    ) -> TopUpRequestList:
        """List top-up requests across the tenant asynchronously."""
        params = _build_top_up_list_params(
            status=status,
            principal_id=principal_id,
            budget_id=budget_id,
            limit=limit,
        )
        return TopUpRequestList.from_wire(
            await self._request("GET", "/api/v1/top-up-requests", params=params)
        )

    async def get_top_up_request(self, id: str) -> TopUpRequest:
        """Fetch a single top-up request by ID asynchronously."""
        quoted = _quote_segment(id, "id")
        return TopUpRequest.from_wire(await self._request("GET", f"/api/v1/top-up-requests/{quoted}"))

    async def decide_top_up_request(
        self,
        id: str,
        request: DecideTopUpRequestBody | dict[str, Any],
    ) -> TopUpRequest:
        """Approve or deny a pending top-up request asynchronously."""
        quoted = _quote_segment(id, "id")
        body = _body_dict(request, "request")
        return TopUpRequest.from_wire(
            await self._request("POST", f"/api/v1/top-up-requests/{quoted}/decide", json_body=body)
        )

    async def export_usage(
        self,
        filter: UsageFilter | None = None,
        *,
        format: str | None = None,
        group: str | None = None,
        group_by: Sequence[str] | str | None = None,
        by: Sequence[str] | str | None = None,
        bucket: str | None = None,
        merge_sources: bool | None = None,
        include_zero_usage_seats: bool | None = None,
        tags: dict[str, str] | None = None,
        timeout: Any = _USE_DEFAULT_TIMEOUT,
    ) -> str:
        """Export matching usage records or summaries as raw CSV or NDJSON text asynchronously."""
        params, headers = _build_export_usage_request(
            filter,
            format=format,
            group=group,
            group_by=group_by,
            by=by,
            bucket=bucket,
            merge_sources=merge_sources,
            include_zero_usage_seats=include_zero_usage_seats,
            tags=tags,
        )
        return await self._request_text(
            "GET",
            "/api/v1/usage/export",
            params=params,
            headers=headers,
            timeout=timeout,
        )

    async def record_usage_productivity(
        self,
        request: ProductivityReportRequest | dict[str, Any],
    ) -> UsageRecord:
        """Record harness tool acceptance or PR correlation telemetry asynchronously."""
        body = _body_dict(request, "request")
        return UsageRecord.from_wire(
            await self._request("POST", "/api/v1/usage/productivity", json_body=body)
        )

    async def list_contract_discounts(self) -> list[ContractDiscountRecord]:
        """List all configured contract discounts asynchronously."""
        data = await self._request("GET", "/api/v1/usage/discounts")
        return [
            ContractDiscountRecord.from_wire(item)
            for item in _expect_array_or_null(data, "contract discounts list")
        ]

    async def get_contract_discount(self, id: str) -> ContractDiscountRecord:
        """Fetch one contract discount record by ID asynchronously."""
        quoted = _quote_segment(id, "id")
        return ContractDiscountRecord.from_wire(
            await self._request("GET", f"/api/v1/usage/discounts/{quoted}")
        )

    async def put_contract_discount(
        self,
        discount_or_id: ContractDiscount | dict[str, Any] | str,
        discount_or_revision: ContractDiscount | dict[str, Any] | int = 0,
        revision: int = 0,
    ) -> ContractDiscountRecord:
        """Create (revision 0) or replace a contract discount record asynchronously."""
        quoted, body, rev = _resolve_put_contract_discount_args(
            discount_or_id, discount_or_revision, revision
        )
        return ContractDiscountRecord.from_wire(
            await self._request(
                "PUT",
                f"/api/v1/usage/discounts/{quoted}",
                json_body=body,
                headers={"If-Match": str(rev)},
            )
        )

    async def delete_contract_discount(self, id: str, revision: int) -> None:
        """Delete a contract discount record at the given positive revision asynchronously."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        await self._request(
            "DELETE",
            f"/api/v1/usage/discounts/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    async def list_licensed_seats(self, *, active: bool | None = None) -> list[LicensedSeatRecord]:
        """List licensed-seat allocations asynchronously."""
        params: dict[str, str] | None = None
        if active is not None:
            if not isinstance(active, bool):
                raise ValueError("active must be a bool")
            params = {"active": "true" if active else "false"}
        data = await self._request("GET", "/api/v1/usage/licensed-seats", params=params)
        return [
            LicensedSeatRecord.from_wire(item)
            for item in _expect_array_or_null(data, "licensed seats list")
        ]

    async def bulk_put_licensed_seats(
        self,
        request: BulkLicensedSeatsRequest | dict[str, Any],
    ) -> BulkLicensedSeatsResponse:
        """Bulk-upsert licensed seats asynchronously without If-Match concurrency checks."""
        body = _body_dict(request, "request")
        return BulkLicensedSeatsResponse.from_wire(
            await self._request("PUT", "/api/v1/usage/licensed-seats", json_body=body)
        )

    async def get_licensed_seat(self, id: str) -> LicensedSeatRecord:
        """Fetch one licensed-seat record by ID asynchronously."""
        quoted = _quote_segment(id, "id")
        return LicensedSeatRecord.from_wire(
            await self._request("GET", f"/api/v1/usage/licensed-seats/{quoted}")
        )

    async def put_licensed_seat(
        self,
        id: str,
        seat: LicensedSeat | dict[str, Any],
        revision: int = 0,
    ) -> LicensedSeatRecord:
        """Create (revision 0) or replace one licensed-seat allocation asynchronously."""
        quoted = _quote_segment(id, "id")
        _validate_non_negative_revision(revision)
        body = _body_dict(seat, "seat")
        return LicensedSeatRecord.from_wire(
            await self._request(
                "PUT",
                f"/api/v1/usage/licensed-seats/{quoted}",
                json_body=body,
                headers={"If-Match": str(revision)},
            )
        )

    async def delete_licensed_seat(self, id: str, revision: int) -> None:
        """Delete a licensed-seat record at the given positive revision asynchronously."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        await self._request(
            "DELETE",
            f"/api/v1/usage/licensed-seats/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )
