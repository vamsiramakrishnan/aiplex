"""Synchronous HTTP client for the AIPlex control-plane API."""

from __future__ import annotations

import json
import os
import re
from collections.abc import Iterator, Sequence
from typing import Any
from urllib.parse import quote, unquote, urljoin, urlsplit

import httpx

from .errors import AiplexError, parse_retry_after, redact_value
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


_OWNED_HOOKS = {"response": [_refuse_redirect_hook]}


def _quote_segment(value: str, name: str = "id") -> str:
    if not isinstance(value, str) or not value or value.strip() != value:
        raise ValueError(f"{name} must be a non-empty string without surrounding whitespace")
    if len(value.encode("utf-8")) > 512:
        raise ValueError(f"{name} must be at most 512 UTF-8 bytes")
    encoded = quote(value, safe="")
    current = encoded
    # Match the Go SDK's router-boundary check, including nested percent
    # encoding. Encoding alone does not protect dot segments from URL cleanup.
    for _ in range(8):
        if current in {".", ".."} or any(c in current for c in "/\\\x00\r\n"):
            raise ValueError(f"{name} must be a single resource path segment")
        if re.search(r"%(?![0-9a-fA-F]{2})", current):
            raise ValueError(f"{name} contains invalid path encoding")
        try:
            decoded = unquote(current, errors="strict")
        except UnicodeDecodeError:
            raise ValueError(f"{name} contains invalid path encoding") from None
        if decoded == current:
            return encoded
        current = decoded
    raise ValueError(f"{name} contains excessive path encoding")


def _validate_positive_revision(revision: int) -> None:
    if isinstance(revision, bool) or not isinstance(revision, int) or revision <= 0:
        raise ValueError("revision must be a positive integer")


def _validate_non_negative_revision(revision: int) -> None:
    if isinstance(revision, bool) or not isinstance(revision, int) or revision < 0:
        raise ValueError("revision must be a non-negative integer")


_CALLER_VIEWS_ONLY = (
    "full access-point records require an operator role; use list_visible_access_points for caller views"
)


def _refuse_caller_views(items: Any) -> None:
    """The access-point list answers a caller without an operator role with
    caller views (id, display_name, endpoints). They are not records: refuse
    them by name instead of failing on a missing revision or specification."""
    if isinstance(items, list) and any(isinstance(i, dict) and "spec" not in i and "revision" not in i for i in items):
        raise AiplexError(_CALLER_VIEWS_ONLY, code="decode_error", status_code=None)


def _validate_usage_limit(limit: int | None) -> None:
    if limit is None:
        return
    if isinstance(limit, bool) or not isinstance(limit, int) or limit < 1 or limit > 1000:
        raise ValueError("limit must be between 1 and 1000")


def _validate_overview_limit(limit: int | None) -> None:
    if limit is None:
        return
    if isinstance(limit, bool) or not isinstance(limit, int) or limit < 1:
        raise ValueError("limit must be a positive integer")


def _validate_overview_kind(kind: str) -> None:
    if not isinstance(kind, str) or kind not in _VALID_OVERVIEW_KINDS:
        raise ValueError(f"invalid overview subject kind: {kind!r}")


def _expect_array(data: Any, name: str) -> list[Any]:
    if not isinstance(data, list):
        raise AiplexError(f"{name} must be a JSON array", code="decode_error", status_code=None)
    return data


class Client:
    """HTTP client for the AIPlex control-plane API."""

    def __init__(
        self,
        base_url: str | None = None,
        token: str | None = None,
        *,
        timeout: float = 30.0,
        http_client: httpx.Client | None = None,
    ) -> None:
        resolved_url = base_url if base_url is not None else os.environ.get("AIPLEX_URL")
        if not resolved_url or not resolved_url.strip():
            raise ValueError("base_url is required (pass base_url or set AIPLEX_URL)")
        resolved_token = token if token is not None else os.environ.get("AIPLEX_TOKEN")
        if not resolved_token or not resolved_token.strip():
            raise ValueError("token is required (pass token or set AIPLEX_TOKEN)")

        self._base_url: str = resolved_url.rstrip("/")
        self._token: str = resolved_token
        self._timeout: float = timeout
        if http_client is not None:
            self._client: httpx.Client = http_client
            self._owns_client: bool = False
        else:
            # Never follow a redirect: it would carry the bearer token to
            # whatever the redirect names. The API does not redirect.
            # The response hook runs before httpx builds the redirect request,
            # which raises on a Location it cannot parse and would hide the status.
            self._client = httpx.Client(
                timeout=timeout,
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

    def _request(
        self,
        method: str,
        path: str,
        *,
        params: dict[str, str] | None = None,
        json_body: Any = None,
        headers: dict[str, str] | None = None,
        expect_no_content: bool = False,
    ) -> Any:
        url = f"{self._base_url}{path}"
        req_headers: dict[str, str] = {
            "Authorization": f"Bearer {self._token}",
            "Accept": "application/json",
            "User-Agent": _USER_AGENT,
        }
        content: bytes | None = None
        if json_body is not None:
            req_headers["Content-Type"] = "application/json"
            content = json.dumps(json_body).encode("utf-8")
        if headers:
            req_headers.update(headers)

        clean_params: dict[str, str] | None = None
        if params:
            clean_params = {k: v for k, v in params.items() if v is not None and v != ""}

        try:
            response = self._client.request(
                method=method,
                url=url,
                params=clean_params,
                content=content,
                headers=req_headers,
                timeout=self._timeout,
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

        status = response.status_code
        if status in _REDIRECT_STATUSES:
            raise _redirect_refused(response, url)
        if status < 200 or status >= 300:
            raise self._parse_error(response)

        if expect_no_content or status == 204:
            return None

        try:
            return response.json()
        except Exception:
            raise AiplexError(
                "invalid JSON in response body",
                code="decode_error",
                status_code=None,
            ) from None

    def _parse_error(self, response: httpx.Response) -> AiplexError:
        """Decode a refusal the way the Go and TypeScript SDKs do.

        The code comes from the body (``code``, or ``error.code`` in a nested
        envelope), else from ``X-Aiplex-Error-Code`` (a plain-text refusal AIPlex
        produced), else ``"unknown"``. The request ID comes from the body, else
        from ``X-Aiplex-Request-Id`` or ``X-Request-Id``. ``Retry-After``
        becomes ``retry_after`` in seconds.
        """
        status = response.status_code
        reason = response.reason_phrase or f"HTTP {status}"
        try:
            body = response.json()
        except Exception:
            body = None

        def text(value: Any) -> str | None:
            return redact_value(value, self._token) if isinstance(value, str) and value != "" else None

        def header(name: str) -> str | None:
            value = response.headers.get(name)
            return value.strip() or None if isinstance(value, str) else None

        obj: dict[str, Any] = body if isinstance(body, dict) else {}
        nested = obj.get("error") if isinstance(obj.get("error"), dict) else {}
        code = text(obj.get("code")) or text(nested.get("code")) or text(header("X-Aiplex-Error-Code")) or "unknown"
        message = text(obj.get("message")) or text(nested.get("message")) or redact_value(reason, self._token)
        raw_details = obj.get("details")
        details = redact_value(raw_details, self._token) if isinstance(raw_details, dict) else None
        request_id = text(obj.get("request_id")) or text(header("X-Aiplex-Request-Id")) or text(header("X-Request-Id"))
        return AiplexError(
            message,
            code=code,
            status_code=status,
            details=details,
            request_id=request_id,
            trace_id=text(obj.get("trace_id")),
            attempt_id=text(header("X-Aiplex-Attempt-ID")),
            etag=text(header("ETag")),
            retry_after=parse_retry_after(response.headers.get("Retry-After")),
        )

    def list_visible_access_points(self) -> list[AccessPointCallerView]:
        """Read caller-facing views for admitted callers or operators."""
        data = self._request("GET", "/api/v1/access-points/")
        return [AccessPointCallerView.from_wire(x) for x in _expect_array(data, "access_points")]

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

    def get_budget_status(self, id: str) -> BudgetStatus:
        """Counters of a budget in its current window.

        Members of the budget see spent, reserved and remaining; operators see
        more. A caller who is not a direct member gets a not-found error.
        """
        quoted = _quote_segment(id, "id")
        return BudgetStatus.from_wire(self._request("GET", f"/api/v1/budgets/{quoted}/status"))

    def list_budgets(self) -> list[BudgetRecord]:
        """List every budget of the tenant (operators only)."""
        data = self._request("GET", "/api/v1/budgets")
        return [BudgetRecord.from_wire(item) for item in _expect_array(data, "budgets list")]

    def get_budget(self, id: str) -> BudgetRecord:
        """Fetch one budget with its current revision (operators only)."""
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
        if not isinstance(data, list):
            raise AiplexError(
                "access points list must be a JSON array",
                code="decode_error",
                status_code=None,
            )
        _refuse_caller_views(data)
        return [AccessPointRecord.from_wire(item) for item in data]

    def get_access_point(self, id: str) -> AccessPointRecord:
        """Fetch a single access point by ID."""
        quoted = _quote_segment(id, "id")
        data = self._request("GET", f"/api/v1/access-points/{quoted}")
        return AccessPointRecord.from_wire(data)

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

    def connect_access_point(self, id: str, client: str | None = None) -> ConnectConfig:
        """Return client connection configuration for an access point."""
        quoted = _quote_segment(id, "id")
        params: dict[str, str] = {}
        if client is not None and client != "":
            params["client"] = client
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
        if not isinstance(id, str) or not id:
            raise ValueError("id must be a non-empty string")
        quoted_kind = _quote_segment(kind, "kind")
        params: dict[str, str] = {}
        if since is not None and since != "":
            params["since"] = since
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
        if isinstance(score, bool) or not isinstance(score, (int, float)) or not -1 <= score <= 1:
            raise ValueError("score must be a number between -1 and 1")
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
        if not isinstance(data, list):
            raise AiplexError(
                "model prices list must be a JSON array",
                code="decode_error",
                status_code=None,
            )
        return [ModelPriceRecord.from_wire(item) for item in data]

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
        if not isinstance(data, list):
            raise AiplexError(
                "model surfaces list must be a JSON array",
                code="decode_error",
                status_code=None,
            )
        return [ModelSurface.from_wire(item) for item in data]

    def get_model_surface(self, id: str) -> ModelSurface:
        """Fetch a single LLM model surface by ID."""
        quoted = _quote_segment(id, "id")
        data = self._request("GET", f"/api/v1/llm/surfaces/{quoted}")
        return ModelSurface.from_wire(data)

    def list_tool_connections(self) -> list[ToolConnection]:
        """List all configured MCP tool connections."""
        data = self._request("GET", "/api/v1/mcp/connections")
        if not isinstance(data, list):
            raise AiplexError(
                "tool connections list must be a JSON array",
                code="decode_error",
                status_code=None,
            )
        return [ToolConnection.from_wire(item) for item in data]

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
        return [HookPolicyRecord.from_wire(item) for item in _expect_array(data, "hook policies list")]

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
        return [AccessPolicyRecord.from_wire(item) for item in _expect_array(data, "access policies list")]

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
