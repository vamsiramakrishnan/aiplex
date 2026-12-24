"""Synchronous and asynchronous HTTP clients for the AIPlex control-plane API."""

from __future__ import annotations

import contextlib
import json
import math
import os
import re
from collections.abc import Iterator, Sequence
from dataclasses import replace
from typing import Any
from urllib.parse import urljoin, urlsplit

import httpx

from ._simulation import Simulation, simulation_body
from ._client_enterprise import _AsyncClientEnterpriseMixin, _ClientEnterpriseMixin
from ._client_wave4 import (
    _USE_DEFAULT_TIMEOUT,
    _ClientWave4Mixin,
    _clean_optional_param,
    _decode_json_strict,
    _dump_json_strict,
    _expect_array,
    _expect_array_or_null,
    _format_memory_tags_query,
    _quote_memory_key_path,
    _quote_segment,
    _sandbox_policy_body,
    _to_wire_payload,
    _validate_non_negative_revision,
    _validate_positive_revision,
    _validate_usage_limit,
    format_tags,
    new_client_request_uuid,
    validate_client_request_id,
    validate_tenant_id,
)
from ._client_wave4 import _execution_headers
from ._sandbox import SandboxLease, SandboxPolicy, SandboxRequest, _sandbox_leases
from ._models_wave4 import (
    A2AGatewayRPCResponse,
    CurrentTenantResponse,
    EgressEvaluateRequest,
    EgressEvaluateResponse,
    EgressSettleRequest,
    EgressSettleResponse,
    ExecutionRun,
    MarketplaceAnalyticsReport,
    MarketplaceCatalogPage,
    Plane,
    RunsPage,
    SharedAgentInvokeInput,
    SharedAgentInvokeResult,
    ToolCallResult,
)
from ._models_trust import (
    ApprovalDecisionRequest,
    ApprovalRequest,
    AuditCheckpoint,
    CreateAttestationRequest,
    CreateMemoryNamespaceRequest,
    MemoryEntriesPage,
    MemoryEntry,
    MemoryNamespace,
    MemorySearchResult,
    PutMemoryEntryRequest,
    SandboxPosture,
    SearchMemoryRequest,
    UpdateMemoryNamespaceRequest,
    UpdateMemorySharesRequest,
    WorkspaceAttestation,
    WorkspaceSnapshot,
)
from .errors import (
    AiplexError,
    parse_retry_after,
    plain_error_text,
    redact_sensitive_map,
    redact_sensitive_text,
    redact_value,
)
from .models import (
    AccessPointCallerView,
    AccessPointRecord,
    AccessPointSpec,
    AccessPolicy,
    AccessPolicyDecision,
    AccessPolicyExplainRequest,
    AccessPolicyGroupProjection,
    AccessPolicyProjectRequest,
    AccessPolicyRecord,
    AccessPolicyRecordPage,
    AccessPolicyStackDecision,
    AccessPolicyTestRequest,
    Budget,
    BudgetPreview,
    BudgetPreviewRequest,
    BudgetRecord,
    BudgetStatus,
    CapabilityList,
    ConnectConfig,
    Feedback,
    HookPolicy,
    HookPolicyRecord,
    HookPolicyTest,
    HookPolicyTestResult,
    ModelPrice,
    ModelPriceRecord,
    ModelSurface,
    ModelSurfaceSpec,
    OverviewAccessPointDetail,
    OverviewAccessPointPage,
    OverviewAccessPointSummary,
    OverviewDiagnostics,
    OverviewSubject,
    OverviewSubjectDetail,
    OverviewSubjectPage,
    ResourcePage,
    SurfaceCapacity,
    ToolConnection,
    ToolConnectionSpec,
    UsageConfig,
    UsageFilter,
    UsageRecord,
    UsageRecordPage,
    UsageSummary,
    Whoami,
    _expect_dict,
    _serialize_wire_value,
)

_USER_AGENT = "aiplex-sdk-python/0.1.0"

_VALID_OVERVIEW_KINDS = frozenset({"agent", "user", "client"})

_VALID_GROUP_BY = frozenset(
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
        "billing_tier",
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

_TAG_GROUP = re.compile(r"^tag:[a-z][a-z0-9_.-]{0,31}$")

_VALID_BUCKETS = frozenset({"hour", "day"})


_MAX_HOST_LENGTH = 253  # the longest DNS name; a longer host is not shown
_REDIRECT_STATUSES = frozenset({301, 302, 303, 307, 308})


def _redirect_refused(response: httpx.Response, requested_url: str) -> AiplexError:
    """The error for a redirect answer.

    It names only the scheme and host of the Location, never its path or query,
    which can carry a token. A 304 is not a redirect to follow and is not handled here.
    """
    status = response.status_code
    message = (
        f"the API answered {status} with a redirect and the client does not follow "
        "redirects, because it would send the credentials to the redirect target"
    )
    location = response.headers.get("location")
    target = ""
    if location:
        try:
            parts = urlsplit(urljoin(requested_url, location))
            if (
                parts.scheme
                and parts.hostname
                and len(parts.netloc.rpartition("@")[2]) <= _MAX_HOST_LENGTH
            ):
                host = parts.hostname
                if ":" in host:
                    host = f"[{host}]"
                if parts.port is not None:
                    host = f"{host}:{parts.port}"
                target = f"{parts.scheme}://{host}"
        except ValueError:
            target = ""
    if target:
        message += f" to {target}"
    else:
        message += " (the answer has no usable Location)"
    message += (
        ". The likely cause is a wrong AIPLEX_URL or a proxy that rewrites requests; "
        "point the client at the API's own address"
    )
    return AiplexError(message, code="redirect_refused", status_code=status)


def _refuse_redirect_hook(response: httpx.Response) -> None:
    if response.status_code in _REDIRECT_STATUSES:
        raise _redirect_refused(response, str(response.request.url))


async def _async_refuse_redirect_hook(response: httpx.Response) -> None:
    if response.status_code in _REDIRECT_STATUSES:
        raise _redirect_refused(response, str(response.request.url))


_OWNED_HOOKS = {"response": [_refuse_redirect_hook]}
_ASYNC_OWNED_HOOKS = {"response": [_async_refuse_redirect_hook]}


_CALLER_VIEWS_ONLY = (
    "full access-point records require an operator role; use list_visible_access_points for caller views"
)


def _refuse_caller_views(items: Any) -> None:
    """The access-point list answers a caller without an operator role with
    caller views (id, display_name, endpoints). They are not records: refuse
    them by name instead of failing on a missing revision or specification."""
    if isinstance(items, list) and any(isinstance(i, dict) and "spec" not in i and "revision" not in i for i in items):
        raise AiplexError(_CALLER_VIEWS_ONLY, code="decode_error", status_code=None)


def _validate_overview_limit(limit: int | None) -> None:
    if limit is None:
        return
    if isinstance(limit, bool) or not isinstance(limit, int) or limit < 1:
        raise ValueError("limit must be a positive integer")


def _validate_overview_kind(kind: str) -> None:
    if not isinstance(kind, str) or kind not in _VALID_OVERVIEW_KINDS:
        raise ValueError(f"invalid overview subject kind: {kind!r}")


def _validate_client_timeout(timeout: float | None) -> float | None:
    if timeout is None:
        return None
    if isinstance(timeout, bool) or not isinstance(timeout, (int, float)) or not math.isfinite(timeout) or timeout <= 0:
        raise ValueError("timeout must be None or a finite positive number")
    return float(timeout)


def _format_error_code(val: Any) -> tuple[str | None, str | None]:
    """Return (string_code, numeric_code) from a JSON error.code value."""
    if val is None or isinstance(val, bool):
        return None, None
    if isinstance(val, str):
        cleaned = val.strip()
        return (cleaned if cleaned else None), None
    if isinstance(val, int):
        return None, str(val)
    if isinstance(val, float) and math.isfinite(val):
        if float(int(val)) == val:
            return None, str(int(val))
        return None, str(val)
    return None, None


class _ClientBase:
    """Shared request preparation, redirect checking, and error decoding."""

    _base_url: str
    _token: str
    _timeout: float | None

    def _prepare_request(
        self,
        path: str,
        *,
        params: dict[str, str] | None = None,
        json_body: Any = None,
        headers: dict[str, str] | None = None,
        timeout: Any = _USE_DEFAULT_TIMEOUT,
    ) -> tuple[str, dict[str, str] | None, bytes | None, dict[str, str], float | None]:
        url = f"{self._base_url}{path}"
        req_headers: dict[str, str] = {
            "Authorization": f"Bearer {self._token}",
            "Accept": "application/json",
            "User-Agent": _USER_AGENT,
        }
        content: bytes | None = None
        if json_body is not None:
            req_headers["Content-Type"] = "application/json"
            content = _dump_json_strict(json_body)
        if headers:
            req_headers.update(headers)

        clean_params: dict[str, str] | None = None
        if params:
            clean_params = {k: v for k, v in params.items() if v is not None and v != ""}

        req_timeout = self._timeout if timeout is _USE_DEFAULT_TIMEOUT else timeout
        return url, clean_params, content, req_headers, req_timeout

    def _decode_response(
        self,
        response: httpx.Response,
        url: str,
        *,
        expect_no_content: bool = False,
    ) -> tuple[Any, httpx.Headers]:
        status = response.status_code
        if status in _REDIRECT_STATUSES:
            raise _redirect_refused(response, url)
        if status < 200 or status >= 300:
            raise self._parse_error(response)

        if expect_no_content or status == 204:
            return None, response.headers

        try:
            return _decode_json_strict(response.content), response.headers
        except Exception:
            raise AiplexError(
                "invalid JSON in response body",
                code="decode_error",
                status_code=None,
            ) from None

    def _decode_text_response(self, response: httpx.Response, url: str) -> str:
        status = response.status_code
        if status in _REDIRECT_STATUSES:
            raise _redirect_refused(response, url)
        if status < 200 or status >= 300:
            raise self._parse_error(response)
        if status == 204:
            return ""
        return response.text

    def _parse_error(self, response: httpx.Response) -> AiplexError:
        """Decode a refusal the way the Go and TypeScript SDKs do."""
        status = response.status_code
        reason = response.reason_phrase or f"HTTP {status}"
        try:
            body = _decode_json_strict(response.content)
        except Exception:
            body = None

        def clean_str(value: Any) -> str | None:
            if not isinstance(value, str):
                return None
            stripped = value.strip()
            return stripped or None

        def scrub_text(value: Any) -> str | None:
            if not isinstance(value, str) or value == "":
                return None
            redacted = redact_value(value, self._token)
            return redact_sensitive_text(redacted)

        def header(name: str) -> str | None:
            value = response.headers.get(name)
            return value.strip() or None if isinstance(value, str) else None

        def scrub_clean(value: Any) -> str | None:
            text = clean_str(value)
            if text is None:
                return None
            return clean_str(scrub_text(text))

        obj: dict[str, Any] = body if isinstance(body, dict) else {}
        nested = obj.get("error") if isinstance(obj.get("error"), dict) else {}

        top_str_code, top_num_code = _format_error_code(obj.get("code"))
        nested_str_code, nested_num_code = _format_error_code(nested.get("code"))
        header_code = scrub_clean(header("X-Aiplex-Error-Code"))
        numeric_code = top_num_code or nested_num_code

        code = scrub_clean(top_str_code) or scrub_clean(nested_str_code)
        if not code or code == "unknown":
            code = header_code or numeric_code or "unknown"

        raw_msg = (
            scrub_text(obj.get("message"))
            or scrub_text(nested.get("message"))
            or scrub_text(plain_error_text(response.content, reason))
            or redact_sensitive_text(str(redact_value(reason, self._token)))
        )

        raw_details = obj.get("details")
        if not isinstance(raw_details, dict):
            raw_details = nested.get("data") if isinstance(nested.get("data"), dict) else None
        details = (
            redact_sensitive_map(redact_value(raw_details, self._token))
            if isinstance(raw_details, dict)
            else None
        )

        # Provider-native aliases alone do not identify a local budget refusal.
        if (
            response.status_code == 429
            and header_code == "QUOTA_BUDGET_EXHAUSTED"
            and code in (header_code, "insufficient_quota", "quota_budget_exhausted")
        ):
            code = header_code
            details = details or {}
            details["automatic_retry"] = False
            for key, name in (
                ("budget_id", "X-Aiplex-Budget-ID"),
                ("reservation", "X-Aiplex-Reservation"),
                ("remaining", "X-Aiplex-Remaining"),
                ("self_service_topup_url", "X-Aiplex-Top-Up-URL"),
            ):
                if value := scrub_clean(header(name)):
                    details[key] = value

        upstream_request_id = scrub_clean(header("X-Upstream-Request-Id"))
        request_id = (
            scrub_clean(obj.get("request_id"))
            or scrub_clean(header("X-Aiplex-Request-Id"))
            or scrub_clean(header("X-Request-Id"))
            or upstream_request_id
        )
        return AiplexError(
            raw_msg,
            code=code,
            status_code=status,
            details=details,
            request_id=request_id,
            upstream_request_id=upstream_request_id,
            trace_id=scrub_clean(obj.get("trace_id")),
            attempt_id=scrub_clean(header("X-Aiplex-Attempt-ID")),
            etag=scrub_clean(header("ETag")),
            retry_after=parse_retry_after(response.headers.get("Retry-After")),
        )


class Client(_ClientBase, _ClientWave4Mixin, _ClientEnterpriseMixin):
    """HTTP client for the AIPlex control-plane API."""

    def __init__(
        self,
        base_url: str | None = None,
        token: str | None = None,
        *,
        timeout: float | None = 30.0,
        http_client: httpx.Client | None = None,
    ) -> None:
        resolved_url = base_url if base_url is not None else os.environ.get("AIPLEX_URL")
        if not resolved_url or not resolved_url.strip():
            raise ValueError("base_url is required (pass base_url or set AIPLEX_URL)")
        resolved_token = token if token is not None else os.environ.get("AIPLEX_TOKEN")
        if not resolved_token or not resolved_token.strip():
            raise ValueError("token is required (pass token or set AIPLEX_TOKEN)")

        self._base_url: str = resolved_url.strip().rstrip("/")
        self._token: str = resolved_token
        self._timeout: float | None = _validate_client_timeout(timeout)
        if http_client is not None:
            self._client: httpx.Client = http_client
            self._owns_client: bool = False
        else:
            # Never follow a redirect: it would carry the bearer token to
            # whatever the redirect names. The API does not redirect.
            # The response hook runs before httpx builds the redirect request,
            # which raises on a Location it cannot parse and would hide the status.
            self._client = httpx.Client(
                timeout=self._timeout,
                follow_redirects=False,
                event_hooks=_OWNED_HOOKS,
            )
            self._owns_client = True

    def close(self) -> None:
        """Close the underlying HTTP client if owned by this instance."""
        if self._owns_client:
            self._client.close()

    def __enter__(self) -> Client:
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()

    def __repr__(self) -> str:
        return f"Client(base_url={self._base_url!r}, token=<redacted>)"

    def __str__(self) -> str:
        return self.__repr__()

    def _request_with_headers(
        self,
        method: str,
        path: str,
        *,
        params: dict[str, str] | None = None,
        json_body: Any = None,
        headers: dict[str, str] | None = None,
        expect_no_content: bool = False,
        timeout: Any = _USE_DEFAULT_TIMEOUT,
    ) -> tuple[Any, httpx.Headers]:
        url, clean_params, content, req_headers, req_timeout = self._prepare_request(
            path,
            params=params,
            json_body=json_body,
            headers=headers,
            timeout=timeout,
        )
        try:
            response = self._client.request(
                method=method,
                url=url,
                params=clean_params,
                content=content,
                headers=req_headers,
                timeout=req_timeout,
            )
        except AiplexError:
            raise
        except Exception as exc:
            cls_name = type(exc).__name__
            raise AiplexError(
                f"request failed: {cls_name}",
                code="transport_error",
                status_code=None,
            ) from None

        return self._decode_response(response, url, expect_no_content=expect_no_content)

    def _request(
        self,
        method: str,
        path: str,
        *,
        params: dict[str, str] | None = None,
        json_body: Any = None,
        headers: dict[str, str] | None = None,
        expect_no_content: bool = False,
        timeout: Any = _USE_DEFAULT_TIMEOUT,
    ) -> Any:
        data, _ = self._request_with_headers(
            method,
            path,
            params=params,
            json_body=json_body,
            headers=headers,
            expect_no_content=expect_no_content,
            timeout=timeout,
        )
        return data

    def _request_text(
        self,
        method: str,
        path: str,
        *,
        params: dict[str, str] | None = None,
        headers: dict[str, str] | None = None,
        timeout: Any = _USE_DEFAULT_TIMEOUT,
    ) -> str:
        url, clean_params, content, req_headers, req_timeout = self._prepare_request(
            path,
            params=params,
            headers=headers,
            timeout=timeout,
        )
        try:
            response = self._client.request(
                method=method,
                url=url,
                params=clean_params,
                content=content,
                headers=req_headers,
                timeout=req_timeout,
            )
        except AiplexError:
            raise
        except Exception as exc:
            cls_name = type(exc).__name__
            raise AiplexError(
                f"request failed: {cls_name}",
                code="transport_error",
                status_code=None,
            ) from None

        return self._decode_text_response(response, url)

    @contextlib.contextmanager
    def _open_stream(
        self,
        method: str,
        path: str,
        *,
        params: dict[str, str] | None = None,
        json_body: Any = None,
        headers: dict[str, str] | None = None,
        timeout: Any = None,
    ) -> Iterator[httpx.Response]:
        url, clean_params, content, req_headers, req_timeout = self._prepare_request(
            path,
            params=params,
            json_body=json_body,
            headers=headers,
            timeout=timeout,
        )
        try:
            with self._client.stream(
                method=method,
                url=url,
                params=clean_params,
                content=content,
                headers=req_headers,
                timeout=req_timeout,
            ) as response:
                status = response.status_code
                if status in _REDIRECT_STATUSES:
                    raise _redirect_refused(response, url)
                if status < 200 or status >= 300:
                    response.read()
                    raise self._parse_error(response)
                yield response
        except AiplexError:
            raise
        except Exception as exc:
            cls_name = type(exc).__name__
            raise AiplexError(
                f"request failed: {cls_name}",
                code="transport_error",
                status_code=None,
            ) from None

    def list_visible_access_points(self) -> list[AccessPointCallerView]:
        """Read caller-facing views for admitted callers or operators."""
        data = self._request("GET", "/api/v1/access-points/")
        return [AccessPointCallerView.from_wire(x) for x in _expect_array_or_null(data, "access_points")]

    def list_visible_access_points_page(self, limit: int = 100, cursor: str | None = None) -> ResourcePage[AccessPointCallerView]:
        """Read a bounded caller-view page. A visibility scan failure stays an error."""
        _validate_usage_limit(limit)
        params = {"limit": str(limit)}
        if cursor is not None:
            params["cursor"] = cursor
        return ResourcePage.from_wire(self._request("GET", "/api/v1/access-points/", params=params), AccessPointCallerView.from_wire)

    def list_access_points_page(self, limit: int = 100, cursor: str | None = None) -> ResourcePage[AccessPointRecord]:
        """Read one operator page; follow next_cursor even on an empty page."""
        _validate_usage_limit(limit)
        params = {"limit": str(limit)}
        if cursor is not None:
            params["cursor"] = cursor
        data = self._request("GET", "/api/v1/access-points/", params=params)
        if isinstance(data, dict):
            _refuse_caller_views(data.get("records"))
        return ResourcePage.from_wire(data, AccessPointRecord.from_wire)

    def list_budgets_page(self, limit: int = 100, cursor: str | None = None) -> ResourcePage[BudgetRecord]:
        """Read one budget page without changing legacy list_budgets behavior."""
        _validate_usage_limit(limit)
        params = {"limit": str(limit)}
        if cursor is not None:
            params["cursor"] = cursor
        return ResourcePage.from_wire(self._request("GET", "/api/v1/budgets/", params=params), BudgetRecord.from_wire)

    def simulate_access_point(
        self, id: str, model: str, *, candidate: AccessPolicy | dict[str, Any] | None = None,
    ) -> Simulation:
        """Check policy and routing as the current administrator without dispatching a request."""
        path = f"/api/v1/access-points/{_quote_segment(id, 'id')}/simulate"
        raw = self._request("POST", path, json_body=simulation_body(model, candidate))
        return Simulation.from_wire(raw, id, model)

    def explain_request(self, request_id: str) -> dict[str, Any]:
        """Read the bounded managed exchanges visible to this caller."""
        return self._request("GET", f"/api/v1/usage/requests/{_quote_segment(request_id)}/explanation")

    def inspection_coverage(self) -> dict[str, Any]:
        """Read the compiled wire/phase capabilities of the inspection adapter."""
        return self._request("GET", "/api/v1/inspection/coverage")

    def preview_inspection(
        self, *, surface: str | None = None, connection: str | None = None,
        access_point: str | None = None, model: str | None = None,
    ) -> dict[str, Any]:
        """Resolve configured hooks for a stored target in the current tenant."""
        target = {"surface": surface, "connection": connection, "access_point": access_point, "model": model}
        return self._request("GET", "/api/v1/inspection/preview", params={k: v for k, v in target.items() if v is not None})

    def list_capabilities(self) -> CapabilityList:
        """Read deployment availability; missing metadata never enables an action."""
        return CapabilityList.from_wire(self._request("GET", "/api/v1/modules/capabilities"))

    def get_budget_status(
        self,
        id: str,
        *,
        scope_key: str | None = None,
        model: str | None = None,
        include_zero_usage_seats: bool = False,
        roster_id: str | None = None,
        include_top_spenders: bool = False,
    ) -> BudgetStatus:
        """Counters of a budget in its current window.

        Members of the budget see spent, reserved and remaining; operators see
        more. A caller who is not a direct member gets a not-found error.
        Optional ``scope_key`` and ``model`` select scoped/model-attributed counters.
        ``include_top_spenders`` (administrators) adds the principals with the most
        usage in the window; the API sums them from the usage ledger, which takes
        longer the more calls the window holds.
        """
        quoted = _quote_segment(id, "id")
        params: dict[str, str] = {}
        cleaned_scope = _clean_optional_param(scope_key, "scope_key")
        if cleaned_scope is not None:
            params["scope_key"] = cleaned_scope
        cleaned_model = _clean_optional_param(model, "model")
        if cleaned_model is not None:
            params["model"] = cleaned_model
        cleaned_roster = _clean_optional_param(roster_id, "roster_id")
        if include_zero_usage_seats:
            params["include_zero_usage_seats"] = "true"
            if cleaned_roster is not None:
                params["roster_id"] = cleaned_roster
        elif cleaned_roster is not None:
            raise ValueError("roster_id applies only when include_zero_usage_seats is True")
        if include_top_spenders:
            params["include_top_spenders"] = "true"
        return BudgetStatus.from_wire(self._request("GET", f"/api/v1/budgets/{quoted}/status", params=params))

    def list_budgets(self) -> list[BudgetRecord]:
        """List every budget of the tenant (operators only)."""
        data = self._request("GET", "/api/v1/budgets")
        return [BudgetRecord.from_wire(item) for item in _expect_array_or_null(data, "budgets list")]

    def get_budget(self, id: str) -> BudgetRecord:
        """Fetch one budget with its current revision (operators or a named budget adjuster)."""
        quoted = _quote_segment(id, "id")
        return BudgetRecord.from_wire(self._request("GET", f"/api/v1/budgets/{quoted}"))

    def put_budget(self, spec: Budget, revision: int = 0) -> BudgetRecord:
        """Create (revision 0) or replace (the stored revision) the budget named by ``spec.id``.

        A stale revision raises an ``AiplexError`` for which ``is_revision_conflict`` is true.
        """
        if not isinstance(spec, Budget):
            raise ValueError("spec must be a Budget")
        _validate_non_negative_revision(revision)
        quoted = _quote_segment(spec.id, "spec.id")  # type: ignore[arg-type]
        data = self._request(
            "PUT",
            f"/api/v1/budgets/{quoted}",
            json_body=spec.to_wire(),
            headers={"If-Match": str(revision)},
        )
        return BudgetRecord.from_wire(data)

    def delete_budget(self, id: str, revision: int) -> None:
        """Delete a budget at the given positive revision.

        Its counters stay in the quota store until their windows end.
        """
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/budgets/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def preview_budget(self, request: BudgetPreviewRequest) -> BudgetPreview:
        """Ask which budgets a hypothetical request would draw from, and why.

        Changes nothing; a ``draft`` specification is validated but never
        stored. Administrators only.
        """
        if not isinstance(request, BudgetPreviewRequest):
            raise ValueError("request must be a BudgetPreviewRequest")
        data = self._request("POST", "/api/v1/budgets/preview", json_body=request.to_wire())
        return BudgetPreview.from_wire(data)

    def whoami(self) -> Whoami:
        """Return the authenticated caller's identity, roles, and scopes."""
        data = self._request("GET", "/api/v1/iam/whoami")
        return Whoami.from_wire(data)

    def list_access_points(self) -> list[AccessPointRecord]:
        """List all access points in the tenant."""
        data = self._request("GET", "/api/v1/access-points/")
        items = _expect_array_or_null(data, "access points list")
        _refuse_caller_views(items)
        return [AccessPointRecord.from_wire(item) for item in items]

    def get_access_point(self, id: str) -> AccessPointRecord:
        """Fetch a single access point by ID."""
        quoted = _quote_segment(id, "id")
        data = self._request("GET", f"/api/v1/access-points/{quoted}")
        if isinstance(data, dict) and "spec" not in data and "revision" not in data:
            raise AiplexError(_CALLER_VIEWS_ONLY, code="decode_error", status_code=None)
        return AccessPointRecord.from_wire(data)

    def get_visible_access_point(self, id: str) -> AccessPointCallerView:
        """Fetch caller-facing discovery endpoints for a single access point."""
        quoted = _quote_segment(id, "id")
        data = self._request("GET", f"/api/v1/access-points/{quoted}")
        return AccessPointCallerView.from_wire(data)

    def put_access_point(self, spec: AccessPointSpec, revision: int = 0) -> AccessPointRecord:
        """Create (revision 0) or replace an access point specification."""
        if not isinstance(spec, AccessPointSpec):
            raise ValueError("spec must be an AccessPointSpec")
        _validate_non_negative_revision(revision)
        quoted = _quote_segment(spec.id, "spec.id")
        data = self._request(
            "PUT",
            f"/api/v1/access-points/{quoted}",
            json_body=spec.to_wire(),
            headers={"If-Match": str(revision)},
        )
        return AccessPointRecord.from_wire(data)

    def delete_access_point(self, id: str, revision: int) -> None:
        """Delete an access point at the given positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/access-points/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def connect_access_point(
        self,
        id: str,
        client: str | None = None,
        *,
        group: str | None = None,
        group_source: str | None = None,
    ) -> ConnectConfig:
        """Return client connection configuration for an access point."""
        quoted = _quote_segment(id, "id")
        params: dict[str, str] = {}
        for k, v in (("client", client), ("group", group), ("group_source", group_source)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        data = self._request(
            "GET",
            f"/api/v1/overview/access-points/{quoted}/connect",
            params=params,
        )
        return ConnectConfig.from_wire(data)

    def list_overview_access_points(
        self,
        *,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> OverviewAccessPointPage:
        """Return a page of access point overview summaries."""
        _validate_overview_limit(limit)
        params: dict[str, str] = {}
        if limit is not None:
            params["limit"] = str(limit)
        if cursor is not None and cursor != "":
            params["cursor"] = cursor
        data = self._request("GET", "/api/v1/overview/access-points", params=params)
        return OverviewAccessPointPage.from_wire(data)

    def iter_overview_access_points(
        self,
        *,
        limit: int | None = None,
    ) -> Iterator[OverviewAccessPointSummary]:
        """Lazily iterate over all access point overview summaries across pages."""
        _validate_overview_limit(limit)
        cursor: str | None = None
        seen_cursors: set[str] = set()
        while True:
            page = self.list_overview_access_points(limit=limit, cursor=cursor)
            yield from page.access_points
            if not page.next_cursor:
                break
            if page.next_cursor in seen_cursors:
                raise AiplexError(
                    "server returned a previously visited cursor",
                    code="pagination_stalled",
                    status_code=None,
                )
            seen_cursors.add(page.next_cursor)
            cursor = page.next_cursor

    def get_overview_access_point(
        self,
        id: str,
        *,
        since: str | None = None,
    ) -> OverviewAccessPointDetail:
        """Return the detailed overview for a single access point."""
        quoted = _quote_segment(id, "id")
        params: dict[str, str] = {}
        if since is not None and since != "":
            params["since"] = since
        data = self._request(
            "GET",
            f"/api/v1/overview/access-points/{quoted}",
            params=params,
        )
        return OverviewAccessPointDetail.from_wire(data)

    def get_overview_diagnostics(self) -> OverviewDiagnostics:
        """Return tenant-wide operator validation warnings."""
        data = self._request("GET", "/api/v1/overview/diagnostics")
        return OverviewDiagnostics.from_wire(data)

    def list_overview_subjects(
        self,
        kind: str,
        *,
        since: str | None = None,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> OverviewSubjectPage:
        """Return a page of overview subjects for a caller kind."""
        _validate_overview_kind(kind)
        _validate_overview_limit(limit)
        params: dict[str, str] = {"kind": kind}
        if since is not None and since != "":
            params["since"] = since
        if limit is not None:
            params["limit"] = str(limit)
        if cursor is not None and cursor != "":
            params["cursor"] = cursor
        data = self._request("GET", "/api/v1/overview/subjects", params=params)
        return OverviewSubjectPage.from_wire(data)

    def iter_overview_subjects(
        self,
        kind: str,
        *,
        since: str | None = None,
        limit: int | None = None,
    ) -> Iterator[OverviewSubject]:
        """Lazily iterate over all overview subjects of the given kind across pages."""
        _validate_overview_kind(kind)
        _validate_overview_limit(limit)
        cursor: str | None = None
        seen_cursors: set[str] = set()
        while True:
            page = self.list_overview_subjects(
                kind,
                since=since,
                limit=limit,
                cursor=cursor,
            )
            yield from page.subjects
            if not page.next_cursor:
                break
            if page.next_cursor in seen_cursors:
                raise AiplexError(
                    "server returned a previously visited cursor",
                    code="pagination_stalled",
                    status_code=None,
                )
            seen_cursors.add(page.next_cursor)
            cursor = page.next_cursor

    def get_overview_subject(
        self,
        kind: str,
        id: str,
        *,
        since: str | None = None,
    ) -> OverviewSubjectDetail:
        """Return the detailed overview for a single subject."""
        _validate_overview_kind(kind)
        if not isinstance(id, str) or not id or id.strip() != id:
            raise ValueError("id must be a non-empty string without surrounding whitespace")
        if any(c in id for c in "\\\x00\r\n") or len(id.encode("utf-8")) > 1024:
            raise ValueError("id contains invalid characters or exceeds 1024 UTF-8 bytes")
        if ".." in id.split("/"):
            raise ValueError("id must not contain path traversal segments")
        quoted_kind = _quote_segment(kind, "kind")
        params: dict[str, str] = {}
        cleaned_since = _clean_optional_param(since, "since")
        if cleaned_since is not None:
            params["since"] = cleaned_since
        if "/" in id:
            params["id"] = id
            path = f"/api/v1/overview/subjects/{quoted_kind}"
        else:
            quoted_id = _quote_segment(id, "id")
            path = f"/api/v1/overview/subjects/{quoted_kind}/{quoted_id}"
        data = self._request("GET", path, params=params)
        return OverviewSubjectDetail.from_wire(data)

    def list_usage_records(
        self,
        filter: UsageFilter | None = None,
        *,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> UsageRecordPage:
        """Return a page of usage ledger records matching the filter."""
        _validate_usage_limit(limit)
        params = filter.to_query() if filter is not None else {}
        if limit is not None:
            params["limit"] = str(limit)
        if cursor is not None and cursor != "":
            params["cursor"] = cursor
        data = self._request("GET", "/api/v1/usage/records", params=params)
        return UsageRecordPage.from_wire(data)

    def iter_usage_records(
        self,
        filter: UsageFilter | None = None,
        *,
        limit: int | None = None,
    ) -> Iterator[UsageRecord]:
        """Lazily iterate over all usage records matching the filter across pages."""
        _validate_usage_limit(limit)
        cursor: str | None = None
        seen_cursors: set[str] = set()
        while True:
            page = self.list_usage_records(filter, limit=limit, cursor=cursor)
            yield from page.records
            if not page.next_cursor:
                break
            if page.next_cursor in seen_cursors:
                raise AiplexError(
                    "server returned a previously visited cursor",
                    code="pagination_stalled",
                    status_code=None,
                )
            seen_cursors.add(page.next_cursor)
            cursor = page.next_cursor

    def get_usage_record(self, id: str) -> UsageRecord:
        """Fetch a single usage record by ID."""
        quoted = _quote_segment(id, "id")
        data = self._request("GET", f"/api/v1/usage/records/{quoted}")
        return UsageRecord.from_wire(data)

    def usage_summary(
        self,
        filter: UsageFilter | None = None,
        *,
        group_by: Sequence[str] = (),
        bucket: str | None = None,
        merge_sources: bool = False,
        feedback: bool = False,
        include_zero_usage_seats: bool = False,
        roster_id: str | None = None,
    ) -> UsageSummary:
        """Return aggregated usage summary statistics.

        With no ``source`` filter, managed and reported records are separate
        groups; ``merge_sources=True`` adds them together. ``feedback=True``
        adds latest-feedback totals to every group. Group by a record tag with
        ``"tag:<key>"``.
        """
        cleaned_groups: list[str] = []
        seen: set[str] = set()
        for g in group_by:
            if not isinstance(g, str):
                raise ValueError("group_by entries must be strings")
            if g == "":
                continue
            if g not in _VALID_GROUP_BY and not _TAG_GROUP.match(g):
                raise ValueError(f"invalid group_by field: {g!r}")
            if g in seen:
                raise ValueError(f"duplicate group_by field: {g!r}")
            seen.add(g)
            cleaned_groups.append(g)

        if bucket is not None and bucket != "":
            if bucket not in _VALID_BUCKETS:
                raise ValueError(f"invalid bucket: {bucket!r}")

        params = filter.to_query() if filter is not None else {}
        if cleaned_groups:
            params["group_by"] = ",".join(cleaned_groups)
        if bucket is not None and bucket != "":
            params["bucket"] = bucket
        if merge_sources:
            params["merge_sources"] = "true"
        if feedback:
            params["feedback"] = "true"
        cleaned_roster = _clean_optional_param(roster_id, "roster_id")
        if include_zero_usage_seats:
            params["include_zero_usage_seats"] = "true"
            if cleaned_roster is not None:
                params["roster_id"] = cleaned_roster
        elif cleaned_roster is not None:
            raise ValueError("roster_id applies only when include_zero_usage_seats is True")

        data = self._request("GET", "/api/v1/usage/summary", params=params)
        return UsageSummary.from_wire(data)

    def add_usage_feedback(
        self,
        record_id: str,
        score: float,
        *,
        label: str | None = None,
        comment: str | None = None,
    ) -> Feedback:
        """Add feedback (-1 to 1) to a record the caller may see. Append-only."""
        if (
            isinstance(score, bool)
            or not isinstance(score, (int, float))
            or not math.isfinite(score)
            or not -1 <= score <= 1
        ):
            raise ValueError("score must be a finite number between -1 and 1")
        body: dict[str, Any] = {"score": score}
        if label:
            body["label"] = label
        if comment:
            body["comment"] = comment
        data = self._request(
            "POST", f"/api/v1/usage/records/{_quote_segment(record_id, 'record id')}/feedback", json_body=body
        )
        return Feedback.from_wire(data)

    def list_prices(self) -> list[ModelPriceRecord]:
        """List all configured model prices."""
        data = self._request("GET", "/api/v1/usage/prices/")
        return [ModelPriceRecord.from_wire(item) for item in _expect_array_or_null(data, "model prices list")]

    def get_price(self, id: str) -> ModelPriceRecord:
        """Fetch a single model price record by ID."""
        quoted = _quote_segment(id, "id")
        data = self._request("GET", f"/api/v1/usage/prices/{quoted}")
        return ModelPriceRecord.from_wire(data)

    def put_price(self, price: ModelPrice, revision: int = 0) -> ModelPriceRecord:
        """Create (revision 0) or replace a model price entry."""
        if not isinstance(price, ModelPrice):
            raise ValueError("price must be a ModelPrice")
        _validate_non_negative_revision(revision)
        quoted = _quote_segment(price.id, "price.id")
        data = self._request(
            "PUT",
            f"/api/v1/usage/prices/{quoted}",
            json_body=price.to_wire(),
            headers={"If-Match": str(revision)},
        )
        return ModelPriceRecord.from_wire(data)

    def delete_price(self, id: str, revision: int) -> None:
        """Delete a model price entry at the given positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/usage/prices/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def list_model_surfaces(self) -> list[ModelSurface]:
        """List all configured LLM model surfaces."""
        data = self._request("GET", "/api/v1/llm/surfaces")
        return [ModelSurface.from_wire(item) for item in _expect_array_or_null(data, "model surfaces list")]

    def get_model_surface(self, id: str) -> ModelSurface:
        """Fetch a single LLM model surface by ID."""
        quoted = _quote_segment(id, "id")
        data = self._request("GET", f"/api/v1/llm/surfaces/{quoted}")
        return ModelSurface.from_wire(data)

    def list_tool_connections(self) -> list[ToolConnection]:
        """List all configured MCP tool connections."""
        data = self._request("GET", "/api/v1/mcp/connections")
        return [ToolConnection.from_wire(item) for item in _expect_array_or_null(data, "tool connections list")]

    def get_tool_connection(self, id: str) -> ToolConnection:
        """Fetch a single MCP tool connection by ID."""
        quoted = _quote_segment(id, "id")
        data = self._request("GET", f"/api/v1/mcp/connections/{quoted}")
        return ToolConnection.from_wire(data)

    def put_model_surface(self, id: str, spec: ModelSurfaceSpec, revision: int = 0) -> ModelSurface:
        """Create (revision 0) or replace a model surface at the stored revision.

        Credentials are references only (``spec.auth.secret_ref`` names a
        secret). The server performs all validation.
        """
        quoted = _quote_segment(id, "id")
        if not isinstance(spec, ModelSurfaceSpec):
            raise ValueError("spec must be a ModelSurfaceSpec")
        _validate_non_negative_revision(revision)
        data = self._request(
            "PUT",
            f"/api/v1/llm/surfaces/{quoted}",
            json_body=spec.to_wire(),
            headers={"If-Match": str(revision)},
        )
        return ModelSurface.from_wire(data)

    def delete_model_surface(self, id: str, revision: int) -> None:
        """Delete a model surface at the given positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/llm/surfaces/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def get_model_surface_capacity(self, id: str) -> SurfaceCapacity:
        """Last provider limit observation and capacity policy state of a surface.

        Advisory, per replica. Administrators only.
        """
        quoted = _quote_segment(id, "id")
        return SurfaceCapacity.from_wire(self._request("GET", f"/api/v1/llm/surfaces/{quoted}/capacity"))

    def put_tool_connection(self, id: str, spec: ToolConnectionSpec, revision: int = 0) -> ToolConnection:
        """Create (revision 0) or replace a tool connection at the stored revision.

        ``spec.id`` may be left unset; it is sent as ``id``. Secrets are
        references (``auth.secret_ref``), never values. The server validates.
        """
        quoted = _quote_segment(id, "id")
        if not isinstance(spec, ToolConnectionSpec):
            raise ValueError("spec must be a ToolConnectionSpec")
        if spec.id is not None and spec.id != id:
            raise ValueError("spec.id must equal id")
        _validate_non_negative_revision(revision)
        body = spec.to_wire()
        body["id"] = id
        data = self._request(
            "PUT",
            f"/api/v1/mcp/connections/{quoted}",
            json_body=body,
            headers={"If-Match": str(revision)},
        )
        return ToolConnection.from_wire(data)

    def delete_tool_connection(self, id: str, revision: int) -> None:
        """Delete a tool connection at the given positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/mcp/connections/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def list_hook_policies(self) -> list[HookPolicyRecord]:
        """List the tenant's request-hook policies (operators only)."""
        data = self._request("GET", "/api/v1/hooks/policies/")
        return [HookPolicyRecord.from_wire(item) for item in _expect_array_or_null(data, "hook policies list")]

    def get_hook_policy(self, id: str) -> HookPolicyRecord:
        """Fetch one hook policy with its current revision."""
        quoted = _quote_segment(id, "id")
        return HookPolicyRecord.from_wire(self._request("GET", f"/api/v1/hooks/policies/{quoted}"))

    def put_hook_policy(self, policy: HookPolicy, revision: int = 0) -> HookPolicyRecord:
        """Create (revision 0) or replace the hook policy named by ``policy.id``.

        The server validates the policy (hook types, regular expressions,
        sidecar endpoints); this client does not.
        """
        if not isinstance(policy, HookPolicy):
            raise ValueError("policy must be a HookPolicy")
        _validate_non_negative_revision(revision)
        quoted = _quote_segment(policy.id, "policy.id")  # type: ignore[arg-type]
        data = self._request(
            "PUT",
            f"/api/v1/hooks/policies/{quoted}",
            json_body=policy.to_wire(),
            headers={"If-Match": str(revision)},
        )
        return HookPolicyRecord.from_wire(data)

    def delete_hook_policy(self, id: str, revision: int) -> None:
        """Delete a hook policy at the given positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/hooks/policies/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def test_hook_policy(self, id: str, sample: HookPolicyTest) -> HookPolicyTestResult:
        """Run a saved policy's hooks over sample texts. The sample is never stored."""
        quoted = _quote_segment(id, "id")
        if not isinstance(sample, HookPolicyTest):
            raise ValueError("sample must be a HookPolicyTest")
        data = self._request("POST", f"/api/v1/hooks/policies/{quoted}/test", json_body=sample.to_wire())
        return HookPolicyTestResult.from_wire(data)

    def get_usage_config(self) -> UsageConfig:
        """The deployment's usage settings (trace link template, feedback and tag keys)."""
        return UsageConfig.from_wire(self._request("GET", "/api/v1/usage/config"))

    def list_usage_feedback(self, record_id: str) -> list[Feedback]:
        """A usage record's feedback history, newest first."""
        quoted = _quote_segment(record_id, "record id")
        data = self._request("GET", f"/api/v1/usage/records/{quoted}/feedback")
        if not isinstance(data, dict):
            raise AiplexError("feedback response must be a JSON object", code="decode_error", status_code=None)
        items = data.get("feedback")
        if items is None:
            return []
        return [Feedback.from_wire(item) for item in _expect_array(items, "feedback")]

    def list_policies(self) -> list[AccessPolicyRecord]:
        """List every access policy of the tenant (operators only)."""
        data = self._request("GET", "/api/v1/policies/")
        return [AccessPolicyRecord.from_wire(item) for item in _expect_array_or_null(data, "access policies list")]

    def list_policies_page(
        self,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> AccessPolicyRecordPage:
        """Read one access-policy page without changing list_policies behavior."""
        _validate_usage_limit(limit)
        params: dict[str, str] = {}
        if limit is not None:
            params["limit"] = str(limit)
        elif cursor is None or cursor == "":
            params["limit"] = "100"
        if cursor is not None and cursor != "":
            params["cursor"] = cursor
        data = self._request("GET", "/api/v1/policies/", params=params)
        return AccessPolicyRecordPage.from_wire(data)

    def get_policy(self, id: str) -> AccessPolicyRecord:
        """Fetch one access policy with its current revision (operators only)."""
        quoted = _quote_segment(id, "id")
        return AccessPolicyRecord.from_wire(self._request("GET", f"/api/v1/policies/{quoted}"))

    def put_policy(self, spec: AccessPolicy, revision: int = 0) -> AccessPolicyRecord:
        """Create (revision 0) or replace (the stored revision) the access policy named by ``spec.id``.

        A stale revision raises an ``AiplexError`` for which ``is_revision_conflict`` is true.
        """
        if not isinstance(spec, AccessPolicy):
            raise ValueError("spec must be an AccessPolicy")
        _validate_non_negative_revision(revision)
        if not isinstance(spec.id, str) or not spec.id:
            raise ValueError("spec.id must be a non-empty string")
        quoted = _quote_segment(spec.id, "spec.id")
        data = self._request(
            "PUT",
            f"/api/v1/policies/{quoted}",
            json_body=spec.to_wire(),
            headers={"If-Match": str(revision)},
        )
        return AccessPolicyRecord.from_wire(data)

    def delete_policy(self, id: str, revision: int) -> None:
        """Delete an access policy at the given positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/policies/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def explain_policy(
        self,
        request: AccessPolicyExplainRequest | dict[str, Any],
    ) -> AccessPolicyStackDecision:
        """Dry-run the hierarchical access-policy stack (plus optional candidate) without mutating state."""
        if isinstance(request, AccessPolicyExplainRequest):
            body = request.to_wire()
        elif isinstance(request, dict):
            body = _serialize_wire_value(request)
        else:
            raise ValueError("request must be an AccessPolicyExplainRequest or dict")
        data = self._request("POST", "/api/v1/policies/explain", json_body=body)
        return AccessPolicyStackDecision.from_wire(data)

    def project_policies(
        self,
        request: AccessPolicyProjectRequest | dict[str, Any],
    ) -> AccessPolicyGroupProjection:
        """Compute effective allowed and denied models for a single group on an access point."""
        if isinstance(request, AccessPolicyProjectRequest):
            body = request.to_wire()
        elif isinstance(request, dict):
            body = _serialize_wire_value(request)
        else:
            raise ValueError("request must be an AccessPolicyProjectRequest or dict")
        data = self._request("POST", "/api/v1/policies/project", json_body=body)
        return AccessPolicyGroupProjection.from_wire(data)

    def test_policy(
        self,
        id: str,
        request: AccessPolicyTestRequest | dict[str, Any],
    ) -> AccessPolicyDecision:
        """Dry-run one saved or inline access policy against synthetic request facts."""
        quoted = _quote_segment(id, "id")
        if isinstance(request, AccessPolicyTestRequest):
            body = request.to_wire()
        elif isinstance(request, dict):
            body = _serialize_wire_value(request)
        else:
            raise ValueError("request must be an AccessPolicyTestRequest or dict")
        data = self._request("POST", f"/api/v1/policies/{quoted}/test", json_body=body)
        return AccessPolicyDecision.from_wire(data)


class AsyncClient(_ClientBase, _AsyncClientEnterpriseMixin):
    """Asynchronous HTTP client for the AIPlex control-plane API."""

    def __init__(
        self,
        base_url: str | None = None,
        token: str | None = None,
        *,
        timeout: float | None = 30.0,
        http_client: httpx.AsyncClient | None = None,
    ) -> None:
        resolved_url = base_url if base_url is not None else os.environ.get("AIPLEX_URL")
        if not resolved_url or not resolved_url.strip():
            raise ValueError("base_url is required (pass base_url or set AIPLEX_URL)")
        resolved_token = token if token is not None else os.environ.get("AIPLEX_TOKEN")
        if not resolved_token or not resolved_token.strip():
            raise ValueError("token is required (pass token or set AIPLEX_TOKEN)")

        self._base_url: str = resolved_url.strip().rstrip("/")
        self._token: str = resolved_token
        self._timeout: float | None = _validate_client_timeout(timeout)
        if http_client is not None:
            self._client: httpx.AsyncClient = http_client
            self._owns_client: bool = False
        else:
            # Never follow a redirect: it would carry the bearer token to
            # whatever the redirect names.
            self._client = httpx.AsyncClient(
                timeout=self._timeout,
                follow_redirects=False,
                event_hooks=_ASYNC_OWNED_HOOKS,
            )
            self._owns_client = True

    async def simulate_access_point(
        self, id: str, model: str, *, candidate: AccessPolicy | dict[str, Any] | None = None,
    ) -> Simulation:
        """Check policy and routing as the current administrator without dispatching a request."""
        path = f"/api/v1/access-points/{_quote_segment(id, 'id')}/simulate"
        raw = await self._request("POST", path, json_body=simulation_body(model, candidate))
        return Simulation.from_wire(raw, id, model)

    async def aclose(self) -> None:
        """Close the underlying async HTTP client if owned by this instance."""
        if self._owns_client:
            await self._client.aclose()

    async def __aenter__(self) -> AsyncClient:
        return self

    async def __aexit__(self, *exc: object) -> None:
        await self.aclose()

    def __repr__(self) -> str:
        return f"AsyncClient(base_url={self._base_url!r}, token=<redacted>)"

    def __str__(self) -> str:
        return self.__repr__()

    async def _request_with_headers(
        self,
        method: str,
        path: str,
        *,
        params: dict[str, str] | None = None,
        json_body: Any = None,
        headers: dict[str, str] | None = None,
        expect_no_content: bool = False,
        timeout: Any = _USE_DEFAULT_TIMEOUT,
    ) -> tuple[Any, httpx.Headers]:
        url, clean_params, content, req_headers, req_timeout = self._prepare_request(
            path,
            params=params,
            json_body=json_body,
            headers=headers,
            timeout=timeout,
        )
        try:
            response = await self._client.request(
                method=method,
                url=url,
                params=clean_params,
                content=content,
                headers=req_headers,
                timeout=req_timeout,
            )
        except AiplexError:
            raise
        except Exception as exc:
            cls_name = type(exc).__name__
            raise AiplexError(
                f"request failed: {cls_name}",
                code="transport_error",
                status_code=None,
            ) from None

        return self._decode_response(response, url, expect_no_content=expect_no_content)

    async def _request(
        self,
        method: str,
        path: str,
        *,
        params: dict[str, str] | None = None,
        json_body: Any = None,
        headers: dict[str, str] | None = None,
        expect_no_content: bool = False,
        timeout: Any = _USE_DEFAULT_TIMEOUT,
    ) -> Any:
        data, _ = await self._request_with_headers(
            method,
            path,
            params=params,
            json_body=json_body,
            headers=headers,
            expect_no_content=expect_no_content,
            timeout=timeout,
        )
        return data

    async def _request_text(
        self,
        method: str,
        path: str,
        *,
        params: dict[str, str] | None = None,
        headers: dict[str, str] | None = None,
        timeout: Any = _USE_DEFAULT_TIMEOUT,
    ) -> str:
        url, clean_params, content, req_headers, req_timeout = self._prepare_request(
            path,
            params=params,
            headers=headers,
            timeout=timeout,
        )
        try:
            response = await self._client.request(
                method=method,
                url=url,
                params=clean_params,
                content=content,
                headers=req_headers,
                timeout=req_timeout,
            )
        except AiplexError:
            raise
        except Exception as exc:
            cls_name = type(exc).__name__
            raise AiplexError(
                f"request failed: {cls_name}",
                code="transport_error",
                status_code=None,
            ) from None

        return self._decode_text_response(response, url)

    async def whoami(self) -> Whoami:
        """Return the authenticated caller's identity, roles, and scopes."""
        return Whoami.from_wire(await self._request("GET", "/api/v1/iam/whoami"))

    async def current_tenant(self) -> CurrentTenantResponse:
        """Return the caller's verified tenant and deployment tenancy posture."""
        return CurrentTenantResponse.from_wire(await self._request("GET", "/api/v1/tenant"))

    async def get_access_point(self, id: str) -> AccessPointRecord:
        """Fetch a single operator access point by ID."""
        quoted = _quote_segment(id, "id")
        data = await self._request("GET", f"/api/v1/access-points/{quoted}")
        if isinstance(data, dict) and "spec" not in data and "revision" not in data:
            raise AiplexError(_CALLER_VIEWS_ONLY, code="decode_error", status_code=None)
        return AccessPointRecord.from_wire(data)

    async def get_visible_access_point(self, id: str) -> AccessPointCallerView:
        """Fetch caller-facing discovery endpoints for an access point."""
        quoted = _quote_segment(id, "id")
        return AccessPointCallerView.from_wire(await self._request("GET", f"/api/v1/access-points/{quoted}"))

    async def get_budget_status(
        self,
        id: str,
        *,
        scope_key: str | None = None,
        model: str | None = None,
        include_zero_usage_seats: bool = False,
        roster_id: str | None = None,
        include_top_spenders: bool = False,
    ) -> BudgetStatus:
        """Fetch counters of a budget in its current window."""
        quoted = _quote_segment(id, "id")
        params: dict[str, str] = {}
        cleaned_scope = _clean_optional_param(scope_key, "scope_key")
        if cleaned_scope is not None:
            params["scope_key"] = cleaned_scope
        cleaned_model = _clean_optional_param(model, "model")
        if cleaned_model is not None:
            params["model"] = cleaned_model
        cleaned_roster = _clean_optional_param(roster_id, "roster_id")
        if include_zero_usage_seats:
            params["include_zero_usage_seats"] = "true"
            if cleaned_roster is not None:
                params["roster_id"] = cleaned_roster
        elif cleaned_roster is not None:
            raise ValueError("roster_id applies only when include_zero_usage_seats is True")
        if include_top_spenders:
            params["include_top_spenders"] = "true"
        return BudgetStatus.from_wire(await self._request("GET", f"/api/v1/budgets/{quoted}/status", params=params))

    async def list_marketplace(
        self,
        *,
        plane: str | Plane | None = None,
        q: str | None = None,
        tag: str | None = None,
        min_trust_tier: str | None = None,
        visibility: str | None = None,
        include_unadmitted: bool = False,
        limit: int | None = None,
        offset: int | None = None,
    ) -> MarketplaceCatalogPage:
        """Query the unified, tenant-scoped marketplace catalog asynchronously."""
        params: dict[str, str] = {}
        for k, v in (
            ("plane", plane),
            ("q", q),
            ("tag", tag),
            ("min_trust_tier", min_trust_tier),
            ("visibility", visibility),
        ):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        if include_unadmitted:
            params["include_unadmitted"] = "true"
        if limit is not None:
            params["limit"] = str(limit)
        if offset is not None:
            params["offset"] = str(offset)
        return MarketplaceCatalogPage.from_wire(await self._request("GET", "/api/v1/marketplace", params=params))

    async def get_marketplace_analytics(
        self,
        *,
        plane: str | Plane | None = None,
        resource_id: str | None = None,
        since: str | None = None,
        until: str | None = None,
        include_reported: bool = False,
        limit: int | None = None,
    ) -> MarketplaceAnalyticsReport:
        """Fetch marketplace usage & corroborated skill analytics asynchronously."""
        params: dict[str, str] = {}
        for k, v in (("plane", plane), ("resource_id", resource_id), ("since", since), ("until", until)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        if include_reported:
            params["include_reported"] = "true"
        if limit is not None:
            params["limit"] = str(limit)
        return MarketplaceAnalyticsReport.from_wire(
            await self._request("GET", "/api/v1/marketplace/analytics", params=params)
        )

    async def get_sandbox_policy(self) -> SandboxPolicy:
        """Get the current tenant's capacity limits and revision."""
        return SandboxPolicy.from_wire(await self._request("GET", "/api/v1/sandboxes/policy"))

    async def put_sandbox_policy(
        self, policy: SandboxPolicy | dict[str, Any], revision: int
    ) -> SandboxPolicy:
        """Create at revision zero or replace one exact revision."""
        body = _sandbox_policy_body(policy, revision)
        return SandboxPolicy.from_wire(await self._request(
            "PUT", "/api/v1/sandboxes/policy", json_body=body, headers={"If-Match": str(revision)}
        ))

    async def list_sandbox_leases(self) -> list[SandboxLease]:
        """List outstanding reservations, including uncertain runtime outcomes."""
        return _sandbox_leases(await self._request("GET", "/api/v1/sandboxes/leases"))

    async def get_sandbox_lease(self, id: str) -> SandboxLease:
        """Inspect one reservation and any final usage evidence."""
        quoted = _quote_segment(id, "id")
        return SandboxLease.from_wire(await self._request("GET", f"/api/v1/sandboxes/leases/{quoted}"))

    async def admit_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Check the request without reserving capacity."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(await self._request("POST", "/api/v1/sandboxes/admit", json_body=body))

    async def reserve_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Hold capacity using a stable attempt ID for retries."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(await self._request("POST", "/api/v1/sandboxes/reserve", json_body=body))

    async def activate_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Bind a runtime ID to a reservation."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(await self._request("POST", "/api/v1/sandboxes/activate", json_body=body))

    async def renew_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Extend the lease within its lifetime limit."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(await self._request("POST", "/api/v1/sandboxes/renew", json_body=body))

    async def cancel_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Request cancellation of this lease generation."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(await self._request("POST", "/api/v1/sandboxes/cancel", json_body=body))

    async def settle_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Report runtime evidence. An unknown outcome keeps the reservation."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(await self._request("POST", "/api/v1/sandboxes/settle", json_body=body))

    async def reconcile_sandbox_lease(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Resolve uncertain termination with an administrator receipt."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(await self._request("POST", "/api/v1/sandboxes/reconcile", json_body=body))

    async def evaluate_egress(
        self, request: EgressEvaluateRequest | dict[str, Any]
    ) -> EgressEvaluateResponse:
        """Evaluate an outbound LLM egress call asynchronously."""
        body = request.to_wire() if hasattr(request, "to_wire") else _serialize_wire_value(request)
        return EgressEvaluateResponse.from_wire(
            await self._request("POST", "/api/v1/egress/evaluate", json_body=body)
        )

    async def settle_egress(
        self, request: EgressSettleRequest | dict[str, Any]
    ) -> EgressSettleResponse:
        """Settle an outbound LLM egress call asynchronously."""
        body = request.to_wire() if hasattr(request, "to_wire") else _serialize_wire_value(request)
        return EgressSettleResponse.from_wire(
            await self._request("POST", "/api/v1/egress/settle", json_body=body)
        )

    async def call_connection_tool(
        self,
        id: str,
        tool: str,
        arguments: dict[str, Any] | None = None,
        *,
        client_request_id: str | None = None,
        tags: dict[str, str] | None = None,
        meta: dict[str, Any] | None = None,
    ) -> ToolCallResult:
        """Invoke an MCP tool asynchronously without client-side timeout truncation."""
        quoted = _quote_segment(id, "id")
        if not isinstance(tool, str) or not tool.strip():
            raise ValueError("tool is required")
        headers, sent_req_id = _execution_headers(client_request_id, tags)
        params: dict[str, Any] = {
            "name": tool.strip(),
            "arguments": _serialize_wire_value(arguments) if arguments is not None else {},
        }
        if meta:
            params["_meta"] = _serialize_wire_value(meta)
        data, resp_headers = await self._request_with_headers(
            "POST",
            f"/api/v1/mcp/connections/{quoted}/invoke",
            json_body={"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params},
            headers=headers,
            timeout=None,
        )
        req_id = (
            resp_headers.get("X-Aiplex-Request-Id")
            or resp_headers.get("X-Request-Id")
            or sent_req_id
        )
        d = _expect_dict(data, "tool_call_response")
        if isinstance(d.get("error"), dict):
            err_obj = d["error"]
            raise AiplexError(
                str(err_obj.get("message") or "tools/call failed"),
                code=str(err_obj.get("code") or "rpc_error"),
                status_code=None,
                details=err_obj.get("data") if isinstance(err_obj.get("data"), dict) else None,
                request_id=req_id,
            )
        if "result" in d:
            if d["result"] is None:
                raise AiplexError("tools/call returned no result", code="decode_error", status_code=None)
            return ToolCallResult.from_wire(d["result"], request_id=req_id)
        return ToolCallResult.from_wire(d, request_id=req_id)

    async def invoke_shared_agent(
        self,
        id: str,
        request: SharedAgentInvokeInput | dict[str, Any] | None = None,
        *,
        access_point: str | None = None,
        client_request_id: str | None = None,
        tags: dict[str, str] | None = None,
    ) -> SharedAgentInvokeResult:
        """Invoke a shared agent asynchronously with unbounded execution timeout."""
        quoted = _quote_segment(id, "id")
        body = (
            request.to_wire()
            if hasattr(request, "to_wire")
            else (_serialize_wire_value(request) if request is not None else {})
        )
        headers, sent_req_id = _execution_headers(
            client_request_id or getattr(request, "client_request_id", None),
            tags if tags is not None else getattr(request, "tags", None),
        )
        ap = access_point if access_point is not None else getattr(request, "access_point", None)
        cleaned_ap = _clean_optional_param(ap, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/agents/{quoted}/invoke"
            if cleaned_ap
            else f"/api/v1/a2a/shared/{quoted}/invoke"
        )
        data, resp_headers = await self._request_with_headers(
            "POST", path, json_body=body, headers=headers, timeout=None
        )
        res = SharedAgentInvokeResult.from_wire(data)
        if res.request_id is None:
            req_id = (
                resp_headers.get("X-Aiplex-Request-Id")
                or resp_headers.get("X-Request-Id")
                or sent_req_id
            )
            if req_id is not None:
                res = replace(res, request_id=req_id)
        return res

    async def call_a2a_gateway(
        self,
        apid: str,
        agent: str,
        method: str = "message/send",
        rpc_id: Any = 1,
        params: dict[str, Any] | None = None,
        *,
        client_request_id: str | None = None,
        tags: dict[str, str] | None = None,
    ) -> A2AGatewayRPCResponse:
        """Call an Open A2A gateway agent asynchronously with correlation headers."""
        quoted_ap = _quote_segment(apid, "apid")
        quoted_agent = _quote_segment(agent, "agent")
        if not isinstance(method, str) or not method.strip():
            raise ValueError("method is required")
        headers, sent_req_id = _execution_headers(client_request_id, tags)
        body: dict[str, Any] = {
            "jsonrpc": "2.0",
            "id": 1 if rpc_id is None else _serialize_wire_value(rpc_id),
            "method": method.strip(),
        }
        if params is not None:
            body["params"] = _serialize_wire_value(params)
        data, resp_headers = await self._request_with_headers(
            "POST",
            f"/ap/{quoted_ap}/a2a/{quoted_agent}",
            json_body=body,
            headers=headers,
            timeout=None,
        )
        req_id = (
            resp_headers.get("X-Aiplex-Request-Id")
            or resp_headers.get("X-Request-Id")
            or sent_req_id
        )
        return A2AGatewayRPCResponse.from_wire(data, request_id=req_id)

    async def list_runs(
        self,
        *,
        tenant_id: str | None = None,
        agent_id: str | None = None,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> RunsPage:
        """List execution runs asynchronously."""
        _validate_usage_limit(limit)
        params: dict[str, str] = {}
        for k, v in (("tenant_id", tenant_id), ("agent_id", agent_id), ("cursor", cursor)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        if limit is not None:
            params["limit"] = str(limit)
        return RunsPage.from_wire(await self._request("GET", "/api/v1/runs", params=params))

    async def get_run(self, id: str) -> ExecutionRun:
        """Fetch a single execution run asynchronously."""
        quoted = _quote_segment(id, "id")
        return ExecutionRun.from_wire(await self._request("GET", f"/api/v1/runs/{quoted}"))

    async def get_audit_checkpoint(self) -> AuditCheckpoint:
        """Fetch the signed audit chain checkpoint asynchronously."""
        return AuditCheckpoint.from_wire(await self._request("GET", "/api/v1/audit/checkpoint"))

    async def list_approvals(
        self,
        *,
        status: str | None = None,
        principal_id: str | None = None,
        plane: str | Plane | None = None,
        limit: int | None = None,
    ) -> list[ApprovalRequest]:
        """List step-up approval requests asynchronously."""
        _validate_usage_limit(limit)
        params: dict[str, str] = {}
        for k, v in (("status", status), ("principal_id", principal_id), ("plane", plane)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        if limit is not None:
            params["limit"] = str(limit)
        data = await self._request("GET", "/api/v1/approvals", params=params)
        if not isinstance(data, dict):
            raise ValueError("approvals response must be a JSON object")
        return [ApprovalRequest.from_wire(x) for x in _expect_array_or_null(data.get("approvals"), "approvals")]

    async def get_approval(self, id: str) -> ApprovalRequest:
        """Fetch one visible step-up approval request asynchronously."""
        quoted = _quote_segment(id, "id")
        return ApprovalRequest.from_wire(await self._request("GET", f"/api/v1/approvals/{quoted}"))

    async def _decide_approval(self, id: str, action: str, reason: str | None = None) -> ApprovalRequest:
        quoted = _quote_segment(id, "id")
        body = ApprovalDecisionRequest(reason=reason).to_wire()
        return ApprovalRequest.from_wire(
            await self._request("POST", f"/api/v1/approvals/{quoted}/{action}", json_body=body)
        )

    async def approve_request(self, id: str, reason: str | None = None) -> ApprovalRequest:
        """Approve a pending step-up approval request asynchronously."""
        return await self._decide_approval(id, "approve", reason)

    async def deny_request(self, id: str, reason: str | None = None) -> ApprovalRequest:
        """Deny a pending step-up approval request asynchronously."""
        return await self._decide_approval(id, "deny", reason)

    async def revoke_approval(self, id: str, reason: str | None = None) -> ApprovalRequest:
        """Revoke a pending or approved step-up grant asynchronously."""
        return await self._decide_approval(id, "revoke", reason)

    async def list_memory_namespaces(
        self,
        *,
        owner_principal_id: str | None = None,
        owner_group: str | None = None,
        visibility: str | None = None,
        tags: dict[str, str] | None = None,
        q: str | None = None,
    ) -> list[MemoryNamespace]:
        """List MemPlex namespaces visible to the caller asynchronously."""
        params: dict[str, str] = {}
        for k, v in (
            ("owner_principal_id", owner_principal_id),
            ("owner_group", owner_group),
            ("visibility", visibility),
            ("q", q),
        ):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        tags_q = _format_memory_tags_query(tags)
        if tags_q is not None:
            params["tags"] = tags_q
        data = await self._request("GET", "/api/v1/memory/namespaces", params=params)
        if not isinstance(data, dict):
            raise ValueError("namespaces response must be a JSON object")
        return [MemoryNamespace.from_wire(x) for x in _expect_array_or_null(data.get("namespaces"), "namespaces")]

    async def create_memory_namespace(
        self, request: CreateMemoryNamespaceRequest | dict[str, Any]
    ) -> MemoryNamespace:
        """Create a governed MemPlex namespace asynchronously."""
        body = request.to_wire() if hasattr(request, "to_wire") else dict(request)
        ns_id = body.get("id")
        if not isinstance(ns_id, str) or not ns_id.strip():
            raise ValueError("request.id must be a non-empty string")
        return MemoryNamespace.from_wire(await self._request("POST", "/api/v1/memory/namespaces", json_body=body))

    async def get_memory_namespace(self, id: str) -> MemoryNamespace:
        """Fetch one visible MemPlex namespace asynchronously."""
        quoted = _quote_segment(id, "id")
        return MemoryNamespace.from_wire(await self._request("GET", f"/api/v1/memory/namespaces/{quoted}"))

    async def update_memory_namespace(
        self,
        id: str,
        request: UpdateMemoryNamespaceRequest | dict[str, Any],
        expected_revision: int | None = None,
    ) -> MemoryNamespace:
        """Update a MemPlex namespace asynchronously."""
        quoted = _quote_segment(id, "id")
        body = request.to_wire() if hasattr(request, "to_wire") else dict(request)
        headers: dict[str, str] | None = None
        if expected_revision is not None and expected_revision > 0:
            _validate_positive_revision(expected_revision)
            headers = {"If-Match": str(expected_revision)}
        return MemoryNamespace.from_wire(
            await self._request("PUT", f"/api/v1/memory/namespaces/{quoted}", json_body=body, headers=headers)
        )

    async def update_memory_namespace_shares(
        self,
        id: str,
        request: UpdateMemorySharesRequest | dict[str, Any],
        expected_revision: int | None = None,
    ) -> MemoryNamespace:
        """Update sharing ACLs on a MemPlex namespace asynchronously."""
        quoted = _quote_segment(id, "id")
        body = request.to_wire() if hasattr(request, "to_wire") else dict(request)
        headers: dict[str, str] | None = None
        if expected_revision is not None and expected_revision > 0:
            _validate_positive_revision(expected_revision)
            headers = {"If-Match": str(expected_revision)}
        return MemoryNamespace.from_wire(
            await self._request("PUT", f"/api/v1/memory/namespaces/{quoted}/shares", json_body=body, headers=headers)
        )

    async def delete_memory_namespace(self, id: str, expected_revision: int | None = None) -> None:
        """Delete a MemPlex namespace asynchronously."""
        quoted = _quote_segment(id, "id")
        headers: dict[str, str] | None = None
        if expected_revision is not None and expected_revision > 0:
            _validate_positive_revision(expected_revision)
            headers = {"If-Match": str(expected_revision)}
        await self._request(
            "DELETE",
            f"/api/v1/memory/namespaces/{quoted}",
            headers=headers,
            expect_no_content=True,
        )

    async def list_memory_entries(
        self,
        namespace: str,
        *,
        prefix: str | None = None,
        tag: str | None = None,
        tags: dict[str, str] | None = None,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> MemoryEntriesPage:
        """List live entries in a MemPlex namespace asynchronously."""
        quoted_ns = _quote_segment(namespace, "namespace")
        _validate_usage_limit(limit)
        params: dict[str, str] = {}
        for k, v in (("prefix", prefix), ("tag", tag), ("cursor", cursor)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        tags_q = _format_memory_tags_query(tags)
        if tags_q is not None:
            params["tags"] = tags_q
        if limit is not None:
            params["limit"] = str(limit)
        return MemoryEntriesPage.from_wire(
            await self._request("GET", f"/api/v1/memory/namespaces/{quoted_ns}/entries", params=params)
        )

    async def get_memory_entry(self, namespace: str, key: str) -> MemoryEntry:
        """Fetch one live entry from a MemPlex namespace asynchronously."""
        quoted_ns = _quote_segment(namespace, "namespace")
        encoded_key = _quote_memory_key_path(key)
        return MemoryEntry.from_wire(
            await self._request("GET", f"/api/v1/memory/namespaces/{quoted_ns}/entries/{encoded_key}")
        )

    async def put_memory_entry(
        self,
        namespace: str,
        key: str,
        request: PutMemoryEntryRequest | dict[str, Any],
        expected_revision: int | None = None,
    ) -> MemoryEntry:
        """Write or update an entry in a MemPlex namespace asynchronously."""
        quoted_ns = _quote_segment(namespace, "namespace")
        encoded_key = _quote_memory_key_path(key)
        body = request.to_wire() if hasattr(request, "to_wire") else dict(request)
        headers: dict[str, str] | None = None
        if expected_revision is not None and expected_revision > 0:
            _validate_positive_revision(expected_revision)
            headers = {"If-Match": str(expected_revision)}
        return MemoryEntry.from_wire(
            await self._request(
                "PUT",
                f"/api/v1/memory/namespaces/{quoted_ns}/entries/{encoded_key}",
                json_body=body,
                headers=headers,
            )
        )

    async def delete_memory_entry(
        self, namespace: str, key: str, expected_revision: int | None = None
    ) -> None:
        """Delete an entry from a MemPlex namespace asynchronously."""
        quoted_ns = _quote_segment(namespace, "namespace")
        encoded_key = _quote_memory_key_path(key)
        headers: dict[str, str] | None = None
        if expected_revision is not None and expected_revision > 0:
            _validate_positive_revision(expected_revision)
            headers = {"If-Match": str(expected_revision)}
        await self._request(
            "DELETE",
            f"/api/v1/memory/namespaces/{quoted_ns}/entries/{encoded_key}",
            headers=headers,
            expect_no_content=True,
        )

    async def search_memory(
        self,
        namespace: str,
        request: SearchMemoryRequest | dict[str, Any],
    ) -> list[MemorySearchResult]:
        """Search live entries in a MemPlex namespace asynchronously."""
        quoted_ns = _quote_segment(namespace, "namespace")
        body = request.to_wire() if hasattr(request, "to_wire") else dict(request)
        data = await self._request("POST", f"/api/v1/memory/namespaces/{quoted_ns}/search", json_body=body)
        if not isinstance(data, dict):
            raise ValueError("search_memory response must be a JSON object")
        return [MemorySearchResult.from_wire(x) for x in _expect_array_or_null(data.get("results"), "results")]

    async def create_attestation(
        self, request: CreateAttestationRequest | dict[str, Any]
    ) -> WorkspaceAttestation:
        """Create and verify a workspace snapshot attestation asynchronously."""
        body = request.to_wire() if hasattr(request, "to_wire") else dict(request)
        return WorkspaceAttestation.from_wire(
            await self._request("POST", "/api/v1/attestations", json_body=body)
        )

    async def list_attestations(
        self,
        *,
        run_id: str | None = None,
        request_id: str | None = None,
        actor_id: str | None = None,
        principal_id: str | None = None,
        limit: int | None = None,
    ) -> list[WorkspaceAttestation]:
        """List workspace snapshot attestations asynchronously."""
        _validate_usage_limit(limit)
        params: dict[str, str] = {}
        for k, v in (
            ("run_id", run_id),
            ("request_id", request_id),
            ("actor_id", actor_id),
            ("principal_id", principal_id),
        ):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        if limit is not None:
            params["limit"] = str(limit)
        data = await self._request("GET", "/api/v1/attestations", params=params)
        if not isinstance(data, dict):
            raise ValueError("attestations response must be a JSON object")
        return [
            WorkspaceAttestation.from_wire(x)
            for x in _expect_array_or_null(data.get("attestations"), "attestations")
        ]

    async def get_attestation(self, id: str) -> WorkspaceAttestation:
        """Fetch one visible workspace snapshot attestation asynchronously."""
        quoted = _quote_segment(id, "id")
        return WorkspaceAttestation.from_wire(await self._request("GET", f"/api/v1/attestations/{quoted}"))
