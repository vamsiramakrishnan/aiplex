"""Wave 4 typed control-plane, federation, gateway, and fleet client methods."""

from __future__ import annotations

import json
import math
import re
import uuid
from collections.abc import Callable, Iterator, Sequence
from dataclasses import replace
from typing import Any
from urllib.parse import quote, unquote

from ._codec import _expect_dict, _expect_list, _serialize_wire_value
from ._sandbox import SandboxLease, SandboxPolicy, SandboxRequest, _sandbox_leases
from ._models_wave4 import (
    A2AGatewayRPCResponse,
    AccessPointAgentsDiscovery,
    AgentBindingRequest,
    AgentConnectionSharesResult,
    AgentIdentityPlan,
    AgentIdentityPresetCatalog,
    AgentVerifyResponse,
    AlertDeliveryResult,
    AlertEventCatalog,
    AlertWebhookRecord,
    AlertWebhookSpec,
    AuditEvent,
    AuditExportResult,
    AuditExportTrailer,
    AuditPage,
    BindingView,
    BudgetAdjustment,
    BudgetAdjustmentRecord,
    BudgetTopUpRequest,
    ConnectionTool,
    CreateSharedAgentInput,
    CreateSharedSkillInput,
    CurrentTenantResponse,
    DashboardStats,
    Delegation,
    DelegationChain,
    DelegationsPage,
    EgressEvaluateRequest,
    EgressEvaluateResponse,
    EgressSettleRequest,
    EgressSettleResponse,
    EnvoyLiteBundle,
    EnvoyLiteRequest,
    ExecutionEvent,
    ExecutionRun,
    FleetDecisionRequest,
    FleetDecisionResult,
    FleetDeviceDetail,
    FleetDevicePage,
    FleetDeviceRecord,
    FleetDeviceUpdate,
    FleetEnrollRequest,
    FleetReceipt,
    FleetReceiptResult,
    FleetRing,
    FleetRingPage,
    FleetRingRecord,
    FleetRollout,
    FleetRolloutPage,
    FleetRolloutRecord,
    FleetRolloutReport,
    ForkResourceInput,
    GatewayAgentCard,
    InvalidateResponse,
    LoginDiscovery,
    MarketplaceAnalyticsReport,
    MarketplaceCatalogPage,
    MDMBundle,
    MDMCatalog,
    MDMRenderRequest,
    OAuthAuthorizationStart,
    OAuthProfile,
    OAuthProfileRecord,
    OAuthSessionStatus,
    OIDCDiscoveryRequest,
    OIDCDiscoveryResponse,
    OperatorAudit,
    Plane,
    PlatformPostureReport,
    PolicyDenial,
    PolicyDenialsPage,
    PriceCatalogEntry,
    PriceCatalogImportRequest,
    PriceCatalogImportResponse,
    PriceCatalogSearchResponse,
    PublishSharedAgentVersionInput,
    PublishSharedSkillVersionInput,
    ReadinessReport,
    RecordDelegationRequest,
    RecordSkillInvocationRequest,
    RunsHealth,
    RunsPage,
    SharedAgent,
    SharedAgentInvokeInput,
    SharedAgentInvokeResult,
    SharedAgentPublishResult,
    SharedSkill,
    SharedSkillBundle,
    SharedSkillPublishResult,
    SkillInvocation,
    SkillServerSummary,
    TenantListResponse,
    TenantSpec,
    TenantSummary,
    TenantView,
    ToolAuthCatalog,
    ToolAuthorizationChallenge,
    ToolAuthorizationResponse,
    ToolAuthorizationSessionInfo,
    ToolCallResult,
    ToolRulesTestRequest,
    ToolRulesTestResult,
    TrustAttestationResult,
    TrustGovernanceInput,
    TrustQuarantineResult,
    TrustSummary,
    UpdateDelegationRequest,
    UpdateSharesInput,
    UsageBackfillRequest,
    UsageBackfillResult,
    UserIdentityPlan,
    UserIdentityPresetCatalog,
    UserProviderRequest,
    UserProviderView,
    UserVerifyResponse,
    VoidBudgetAdjustmentResult,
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
from .errors import AiplexError
from .models import ResourcePage, ToolAuth, ToolConnection, ToolConnectionChange, ToolPolicy, ToolSchemaPinPolicy

_USE_DEFAULT_TIMEOUT = object()

_TAG_KEY_RE = re.compile(r"^[a-z][a-z0-9_.-]{0,31}$")
_CLIENT_REQUEST_ID_RE = re.compile(r"^[A-Za-z0-9._:-]{1,128}$")
_TENANT_ID_RE = re.compile(r"^[a-z0-9][a-z0-9._-]{0,62}$")
_MAX_TAGS = 16
_MAX_TAG_VALUE_LEN = 128
_MAX_TAGS_HEADER_BYTES = 512
_TAG_OVERFLOW_VALUE = "__overflow__"


def _reject_non_finite_json(token: str) -> Any:
    raise ValueError(f"non-finite JSON constant {token!r} is not permitted")


def _dump_json_strict(payload: Any) -> bytes:
    serialized = _serialize_wire_value(payload)
    try:
        return json.dumps(serialized, allow_nan=False).encode("utf-8")
    except ValueError as exc:
        raise ValueError(f"request JSON must only contain finite numeric values: {exc}") from None


def _decode_json_strict(content: bytes) -> Any:
    return json.loads(content, parse_constant=_reject_non_finite_json)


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


def _quote_memory_key_path(key: str) -> str:
    if (
        not isinstance(key, str)
        or not key
        or key.startswith("/")
        or key.endswith("/")
        or any(c in key for c in "\\\x00\r\n")
    ):
        raise ValueError("memory key must be a non-empty relative path without traversal or control characters")
    parts = key.split("/")
    out: list[str] = []
    for part in parts:
        if part in {"", ".", ".."}:
            raise ValueError("memory key contains invalid or traversal path segment")
        out.append(_quote_segment(part, "key"))
    return "/".join(out)


def _format_memory_tags_query(tags: dict[str, str] | None) -> str | None:
    if not tags:
        return None
    if not isinstance(tags, dict):
        raise ValueError("tags must be a dict of string pairs")
    pairs: list[str] = []
    for k in sorted(tags):
        v = tags[k]
        if not isinstance(k, str) or not isinstance(v, str) or not k.strip() or not v.strip():
            raise ValueError("memory tag filter keys and values must be non-empty strings")
        pairs.append(f"{k.strip()}={v.strip()}")
    return ",".join(pairs) if pairs else None


def validate_tenant_id(tenant_id: str, name: str = "id") -> str:
    """Validate and URL-escape a canonical tenant identifier."""
    if not isinstance(tenant_id, str) or tenant_id.strip() != tenant_id:
        raise ValueError(f"tenant {name} {tenant_id!r} must not have surrounding whitespace")
    if tenant_id.startswith("__") or not _TENANT_ID_RE.match(tenant_id):
        raise ValueError(
            f"tenant {name} {tenant_id!r} is not canonical "
            "(expected [a-z0-9][a-z0-9._-]{0,62}, not starting with __)"
        )
    return _quote_segment(tenant_id, name)


def _budget_adjustment_base_path(target_kind: str, target_id: str) -> str:
    if target_kind == "override_group":
        return f"/api/v1/budgets/override-groups/{_quote_segment(target_id, 'group')}"
    return f"/api/v1/budgets/{_quote_segment(target_id, 'budget_id')}"


def _budget_adjustment_delete_path(base_path: str, adj_id: str) -> str:
    if not isinstance(adj_id, str) or not adj_id.strip():
        raise ValueError("adjustment id must be a non-empty string")
    cleaned = adj_id.strip()
    if ".." in cleaned or any(c in cleaned for c in "\r\n\x00\\?"):
        raise ValueError("invalid adjustment id")
    if "/" in cleaned:
        prefix, digest = cleaned.split("/", 1)
        if not prefix or not digest or "/" in digest:
            raise ValueError("invalid adjustment id")
        return f"{base_path}/adjustments/{_quote_segment(prefix, 'adj_id')}/{_quote_segment(digest, 'adj_id')}"
    return f"{base_path}/adjustments/{_quote_segment(cleaned, 'adj_id')}"


def _validate_positive_revision(revision: int) -> None:
    if isinstance(revision, bool) or not isinstance(revision, int) or revision <= 0:
        raise ValueError("revision must be a positive integer")


def _validate_non_negative_revision(revision: int) -> None:
    if isinstance(revision, bool) or not isinstance(revision, int) or revision < 0:
        raise ValueError("revision must be a non-negative integer")


def _validate_usage_limit(limit: int | None) -> None:
    if limit is None:
        return
    if isinstance(limit, bool) or not isinstance(limit, int) or limit < 1 or limit > 1000:
        raise ValueError("limit must be between 1 and 1000")


def _validate_positive_limit(limit: int | None, *, max_limit: int | None = None, name: str = "limit") -> None:
    if limit is None:
        return
    if isinstance(limit, bool) or not isinstance(limit, int) or limit < 1:
        raise ValueError(f"{name} must be a positive integer")
    if max_limit is not None and limit > max_limit:
        raise ValueError(f"{name} must be between 1 and {max_limit}")


def _clean_optional_param(value: str | Plane | None, name: str) -> str | None:
    if value is None:
        return None
    if isinstance(value, Plane):
        value = value.value
    if not isinstance(value, str):
        raise ValueError(f"{name} must be a string")
    stripped = value.strip()
    if value != "" and stripped == "":
        raise ValueError(f"{name} must not be whitespace-only")
    return stripped or None


def _clean_required_param(value: str, name: str) -> str:
    if not isinstance(value, str):
        raise ValueError(f"{name} must be a string")
    stripped = value.strip()
    if not stripped:
        raise ValueError(f"{name} is required")
    return stripped


def _expect_array(data: Any, name: str) -> list[Any]:
    if not isinstance(data, list):
        raise AiplexError(f"{name} must be a JSON array", code="decode_error", status_code=None)
    return data


def _expect_array_or_null(data: Any, name: str) -> list[Any]:
    if data is None:
        return []
    return _expect_array(data, name)


def format_tags(tags: dict[str, str] | None) -> str:
    """Validate and encode correlation tags for the ``X-AIPlex-Tags`` header."""
    if not tags:
        return ""
    if not isinstance(tags, dict):
        raise ValueError("tags must be a dict of string keys to string values")
    if len(tags) > _MAX_TAGS:
        raise ValueError(f"at most {_MAX_TAGS} tags are allowed")
    parts: list[str] = []
    for k in sorted(tags):
        if not isinstance(k, str) or not _TAG_KEY_RE.match(k):
            raise ValueError(f"invalid tag key {k!r} ([a-z][a-z0-9_.-]{{0,31}})")
        v = tags[k]
        if (
            not isinstance(v, str)
            or len(v) == 0
            or len(v) > _MAX_TAG_VALUE_LEN
            or v == _TAG_OVERFLOW_VALUE
            or any(ord(ch) < 0x20 or ord(ch) == 0x7F or ch in ",=" for ch in v)
        ):
            raise ValueError(f"invalid tag value for key {k!r}")
        parts.append(f"{k}={v}")
    encoded = ",".join(parts)
    if len(encoded.encode("utf-8")) > _MAX_TAGS_HEADER_BYTES:
        raise ValueError(f"formatted X-AIPlex-Tags header exceeds {_MAX_TAGS_HEADER_BYTES} bytes")
    return encoded


def validate_client_request_id(request_id: str | None) -> str | None:
    """Validate an ``X-Client-Request-Id`` identifier against control-plane rules."""
    if request_id is None or request_id == "":
        return None
    if not isinstance(request_id, str):
        raise ValueError("client_request_id must be a string")
    if len(request_id) > 128 or not _CLIENT_REQUEST_ID_RE.match(request_id):
        raise ValueError("client_request_id must match [A-Za-z0-9._:-]{1,128}")
    return request_id


def new_client_request_uuid() -> str:
    """Return a fresh UUIDv4 correlation identifier."""
    return str(uuid.uuid4())


def _execution_headers(
    client_request_id: str | None = None,
    tags: dict[str, str] | None = None,
) -> tuple[dict[str, str], str]:
    if client_request_id is not None and isinstance(client_request_id, str) and client_request_id.strip() == "":
        raise ValueError("client_request_id must not be whitespace-only")
    validated = validate_client_request_id(client_request_id)
    req_id = validated if validated is not None else new_client_request_uuid()
    headers = {
        "X-Client-Request-Id": req_id,
        "X-Request-Id": req_id,
    }
    if tags:
        formatted = format_tags(tags)
        if formatted:
            headers["X-AIPlex-Tags"] = formatted
    return headers, req_id


def _clean_idempotency_key(idempotency_key: str | None) -> dict[str, str] | None:
    if idempotency_key is None or idempotency_key == "":
        return None
    if not isinstance(idempotency_key, str):
        raise ValueError("idempotency_key must be a string")
    stripped = idempotency_key.strip()
    if not stripped:
        raise ValueError("idempotency_key must not be whitespace-only")
    return {"Idempotency-Key": stripped}


def _response_request_id(headers: Any, fallback: str | None = None) -> str | None:
    if headers is not None:
        for key in ("X-Aiplex-Request-Id", "X-Request-Id", "X-Upstream-Request-Id"):
            val = headers.get(key)
            if isinstance(val, str) and val.strip():
                return val.strip()
    return fallback


def _to_wire_payload(value: Any, name: str) -> dict[str, Any]:
    if hasattr(value, "to_wire"):
        return value.to_wire()
    if isinstance(value, dict):
        return _serialize_wire_value(value)
    raise ValueError(f"{name} must be a model instance or dict")


def _shared_query(
    *,
    owner: str | None = None,
    owner_group: str | None = None,
    created_by_kind: str | None = None,
    visibility: str | None = None,
    min_trust_tier: str | None = None,
    q: str | None = None,
    tags: dict[str, str] | None = None,
    limit: int | None = None,
    include_unadmitted: bool = False,
) -> dict[str, str]:
    params: dict[str, str] = {}
    for k, v in (
        ("owner", owner),
        ("owner_group", owner_group),
        ("created_by_kind", created_by_kind),
        ("visibility", visibility),
        ("min_trust_tier", min_trust_tier),
        ("q", q),
    ):
        cleaned = _clean_optional_param(v, k)
        if cleaned is not None:
            params[k] = cleaned
    for k, v in (tags or {}).items():
        ks = _clean_optional_param(k, "tag key")
        if ks is not None:
            params[f"tag.{ks}"] = v
    if include_unadmitted:
        params["include_unadmitted"] = "true"
    if limit is not None:
        _validate_positive_limit(limit, name="limit")
        params["limit"] = str(limit)
    return params


def _build_audit_params(
    *,
    resource_kind: str | None = None,
    resource_id: str | None = None,
    action: str | None = None,
    principal_id: str | None = None,
    q: str | None = None,
    status_code: int | None = None,
    since: str | None = None,
    until: str | None = None,
    limit: int | None = None,
    cursor: str | None = None,
    for_export: bool = False,
) -> dict[str, str]:
    if status_code is not None:
        if isinstance(status_code, bool) or not isinstance(status_code, int) or status_code < 0 or status_code > 599:
            raise ValueError("status_code must be between 0 and 599")
    if not for_export and limit is not None:
        _validate_positive_limit(limit, max_limit=1000, name="limit")
    params: dict[str, str] = {}
    for k, v in (
        ("resource_kind", resource_kind),
        ("resource_id", resource_id),
        ("action", action),
        ("principal_id", principal_id),
        ("q", q),
        ("since", since),
        ("until", until),
        ("cursor", cursor),
    ):
        cleaned = _clean_optional_param(v, k)
        if cleaned is not None:
            params[k] = cleaned
    if status_code is not None and status_code > 0:
        params["status_code"] = str(status_code)
    if not for_export and limit is not None:
        params["limit"] = str(limit)
    return params


def _decode_audit_ndjson_line(raw_line: str) -> tuple[bool, AuditExportTrailer | None, AuditEvent | None]:
    try:
        obj = _decode_json_strict(raw_line.encode("utf-8"))
    except Exception as exc:
        raise AiplexError(f"decode audit export line: {exc}", code="decode_error", status_code=None) from None
    d = _expect_dict(obj, "audit_export_line")
    export_status = d.get("export_status")
    if isinstance(export_status, str) and export_status != "":
        return True, AuditExportTrailer.from_wire(d), None
    return False, None, AuditEvent.from_wire(d)


def _apply_tool_connection_change(spec: dict[str, Any], change: ToolConnectionChange) -> dict[str, Any]:
    if (
        (change.auth is not None and change.clear_auth)
        or (change.tools is not None and change.clear_tools)
        or (change.schema_pin is not None and change.clear_schema_pin)
    ):
        raise ValueError("conflicting tool connection change")
    out = dict(spec)
    raw_exec = out.get("execution")
    if raw_exec is not None and not isinstance(raw_exec, dict):
        raise AiplexError("tool connection execution must be an object", code="decode_error", status_code=None)
    execution = dict(raw_exec) if isinstance(raw_exec, dict) else {}
    has_execution = len(execution) > 0

    if change.clear_auth:
        if execution.get("credential_mode") == "connection-auth":
            raise ValueError("connection uses connection-auth; set another auth type instead of clearing it")
        out.pop("auth", None)
    if change.auth is not None:
        auth_wire = _to_wire_payload(change.auth, "change.auth")
        auth_type = auth_wire.get("type")
        if not isinstance(auth_type, str) or not auth_type.strip():
            raise ValueError("auth.type is required")
        if auth_type != "oauth_user" and not has_execution:
            raise ValueError(f"auth type {auth_type} requires a connection with managed execution")
        out["auth"] = auth_wire
        if has_execution:
            execution["credential_mode"] = "delegated-oauth" if auth_type == "oauth_user" else "connection-auth"
            execution["identity_ref"] = ""
            out["execution"] = execution

    if change.clear_tools:
        out.pop("tools", None)
    if change.tools is not None:
        if not has_execution:
            raise ValueError("a tools policy requires a connection with managed execution")
        out["tools"] = _to_wire_payload(change.tools, "change.tools")

    if change.clear_schema_pin:
        out.pop("schema_pin", None)
    if change.schema_pin is not None:
        out["schema_pin"] = _to_wire_payload(change.schema_pin, "change.schema_pin")

    return out


def _sandbox_policy_body(policy: SandboxPolicy | dict[str, Any], revision: int) -> dict[str, Any]:
    _validate_non_negative_revision(revision)
    body = _to_wire_payload(policy, "policy")
    if body.pop("revision", revision) != revision:
        raise ValueError("sandbox policy revision differs from the expected revision")
    return body


class _ClientWave4Mixin:
    """Mixin supplying all Wave 4 control-plane, federation, gateway, and fleet methods."""

    # Abstract methods implemented on Client:
    _request: Any
    _request_with_headers: Any
    _open_stream: Any
    _parse_error: Any
    get_tool_connection: Any
    put_tool_connection: Any

    # ---- Tenants ----

    def current_tenant(self) -> CurrentTenantResponse:
        """Return the caller's verified tenant and deployment tenancy posture."""
        return CurrentTenantResponse.from_wire(self._request("GET", "/api/v1/tenant"))

    def list_tenants(self, query: str | None = None) -> TenantListResponse:
        """List registered tenants, optionally filtered by substring query ``q``."""
        params: dict[str, str] = {}
        cleaned = _clean_optional_param(query, "query")
        if cleaned is not None:
            params["q"] = cleaned
        return TenantListResponse.from_wire(self._request("GET", "/api/v1/tenants", params=params))

    def get_tenant(self, id: str) -> TenantView:
        """Fetch a single tenant directory entry with live counts."""
        quoted = validate_tenant_id(id, "id")
        return TenantView.from_wire(self._request("GET", f"/api/v1/tenants/{quoted}"))

    def put_tenant(self, spec: TenantSpec | dict[str, Any], revision: int = 0) -> TenantView:
        """Create (revision 0) or replace a tenant entry."""
        _validate_non_negative_revision(revision)
        body = _to_wire_payload(spec, "spec")
        tid = body.get("id")
        if not isinstance(tid, str):
            raise ValueError("spec.id is required")
        quoted = validate_tenant_id(tid, "spec.id")
        data = self._request(
            "PUT",
            f"/api/v1/tenants/{quoted}",
            json_body=body,
            headers={"If-Match": str(revision)},
        )
        return TenantView.from_wire(data)

    def delete_tenant(self, id: str, revision: int) -> None:
        """Delete a tenant entry at the given positive revision."""
        quoted = validate_tenant_id(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/tenants/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def get_tenant_summary(self, id: str) -> TenantSummary:
        """Fetch an administrator summary (resources + recent audit) for one tenant."""
        quoted = validate_tenant_id(id, "id")
        return TenantSummary.from_wire(self._request("GET", f"/api/v1/tenants/{quoted}/summary"))

    # ---- Marketplace ----

    def list_marketplace(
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
        """Query the unified, tenant-scoped marketplace catalog."""
        if limit is not None:
            _validate_positive_limit(limit, max_limit=200, name="limit")
        if offset is not None and (isinstance(offset, bool) or not isinstance(offset, int) or offset < 0):
            raise ValueError("offset must be a non-negative integer")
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
        return MarketplaceCatalogPage.from_wire(self._request("GET", "/api/v1/marketplace", params=params))

    def get_marketplace_analytics(
        self,
        *,
        plane: str | Plane | None = None,
        resource_id: str | None = None,
        since: str | None = None,
        until: str | None = None,
        include_reported: bool = False,
        limit: int | None = None,
    ) -> MarketplaceAnalyticsReport:
        """Fetch authoritative marketplace usage & corroborated skill activation analytics."""
        if limit is not None:
            _validate_positive_limit(limit, max_limit=200, name="limit")
        params: dict[str, str] = {}
        for k, v in (
            ("plane", plane),
            ("resource_id", resource_id),
            ("since", since),
            ("until", until),
        ):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        if include_reported:
            params["include_reported"] = "true"
        if limit is not None:
            params["limit"] = str(limit)
        return MarketplaceAnalyticsReport.from_wire(
            self._request("GET", "/api/v1/marketplace/analytics", params=params)
        )

    # ---- Dashboard & Runs ----

    def get_dashboard_stats(self) -> DashboardStats:
        """Return aggregated dashboard counters across planes and usage."""
        return DashboardStats.from_wire(self._request("GET", "/api/v1/dashboard/stats"))

    def list_policy_denials(
        self,
        *,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> PolicyDenialsPage:
        """Return a cursor-paginated page of recorded policy denials."""
        if limit is not None:
            _validate_positive_limit(limit, name="limit")
        params: dict[str, str] = {}
        if limit is not None:
            params["limit"] = str(limit)
        cleaned_cursor = _clean_optional_param(cursor, "cursor")
        if cleaned_cursor is not None:
            params["cursor"] = cleaned_cursor
        return PolicyDenialsPage.from_wire(self._request("GET", "/api/v1/dashboard/denials", params=params))

    def record_policy_denial(self, denial: PolicyDenial | dict[str, Any]) -> PolicyDenial:
        """Append a reported policy denial event."""
        body = _to_wire_payload(denial, "denial")
        return PolicyDenial.from_wire(self._request("POST", "/api/v1/dashboard/denials", json_body=body))

    def list_runs(
        self,
        *,
        tenant_id: str | None = None,
        agent_id: str | None = None,
        has_unknown_effects: bool | None = None,
        has_obligations: bool | None = None,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> RunsPage:
        """Return a paginated list of execution runs."""
        _validate_usage_limit(limit)
        params: dict[str, str] = {}
        for k, v in (("tenant_id", tenant_id), ("agent_id", agent_id), ("cursor", cursor)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        if has_unknown_effects is not None:
            params["has_unknown_effects"] = "true" if has_unknown_effects else "false"
        if has_obligations is not None:
            params["has_obligations"] = "true" if has_obligations else "false"
        if limit is not None:
            params["limit"] = str(limit)
        return RunsPage.from_wire(self._request("GET", "/api/v1/runs", params=params))

    def get_runs_health(self) -> RunsHealth:
        """Return ingest freshness and operator-action availability for execution runs."""
        return RunsHealth.from_wire(self._request("GET", "/api/v1/runs/_health"))

    def get_run(self, id: str) -> ExecutionRun:
        """Fetch a single execution run by ID."""
        quoted = _quote_segment(id, "id")
        return ExecutionRun.from_wire(self._request("GET", f"/api/v1/runs/{quoted}"))

    def list_run_events(
        self,
        id: str,
        *,
        from_seq: int | None = None,
        limit: int | None = None,
    ) -> list[ExecutionEvent]:
        """List timeline events recorded for an execution run."""
        quoted = _quote_segment(id, "id")
        params: dict[str, str] = {}
        if from_seq is not None:
            if isinstance(from_seq, bool) or not isinstance(from_seq, int) or from_seq < 0:
                raise ValueError("from_seq must be a non-negative integer")
            params["from_seq"] = str(from_seq)
        if limit is not None:
            _validate_positive_limit(limit, name="limit")
            params["limit"] = str(limit)
        data = _expect_dict(self._request("GET", f"/api/v1/runs/{quoted}/events", params=params), "run_events")
        return [ExecutionEvent.from_wire(x) for x in _expect_array_or_null(data.get("events"), "events")]

    def list_run_effects(self, id: str) -> list[ExecutionEvent]:
        """List effect events recorded for an execution run."""
        quoted = _quote_segment(id, "id")
        data = _expect_dict(self._request("GET", f"/api/v1/runs/{quoted}/effects"), "run_effects")
        return [ExecutionEvent.from_wire(x) for x in _expect_array_or_null(data.get("events"), "events")]

    def list_run_obligations(self, id: str) -> list[ExecutionEvent]:
        """List obligation events recorded for an execution run."""
        quoted = _quote_segment(id, "id")
        data = _expect_dict(self._request("GET", f"/api/v1/runs/{quoted}/obligations"), "run_obligations")
        return [ExecutionEvent.from_wire(x) for x in _expect_array_or_null(data.get("events"), "events")]

    def list_run_budgets(self, id: str) -> list[ExecutionEvent]:
        """List budget events recorded for an execution run."""
        quoted = _quote_segment(id, "id")
        data = _expect_dict(self._request("GET", f"/api/v1/runs/{quoted}/budgets"), "run_budgets")
        return [ExecutionEvent.from_wire(x) for x in _expect_array_or_null(data.get("events"), "events")]

    def list_run_operator_audit(self, id: str) -> list[OperatorAudit]:
        """List operator audit entries recorded for an execution run."""
        quoted = _quote_segment(id, "id")
        data = _expect_dict(self._request("GET", f"/api/v1/runs/{quoted}/operator-audit"), "operator_audit")
        return [OperatorAudit.from_wire(x) for x in _expect_array_or_null(data.get("audit"), "audit")]

    def redrive_run(self, id: str, *, idempotency_key: str | None = None) -> None:
        """Trigger operator redrive on an execution run."""
        quoted = _quote_segment(id, "id")
        self._request(
            "POST",
            f"/api/v1/runs/{quoted}/redrive",
            json_body={},
            headers=_clean_idempotency_key(idempotency_key),
            expect_no_content=True,
        )

    def reconcile_run(self, id: str, *, idempotency_key: str | None = None) -> None:
        """Trigger operator reconciliation on an execution run."""
        quoted = _quote_segment(id, "id")
        self._request(
            "POST",
            f"/api/v1/runs/{quoted}/reconcile",
            json_body={},
            headers=_clean_idempotency_key(idempotency_key),
            expect_no_content=True,
        )

    def cancel_run(
        self,
        id: str,
        reason: str = "",
        *,
        idempotency_key: str | None = None,
    ) -> None:
        """Cancel an execution run with an optional reason."""
        quoted = _quote_segment(id, "id")
        if not isinstance(reason, str):
            raise ValueError("reason must be a string")
        self._request(
            "POST",
            f"/api/v1/runs/{quoted}/cancel",
            json_body={"reason": reason},
            headers=_clean_idempotency_key(idempotency_key),
            expect_no_content=True,
        )

    def signal_run(
        self,
        id: str,
        gate_name: str,
        resolution_json: str = "",
        *,
        idempotency_key: str | None = None,
    ) -> None:
        """Deliver an approval/gate resolution signal to an execution run."""
        quoted = _quote_segment(id, "id")
        gate = _clean_required_param(gate_name, "gate_name")
        if not isinstance(resolution_json, str):
            raise ValueError("resolution_json must be a string")
        body: dict[str, Any] = {"gate_name": gate}
        if resolution_json != "":
            body["resolution_json"] = resolution_json
        self._request(
            "POST",
            f"/api/v1/runs/{quoted}/signal",
            json_body=body,
            headers=_clean_idempotency_key(idempotency_key),
            expect_no_content=True,
        )

    def compensate_run(self, id: str, *, idempotency_key: str | None = None) -> None:
        """Trigger operator compensation on an execution run."""
        quoted = _quote_segment(id, "id")
        self._request(
            "POST",
            f"/api/v1/runs/{quoted}/compensate",
            json_body={},
            headers=_clean_idempotency_key(idempotency_key),
            expect_no_content=True,
        )

    def compact_run(self, id: str, *, idempotency_key: str | None = None) -> None:
        """Trigger out-of-band compaction on a settled execution run."""
        quoted = _quote_segment(id, "id")
        self._request(
            "POST",
            f"/api/v1/runs/{quoted}/compact",
            json_body={},
            headers=_clean_idempotency_key(idempotency_key),
            expect_no_content=True,
        )

    # ---- Audit ----

    def list_audit_events(
        self,
        *,
        resource_kind: str | None = None,
        resource_id: str | None = None,
        action: str | None = None,
        principal_id: str | None = None,
        q: str | None = None,
        status_code: int | None = None,
        since: str | None = None,
        until: str | None = None,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> AuditPage:
        """List tenant control-plane audit events with cursor pagination."""
        params = _build_audit_params(
            resource_kind=resource_kind,
            resource_id=resource_id,
            action=action,
            principal_id=principal_id,
            q=q,
            status_code=status_code,
            since=since,
            until=until,
            limit=limit,
            cursor=cursor,
            for_export=False,
        )
        return AuditPage.from_wire(self._request("GET", "/api/v1/audit", params=params))

    def stream_audit_export(
        self,
        *,
        resource_kind: str | None = None,
        resource_id: str | None = None,
        action: str | None = None,
        principal_id: str | None = None,
        q: str | None = None,
        status_code: int | None = None,
        since: str | None = None,
        until: str | None = None,
        cursor: str | None = None,
        on_event: Callable[[AuditEvent], None] | None = None,
    ) -> AuditExportTrailer:
        """Stream NDJSON audit events and verify the mandatory H5 ``AuditExportTrailer``."""
        params = _build_audit_params(
            resource_kind=resource_kind,
            resource_id=resource_id,
            action=action,
            principal_id=principal_id,
            q=q,
            status_code=status_code,
            since=since,
            until=until,
            cursor=cursor,
            for_export=True,
        )
        trailer: AuditExportTrailer | None = None
        with self._open_stream(
            "GET",
            "/api/v1/audit/export",
            params=params,
            headers={"Accept": "application/x-ndjson"},
            timeout=None,
        ) as resp:
            for raw_line in resp.iter_lines():
                line = raw_line.strip()
                if not line:
                    continue
                if trailer is not None:
                    raise AiplexError(
                        "unexpected audit data after export trailer",
                        code="decode_error",
                        status_code=None,
                    )
                is_trailer, parsed_trailer, ev = _decode_audit_ndjson_line(line)
                if is_trailer:
                    trailer = parsed_trailer
                    continue
                if ev is not None and on_event is not None:
                    on_event(ev)
        if trailer is None:
            raise AiplexError(
                "audit export stream ended without export trailer",
                code="decode_error",
                status_code=None,
            )
        if trailer.export_status == "error":
            msg = trailer.error or "export failed"
            raise AiplexError(f"audit export failed: {msg}", code="export_error", status_code=None)
        return trailer

    def export_audit_events(
        self,
        *,
        resource_kind: str | None = None,
        resource_id: str | None = None,
        action: str | None = None,
        principal_id: str | None = None,
        q: str | None = None,
        status_code: int | None = None,
        since: str | None = None,
        until: str | None = None,
        cursor: str | None = None,
    ) -> AuditExportResult:
        """Collect streamed NDJSON audit events and return ``AuditExportResult``."""
        events: list[AuditEvent] = []
        trailer = self.stream_audit_export(
            resource_kind=resource_kind,
            resource_id=resource_id,
            action=action,
            principal_id=principal_id,
            q=q,
            status_code=status_code,
            since=since,
            until=until,
            cursor=cursor,
            on_event=events.append,
        )
        return AuditExportResult(
            events=events,
            trailer=trailer,
            next_cursor=trailer.next_cursor,
            truncated=trailer.export_status == "truncated",
        )

    # ---- Alerts ----

    def list_alert_event_types(self) -> AlertEventCatalog:
        """List supported alert event types and webhook payload formats."""
        return AlertEventCatalog.from_wire(self._request("GET", "/api/v1/alerts/event-types"))

    def list_alert_webhooks(self) -> list[AlertWebhookRecord]:
        """List configured alert webhooks for the tenant."""
        data = _expect_dict(self._request("GET", "/api/v1/alerts/webhooks"), "alert_webhook_list")
        return [AlertWebhookRecord.from_wire(x) for x in _expect_array_or_null(data.get("webhooks"), "webhooks")]

    def get_alert_webhook(self, id: str) -> AlertWebhookRecord:
        """Fetch one alert webhook by ID."""
        quoted = _quote_segment(id, "id")
        return AlertWebhookRecord.from_wire(self._request("GET", f"/api/v1/alerts/webhooks/{quoted}"))

    def put_alert_webhook(
        self,
        spec: AlertWebhookSpec | dict[str, Any],
        revision: int = 0,
    ) -> AlertWebhookRecord:
        """Create (revision 0) or replace an alert webhook using ``If-Match``."""
        _validate_non_negative_revision(revision)
        body = _to_wire_payload(spec, "spec")
        wid = body.get("id")
        if not isinstance(wid, str):
            raise ValueError("spec.id is required")
        quoted = _quote_segment(wid, "spec.id")
        data = self._request(
            "PUT",
            f"/api/v1/alerts/webhooks/{quoted}",
            json_body=body,
            headers={"If-Match": str(revision)},
        )
        return AlertWebhookRecord.from_wire(data)

    def delete_alert_webhook(self, id: str, revision: int) -> None:
        """Delete an alert webhook at a positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/alerts/webhooks/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def test_alert_webhook(self, id: str) -> AlertDeliveryResult:
        """Send a test delivery to an alert webhook."""
        quoted = _quote_segment(id, "id")
        return AlertDeliveryResult.from_wire(self._request("POST", f"/api/v1/alerts/webhooks/{quoted}/test"))

    # ---- Budget Adjustments & Override Groups ----

    def _list_adjustments(
        self, target_kind: str, target_id: str, scope_key: str | None = None
    ) -> list[BudgetAdjustmentRecord]:
        base = _budget_adjustment_base_path(target_kind, target_id)
        params: dict[str, str] = {}
        cleaned_scope = _clean_optional_param(scope_key, "scope_key")
        if cleaned_scope is not None:
            params["scope_key"] = cleaned_scope
        data = self._request("GET", f"{base}/adjustments", params=params)
        return [BudgetAdjustmentRecord.from_wire(x) for x in _expect_array_or_null(data, "adjustments")]

    def _list_adjustments_page(
        self, target_kind: str, target_id: str, limit: int = 100, cursor: str | None = None
    ) -> ResourcePage[BudgetAdjustmentRecord]:
        base = _budget_adjustment_base_path(target_kind, target_id)
        _validate_usage_limit(limit)
        params = {"limit": str(limit)}
        if cursor is not None:
            params["cursor"] = cursor
        data = self._request("GET", f"{base}/adjustments", params=params)
        return ResourcePage.from_wire(data, BudgetAdjustmentRecord.from_wire)

    def _get_adjustment(self, target_kind: str, target_id: str, scope_key: str) -> BudgetAdjustmentRecord:
        sk = _clean_required_param(scope_key, "scope_key")
        records = self._list_adjustments(target_kind, target_id, sk)
        for rec in records:
            if rec.adjustment is not None and rec.adjustment.scope_key == sk:
                return rec
        if records:
            return records[0]
        raise AiplexError("budget adjustment not found", code="NOT_FOUND", status_code=404)

    def _put_adjustment(
        self,
        target_kind: str,
        target_id: str,
        adjustment: BudgetAdjustment | dict[str, Any],
        revision: int = 0,
    ) -> BudgetAdjustmentRecord:
        base = _budget_adjustment_base_path(target_kind, target_id)
        _validate_non_negative_revision(revision)
        body = _to_wire_payload(adjustment, "adjustment")
        data = self._request(
            "PUT",
            f"{base}/adjustments",
            json_body=body,
            headers={"If-Match": str(revision)},
        )
        return BudgetAdjustmentRecord.from_wire(data)

    def _delete_adjustment(self, target_kind: str, target_id: str, adj_id: str, revision: int) -> None:
        base = _budget_adjustment_base_path(target_kind, target_id)
        _validate_positive_revision(revision)
        path = _budget_adjustment_delete_path(base, adj_id)
        self._request(
            "DELETE",
            path,
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def _create_top_up(
        self,
        target_kind: str,
        target_id: str,
        request: BudgetTopUpRequest | dict[str, Any],
        revision: int | None = None,
    ) -> BudgetAdjustmentRecord:
        base = _budget_adjustment_base_path(target_kind, target_id)
        headers: dict[str, str] | None = None
        if revision is not None:
            _validate_non_negative_revision(revision)
            headers = {"If-Match": str(revision)}
        body = _to_wire_payload(request, "request")
        data = self._request("POST", f"{base}/top-ups", json_body=body, headers=headers)
        return BudgetAdjustmentRecord.from_wire(data)

    def _void_adjustment_entry(
        self,
        target_kind: str,
        target_id: str,
        scope_key: str,
        entry_id: str,
        revision: int | None = None,
    ) -> VoidBudgetAdjustmentResult:
        eid = _clean_required_param(entry_id, "entry_id")
        current = self._get_adjustment(target_kind, target_id, scope_key)
        rev = revision if revision is not None else current.revision
        if rev <= 0:
            rev = current.revision
        adj = current.adjustment
        entries = list(adj.entries) if adj is not None else []
        remaining = [e for e in entries if e.id != eid]
        if len(remaining) == len(entries):
            raise AiplexError(
                f"adjustment entry {eid!r} not found",
                code="NOT_FOUND",
                status_code=404,
            )
        if not remaining:
            self._delete_adjustment(target_kind, target_id, current.id, rev)
            return VoidBudgetAdjustmentResult(deleted=True, record=None)
        updated_adj = BudgetAdjustment(
            id=adj.id if adj else current.id,
            target_kind=adj.target_kind if adj else target_kind,
            target_id=adj.target_id if adj else target_id,
            scope_key=adj.scope_key if adj else scope_key,
            principal_id=adj.principal_id if adj else None,
            entries=remaining,
            raw=dict(adj.raw) if adj else {},
        )
        saved = self._put_adjustment(target_kind, target_id, updated_adj, rev)
        return VoidBudgetAdjustmentResult(deleted=False, record=saved)

    def list_budget_adjustments(
        self, budget_id: str, scope_key: str | None = None
    ) -> list[BudgetAdjustmentRecord]:
        """List adjustments for a budget, optionally filtered by ``scope_key``."""
        return self._list_adjustments("budget", budget_id, scope_key)

    def list_budget_adjustments_page(
        self, budget_id: str, limit: int = 100, cursor: str | None = None
    ) -> ResourcePage[BudgetAdjustmentRecord]:
        """Read one prefix-paginated adjustment page for a budget."""
        return self._list_adjustments_page("budget", budget_id, limit, cursor)

    def get_budget_adjustment(self, budget_id: str, scope_key: str) -> BudgetAdjustmentRecord:
        """Fetch one budget adjustment record by ``scope_key``."""
        return self._get_adjustment("budget", budget_id, scope_key)

    def put_budget_adjustment(
        self,
        budget_id: str,
        adjustment: BudgetAdjustment | dict[str, Any],
        revision: int = 0,
    ) -> BudgetAdjustmentRecord:
        """Create or replace a budget adjustment using ``If-Match``."""
        return self._put_adjustment("budget", budget_id, adjustment, revision)

    def delete_budget_adjustment(self, budget_id: str, adj_id: str, revision: int) -> None:
        """Delete a budget adjustment at a positive revision."""
        self._delete_adjustment("budget", budget_id, adj_id, revision)

    def create_budget_top_up(
        self,
        budget_id: str,
        request: BudgetTopUpRequest | dict[str, Any],
        revision: int | None = None,
    ) -> BudgetAdjustmentRecord:
        """Grant a top-up adjustment on a budget."""
        return self._create_top_up("budget", budget_id, request, revision)

    def void_budget_adjustment_entry(
        self,
        budget_id: str,
        scope_key: str,
        entry_id: str,
        revision: int | None = None,
    ) -> VoidBudgetAdjustmentResult:
        """Void a single adjustment entry on a budget, deleting the adjustment if empty."""
        return self._void_adjustment_entry("budget", budget_id, scope_key, entry_id, revision)

    def list_override_group_adjustments(
        self, group: str, scope_key: str | None = None
    ) -> list[BudgetAdjustmentRecord]:
        """List adjustments for a budget override group."""
        return self._list_adjustments("override_group", group, scope_key)

    def list_override_group_adjustments_page(
        self, group: str, limit: int = 100, cursor: str | None = None
    ) -> ResourcePage[BudgetAdjustmentRecord]:
        """Read one prefix-paginated adjustment page for a budget override group."""
        return self._list_adjustments_page("override_group", group, limit, cursor)

    def get_override_group_adjustment(self, group: str, scope_key: str) -> BudgetAdjustmentRecord:
        """Fetch one override-group adjustment record by ``scope_key``."""
        return self._get_adjustment("override_group", group, scope_key)

    def put_override_group_adjustment(
        self,
        group: str,
        adjustment: BudgetAdjustment | dict[str, Any],
        revision: int = 0,
    ) -> BudgetAdjustmentRecord:
        """Create or replace an override-group adjustment using ``If-Match``."""
        return self._put_adjustment("override_group", group, adjustment, revision)

    def delete_override_group_adjustment(self, group: str, adj_id: str, revision: int) -> None:
        """Delete an override-group adjustment at a positive revision."""
        self._delete_adjustment("override_group", group, adj_id, revision)

    def create_override_group_top_up(
        self,
        group: str,
        request: BudgetTopUpRequest | dict[str, Any],
        revision: int | None = None,
    ) -> BudgetAdjustmentRecord:
        """Grant a top-up adjustment on an override group."""
        return self._create_top_up("override_group", group, request, revision)

    def void_override_group_adjustment_entry(
        self,
        group: str,
        scope_key: str,
        entry_id: str,
        revision: int | None = None,
    ) -> VoidBudgetAdjustmentResult:
        """Void a single adjustment entry on an override group."""
        return self._void_adjustment_entry("override_group", group, scope_key, entry_id, revision)

    def bulk_override_group_adjustments(self, group: str, request: dict[str, Any]) -> dict[str, Any]:
        """Apply up to 25,000 adjustments on an override group in bounded chunks (admin only)."""
        base = _budget_adjustment_base_path("override_group", group)
        data = self._request("POST", f"{base}/adjustments:bulk", json_body=dict(request))
        return _expect_dict(data, "bulk_budget_adjustments_receipt")

    def list_licensed_roster(
        self,
        *,
        roster_id: str | None = None,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> dict[str, Any]:
        """List seats in an imported licensed roster using prefix-scoped pagination (admin only)."""
        params: dict[str, str] = {}
        cleaned_roster = _clean_optional_param(roster_id, "roster_id")
        if cleaned_roster is not None:
            params["roster_id"] = cleaned_roster
        if limit is not None:
            if isinstance(limit, bool) or not isinstance(limit, int) or limit < 1 or limit > 1000:
                raise ValueError("limit must be between 1 and 1000")
            params["limit"] = str(limit)
        cleaned_cursor = _clean_optional_param(cursor, "cursor")
        if cleaned_cursor is not None:
            params["cursor"] = cleaned_cursor
        return _expect_dict(self._request("GET", "/api/v1/usage/licensed-roster", params=params), "licensed_roster_list")

    def sync_licensed_roster(self, request: dict[str, Any]) -> dict[str, Any]:
        """Import or reconcile up to 25,000 seats in a licensed roster (admin only)."""
        return _expect_dict(
            self._request("POST", "/api/v1/usage/licensed-roster:sync", json_body=dict(request)),
            "licensed_roster_sync_receipt",
        )

    def delete_licensed_roster(self, roster_id: str) -> dict[str, Any]:
        """Delete every seat in the named licensed roster idempotently (admin only)."""
        quoted = _quote_segment(roster_id, "roster_id")
        return _expect_dict(
            self._request("DELETE", f"/api/v1/usage/licensed-roster/{quoted}"),
            "licensed_roster_delete_receipt",
        )

    # ---- Price Catalog & Usage Backfill ----

    def search_price_catalog(
        self,
        *,
        q: str | None = None,
        provider: str | None = None,
        source: str | None = None,
        limit: int | None = None,
    ) -> PriceCatalogSearchResponse:
        """Search the deployment's pinned reference model-price catalog."""
        if limit is not None:
            _validate_usage_limit(limit)
        params: dict[str, str] = {}
        for k, v in (("q", q), ("provider", provider), ("source", source)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        if limit is not None:
            params["limit"] = str(limit)
        return PriceCatalogSearchResponse.from_wire(
            self._request("GET", "/api/v1/usage/price-catalog", params=params)
        )

    def get_price_catalog_entry(self, provider: str, model: str, source: str = "") -> PriceCatalogEntry:
        """Resolve one exact ``provider``/``model`` entry from the price catalog."""
        prov = _clean_required_param(provider, "provider")
        mod = _clean_required_param(model, "model")
        resp = self.search_price_catalog(q=mod, provider=prov, source=source or None, limit=100)
        for entry in resp.entries:
            if entry.provider == prov and entry.model == mod:
                return entry
        raise AiplexError(
            f"price catalog entry not found: {prov}/{mod}",
            code="NOT_FOUND",
            status_code=404,
        )

    def import_price_catalog(
        self, request: PriceCatalogImportRequest | dict[str, Any]
    ) -> PriceCatalogImportResponse:
        """Import or dry-run importing price catalog entries into model-price resources."""
        body = _to_wire_payload(request, "request")
        ids = body.get("ids")
        if not isinstance(ids, list) or len(ids) == 0:
            raise ValueError("at least one catalog id is required")
        return PriceCatalogImportResponse.from_wire(
            self._request("POST", "/api/v1/usage/price-catalog/import", json_body=body)
        )

    def backfill_usage_costs(
        self, request: UsageBackfillRequest | dict[str, Any] | None = None
    ) -> UsageBackfillResult:
        """Back-estimate unknown usage record costs where final counters now match a price."""
        body = _to_wire_payload(request, "request") if request is not None else {}
        return UsageBackfillResult.from_wire(
            self._request("POST", "/api/v1/usage/backfill", json_body=body)
        )

    # ---- Sandbox allocations ----

    def get_sandbox_policy(self) -> SandboxPolicy:
        """Get the current tenant's capacity limits and revision."""
        return SandboxPolicy.from_wire(self._request("GET", "/api/v1/sandboxes/policy"))

    def put_sandbox_policy(
        self, policy: SandboxPolicy | dict[str, Any], revision: int
    ) -> SandboxPolicy:
        """Create at revision zero or replace one exact revision."""
        body = _sandbox_policy_body(policy, revision)
        return SandboxPolicy.from_wire(self._request(
            "PUT", "/api/v1/sandboxes/policy", json_body=body, headers={"If-Match": str(revision)}
        ))

    def list_sandbox_leases(self) -> list[SandboxLease]:
        """List outstanding reservations, including uncertain runtime outcomes."""
        return _sandbox_leases(self._request("GET", "/api/v1/sandboxes/leases"))

    def get_sandbox_lease(self, id: str) -> SandboxLease:
        """Inspect one reservation and any final usage evidence."""
        quoted = _quote_segment(id, "id")
        return SandboxLease.from_wire(self._request("GET", f"/api/v1/sandboxes/leases/{quoted}"))

    def admit_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Check the request without reserving capacity."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(self._request("POST", "/api/v1/sandboxes/admit", json_body=body))

    def reserve_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Hold capacity using a stable attempt ID for retries."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(self._request("POST", "/api/v1/sandboxes/reserve", json_body=body))

    def activate_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Bind a runtime ID to a reservation."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(self._request("POST", "/api/v1/sandboxes/activate", json_body=body))

    def renew_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Extend the lease within its lifetime limit."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(self._request("POST", "/api/v1/sandboxes/renew", json_body=body))

    def cancel_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Request cancellation of this lease generation."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(self._request("POST", "/api/v1/sandboxes/cancel", json_body=body))

    def settle_sandbox(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Report runtime evidence. An unknown outcome keeps the reservation."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(self._request("POST", "/api/v1/sandboxes/settle", json_body=body))

    def reconcile_sandbox_lease(self, request: SandboxRequest | dict[str, Any]) -> SandboxLease:
        """Resolve uncertain termination with an administrator receipt."""
        body = _to_wire_payload(request, "request")
        return SandboxLease.from_wire(self._request("POST", "/api/v1/sandboxes/reconcile", json_body=body))

    # ---- Egress ----

    def evaluate_egress(
        self, request: EgressEvaluateRequest | dict[str, Any]
    ) -> EgressEvaluateResponse:
        """Evaluate an outbound LLM egress call before dispatch."""
        body = _to_wire_payload(request, "request")
        return EgressEvaluateResponse.from_wire(
            self._request("POST", "/api/v1/egress/evaluate", json_body=body)
        )

    def settle_egress(
        self, request: EgressSettleRequest | dict[str, Any]
    ) -> EgressSettleResponse:
        """Settle an outbound LLM egress call after upstream completion or abort."""
        body = _to_wire_payload(request, "request")
        return EgressSettleResponse.from_wire(
            self._request("POST", "/api/v1/egress/settle", json_body=body)
        )

    # ---- Integrations & Platform ----

    def get_platform_posture(self) -> PlatformPostureReport:
        """Fetch deployment posture, enabled modules, and subsystem probes."""
        return PlatformPostureReport.from_wire(self._request("GET", "/api/v1/platform/posture"))

    def get_readiness(self, *, verbose: bool = False) -> ReadinessReport:
        """Query server readiness (including optional detailed probe report)."""
        params = {"verbose": "true"} if verbose else None
        return ReadinessReport.from_wire(self._request("GET", "/readyz", params=params))

    def get_mdm_catalog(self) -> MDMCatalog:
        """List supported MDM targets, OSes, and managed AI clients."""
        return MDMCatalog.from_wire(self._request("GET", "/api/v1/integrations/mdm/catalog"))

    def render_mdm(self, request: MDMRenderRequest | dict[str, Any]) -> MDMBundle:
        """Render managed-device MDM configuration artifacts."""
        body = _to_wire_payload(request, "request")
        return MDMBundle.from_wire(self._request("POST", "/api/v1/integrations/mdm/render", json_body=body))

    def render_envoy_lite(self, request: EnvoyLiteRequest | dict[str, Any]) -> EnvoyLiteBundle:
        """Render Envoy / Envoy-Gateway deployment artifacts."""
        body = _to_wire_payload(request, "request")
        return EnvoyLiteBundle.from_wire(
            self._request("POST", "/api/v1/integrations/envoylite/render", json_body=body)
        )

    # ---- Identity & OAuth & Federation ----

    def discover_login(self, tenant: str | None = None) -> LoginDiscovery:
        """Discover unauthenticated browser/device login options for a tenant."""
        params: dict[str, str] = {}
        cleaned = _clean_optional_param(tenant, "tenant")
        if cleaned is not None:
            params["tenant"] = cleaned
        return LoginDiscovery.from_wire(self._request("GET", "/.well-known/aiplex-auth", params=params))

    def discover_oidc(self, request: OIDCDiscoveryRequest | dict[str, Any]) -> OIDCDiscoveryResponse:
        """Probe an OIDC issuer and suggest preset + IaC configuration."""
        body = _to_wire_payload(request, "request")
        return OIDCDiscoveryResponse.from_wire(
            self._request("POST", "/api/v1/identity/discover", json_body=body)
        )

    def list_oauth_profiles(self) -> list[OAuthProfileRecord]:
        """List configured IdentityPlex OAuth profiles for the tenant."""
        data = self._request("GET", "/api/v1/identity/oauth-profiles")
        return [OAuthProfileRecord.from_wire(x) for x in _expect_array_or_null(data, "oauth_profiles")]

    def get_oauth_profile(self, id: str) -> OAuthProfileRecord:
        """Fetch one IdentityPlex OAuth profile by ID."""
        quoted = _quote_segment(id, "id")
        return OAuthProfileRecord.from_wire(self._request("GET", f"/api/v1/identity/oauth-profiles/{quoted}"))

    def put_oauth_profile(
        self, profile: OAuthProfile | dict[str, Any], revision: int = 0
    ) -> OAuthProfileRecord:
        """Create (revision 0) or replace an OAuth profile using ``If-Match``."""
        _validate_non_negative_revision(revision)
        body = _to_wire_payload(profile, "profile")
        pid = body.get("id")
        if not isinstance(pid, str):
            raise ValueError("profile.id is required")
        quoted = _quote_segment(pid, "profile.id")
        data = self._request(
            "PUT",
            f"/api/v1/identity/oauth-profiles/{quoted}",
            json_body=body,
            headers={"If-Match": str(revision)},
        )
        return OAuthProfileRecord.from_wire(data)

    def delete_oauth_profile(self, id: str, revision: int) -> None:
        """Delete an OAuth profile at a positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/identity/oauth-profiles/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def start_oauth_authorization(
        self, id: str, redirect_uri: str | None = None
    ) -> OAuthAuthorizationStart:
        """Start an OAuth authorization flow for a profile."""
        quoted = _quote_segment(id, "id")
        body: dict[str, Any] = {}
        cleaned = _clean_optional_param(redirect_uri, "redirect_uri")
        if cleaned is not None:
            body["redirect_uri"] = cleaned
        return OAuthAuthorizationStart.from_wire(
            self._request("POST", f"/api/v1/identity/oauth-profiles/{quoted}/authorize", json_body=body)
        )

    def complete_oauth_authorization(self, id: str, code: str, state: str) -> OAuthSessionStatus:
        """Complete an OAuth authorization callback for a profile."""
        quoted = _quote_segment(id, "id")
        c = _clean_required_param(code, "code")
        st = _clean_required_param(state, "state")
        return OAuthSessionStatus.from_wire(
            self._request(
                "POST",
                f"/api/v1/identity/oauth-profiles/{quoted}/callback",
                json_body={"code": c, "state": st},
            )
        )

    def get_oauth_status(self, id: str) -> OAuthSessionStatus:
        """Return the caller's connected OAuth session status for a profile."""
        quoted = _quote_segment(id, "id")
        return OAuthSessionStatus.from_wire(
            self._request("GET", f"/api/v1/identity/oauth-profiles/{quoted}/status")
        )

    def revoke_oauth_session(self, id: str) -> None:
        """Revoke the caller's OAuth session for a profile."""
        quoted = _quote_segment(id, "id")
        self._request(
            "DELETE",
            f"/api/v1/identity/oauth-profiles/{quoted}/session",
            expect_no_content=True,
        )

    def list_user_identity_presets(self) -> UserIdentityPresetCatalog:
        """List supported workforce/user OIDC provider presets."""
        return UserIdentityPresetCatalog.from_wire(self._request("GET", "/api/v1/identity/user-provider-presets"))

    def verify_user_identity_token(
        self, token: str, provider_id: str | None = None
    ) -> UserVerifyResponse:
        """Verify a sample user JWT against configured user identity providers."""
        tok = _clean_required_param(token, "token")
        body: dict[str, Any] = {"token": tok}
        cleaned_pid = _clean_optional_param(provider_id, "provider_id")
        if cleaned_pid is not None:
            body["provider_id"] = cleaned_pid
        return UserVerifyResponse.from_wire(
            self._request("POST", "/api/v1/identity/user-providers/verify", json_body=body)
        )

    def list_user_identity_providers(self) -> list[UserProviderView]:
        """List configured user identity providers for the tenant."""
        data = self._request("GET", "/api/v1/identity/user-providers")
        return [UserProviderView.from_wire(x) for x in _expect_array_or_null(data, "user_providers")]

    def get_user_identity_provider(self, id: str) -> UserProviderView:
        """Fetch one user identity provider by ID."""
        quoted = _quote_segment(id, "id")
        return UserProviderView.from_wire(self._request("GET", f"/api/v1/identity/user-providers/{quoted}"))

    def put_user_identity_provider(
        self,
        id: str,
        request: UserProviderRequest | dict[str, Any],
        revision: int = 0,
    ) -> UserProviderView:
        """Create (revision 0) or replace a user identity provider."""
        quoted = _quote_segment(id, "id")
        _validate_non_negative_revision(revision)
        body = _to_wire_payload(request, "request")
        data = self._request(
            "PUT",
            f"/api/v1/identity/user-providers/{quoted}",
            json_body=body,
            headers={"If-Match": str(revision)},
        )
        return UserProviderView.from_wire(data)

    def delete_user_identity_provider(self, id: str, revision: int) -> None:
        """Delete a user identity provider at a positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/identity/user-providers/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def plan_user_identity_provider(self, id: str) -> UserIdentityPlan:
        """Render IdP + AIPlex setup instructions for a user identity provider."""
        quoted = _quote_segment(id, "id")
        return UserIdentityPlan.from_wire(
            self._request("POST", f"/api/v1/identity/user-providers/{quoted}/plan")
        )

    def invalidate_user_membership(self, id: str, subject: str) -> InvalidateResponse:
        """Invalidate cached group/membership claims for one user subject."""
        quoted = _quote_segment(id, "id")
        subj = _clean_required_param(subject, "subject")
        return InvalidateResponse.from_wire(
            self._request(
                "POST",
                f"/api/v1/identity/user-providers/{quoted}/membership/invalidate",
                json_body={"subject": subj},
            )
        )

    def list_agent_identity_presets(self) -> AgentIdentityPresetCatalog:
        """List supported workload/agent OIDC identity presets."""
        return AgentIdentityPresetCatalog.from_wire(self._request("GET", "/api/v1/agents/identity-presets"))

    def verify_agent_identity_token(
        self,
        token: str,
        *,
        client_id: str | None = None,
        binding_id: str | None = None,
    ) -> AgentVerifyResponse:
        """Verify a sample agent workload token against configured agent bindings."""
        tok = _clean_required_param(token, "token")
        body: dict[str, Any] = {"token": tok}
        for k, v in (("client_id", client_id), ("binding_id", binding_id)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                body[k] = cleaned
        return AgentVerifyResponse.from_wire(
            self._request("POST", "/api/v1/agents/identities/verify", json_body=body)
        )

    def list_agent_identities(self, client_id: str) -> list[BindingView]:
        """List federated agent identity bindings for an agent client ID."""
        quoted_cid = _quote_segment(client_id, "client_id")
        data = self._request("GET", f"/api/v1/agents/{quoted_cid}/identities")
        return [BindingView.from_wire(x) for x in _expect_array_or_null(data, "agent_identities")]

    def get_agent_identity(self, client_id: str, id: str) -> BindingView:
        """Fetch one federated agent identity binding."""
        quoted_cid = _quote_segment(client_id, "client_id")
        quoted_id = _quote_segment(id, "id")
        return BindingView.from_wire(
            self._request("GET", f"/api/v1/agents/{quoted_cid}/identities/{quoted_id}")
        )

    def put_agent_identity(
        self,
        client_id: str,
        id: str,
        request: AgentBindingRequest | dict[str, Any],
        revision: int = 0,
    ) -> BindingView:
        """Create (revision 0) or replace a federated agent identity binding."""
        quoted_cid = _quote_segment(client_id, "client_id")
        quoted_id = _quote_segment(id, "id")
        _validate_non_negative_revision(revision)
        body = _to_wire_payload(request, "request")
        data = self._request(
            "PUT",
            f"/api/v1/agents/{quoted_cid}/identities/{quoted_id}",
            json_body=body,
            headers={"If-Match": str(revision)},
        )
        return BindingView.from_wire(data)

    def delete_agent_identity(self, client_id: str, id: str, revision: int) -> None:
        """Delete a federated agent identity binding at a positive revision."""
        quoted_cid = _quote_segment(client_id, "client_id")
        quoted_id = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/agents/{quoted_cid}/identities/{quoted_id}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def plan_agent_identity(self, client_id: str, id: str) -> AgentIdentityPlan:
        """Render workload federation setup steps for an agent identity binding."""
        quoted_cid = _quote_segment(client_id, "client_id")
        quoted_id = _quote_segment(id, "id")
        return AgentIdentityPlan.from_wire(
            self._request("POST", f"/api/v1/agents/{quoted_cid}/identities/{quoted_id}/plan")
        )

    # ---- Delegations ----

    def list_delegations(
        self,
        *,
        agent_id: str | None = None,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> DelegationsPage:
        """Return a cursor-paginated page of A2A delegations."""
        _validate_usage_limit(limit)
        params: dict[str, str] = {}
        cleaned_agent = _clean_optional_param(agent_id, "agent_id")
        if cleaned_agent is not None:
            params["agent_id"] = cleaned_agent
        if limit is not None:
            params["limit"] = str(limit)
        cleaned_cursor = _clean_optional_param(cursor, "cursor")
        if cleaned_cursor is not None:
            params["cursor"] = cleaned_cursor
        return DelegationsPage.from_wire(self._request("GET", "/api/v1/a2a/delegations", params=params))

    def get_delegation(self, id: str) -> Delegation:
        """Fetch a single delegation record by ID."""
        quoted = _quote_segment(id, "id")
        return Delegation.from_wire(self._request("GET", f"/api/v1/a2a/delegations/{quoted}"))

    def get_delegation_chain(self, id: str) -> DelegationChain:
        """Fetch the recursive call chain tree rooted at a delegation ID."""
        quoted = _quote_segment(id, "id")
        return DelegationChain.from_wire(self._request("GET", f"/api/v1/a2a/delegations/{quoted}/chain"))

    def record_delegation(self, request: RecordDelegationRequest | dict[str, Any]) -> Delegation:
        """Record a client-reported A2A delegation."""
        body = _to_wire_payload(request, "request")
        return Delegation.from_wire(self._request("POST", "/api/v1/a2a/delegations", json_body=body))

    def update_delegation(
        self, id: str, request: UpdateDelegationRequest | dict[str, Any]
    ) -> Delegation:
        """Update the status/error of an existing delegation."""
        quoted = _quote_segment(id, "id")
        body = _to_wire_payload(request, "request")
        return Delegation.from_wire(self._request("PATCH", f"/api/v1/a2a/delegations/{quoted}", json_body=body))

    # ---- Skills & Shared Skills ----

    def list_skill_servers(self) -> list[SkillServerSummary]:
        """List running SkillsPlex instances."""
        data = self._request("GET", "/api/v1/skills/servers")
        return [SkillServerSummary.from_wire(x) for x in _expect_array_or_null(data, "skill_servers")]

    def list_skill_invocations(
        self,
        *,
        agent_id: str | None = None,
        skill: str | None = None,
        limit: int | None = None,
    ) -> list[SkillInvocation]:
        """List reported skill invocations."""
        _validate_usage_limit(limit)
        params: dict[str, str] = {}
        for k, v in (("agent_id", agent_id), ("skill", skill)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        if limit is not None:
            params["limit"] = str(limit)
        data = self._request("GET", "/api/v1/skills/invocations", params=params)
        return [SkillInvocation.from_wire(x) for x in _expect_array_or_null(data, "skill_invocations")]

    def record_skill_invocation(
        self, request: RecordSkillInvocationRequest | dict[str, Any]
    ) -> SkillInvocation:
        """Record a reported skill invocation (preserves empty status as server ``unknown``)."""
        body = _to_wire_payload(request, "request")
        return SkillInvocation.from_wire(
            self._request("POST", "/api/v1/skills/invocations", json_body=body)
        )

    def list_shared_skills(
        self,
        *,
        access_point: str | None = None,
        owner: str | None = None,
        owner_group: str | None = None,
        created_by_kind: str | None = None,
        visibility: str | None = None,
        min_trust_tier: str | None = None,
        q: str | None = None,
        tags: dict[str, str] | None = None,
        limit: int | None = None,
    ) -> list[SharedSkill]:
        """List shared skills visible on the tenant or through an access point."""
        params = _shared_query(
            owner=owner,
            owner_group=owner_group,
            created_by_kind=created_by_kind,
            visibility=visibility,
            min_trust_tier=min_trust_tier,
            q=q,
            tags=tags,
            limit=limit,
        )
        ap = _clean_optional_param(access_point, "access_point")
        path = f"/ap/{_quote_segment(ap, 'access_point')}/skills" if ap else "/api/v1/skills"
        data = _expect_dict(self._request("GET", path, params=params), "shared_skills")
        return [SharedSkill.from_wire(x) for x in _expect_array_or_null(data.get("skills"), "skills")]

    def create_shared_skill(
        self, input: CreateSharedSkillInput | dict[str, Any], *, access_point: str | None = None
    ) -> SharedSkill:
        """Create a shared skill and its initial version."""
        ap = access_point if access_point is not None else getattr(input, "access_point", None)
        cleaned_ap = _clean_optional_param(ap, "access_point")
        path = f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/skills" if cleaned_ap else "/api/v1/skills"
        body = _to_wire_payload(input, "input")
        return SharedSkill.from_wire(self._request("POST", path, json_body=body))

    def get_shared_skill(self, id: str, access_point: str | None = None) -> SharedSkill:
        """Fetch metadata, versions, and trust summary for one shared skill."""
        quoted = _quote_segment(id, "id")
        cleaned_ap = _clean_optional_param(access_point, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/skills/{quoted}"
            if cleaned_ap
            else f"/api/v1/skills/{quoted}"
        )
        return SharedSkill.from_wire(self._request("GET", path))

    def publish_shared_skill_version(
        self,
        id: str,
        input: PublishSharedSkillVersionInput | dict[str, Any],
        *,
        access_point: str | None = None,
        revision: int | None = None,
    ) -> SharedSkillPublishResult:
        """Publish a new immutable version of a shared skill."""
        quoted = _quote_segment(id, "id")
        ap = access_point if access_point is not None else getattr(input, "access_point", None)
        cleaned_ap = _clean_optional_param(ap, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/skills/{quoted}/versions"
            if cleaned_ap
            else f"/api/v1/skills/{quoted}/versions"
        )
        rev = revision if revision is not None else getattr(input, "expected_revision", None)
        headers: dict[str, str] | None = None
        if rev is not None and rev > 0:
            _validate_positive_revision(rev)
            headers = {"If-Match": str(rev)}
        body = _to_wire_payload(input, "input")
        return SharedSkillPublishResult.from_wire(self._request("POST", path, json_body=body, headers=headers))

    def get_shared_skill_bundle(
        self,
        id: str,
        *,
        access_point: str | None = None,
        version: str | None = None,
        digest: str | None = None,
    ) -> SharedSkillBundle:
        """Fetch a digest-verified shared skill bundle."""
        quoted = _quote_segment(id, "id")
        cleaned_ap = _clean_optional_param(access_point, "access_point")
        cleaned_ver = _clean_optional_param(version, "version")
        cleaned_dig = _clean_optional_param(digest, "digest")
        params: dict[str, str] = {}
        if cleaned_dig is not None:
            params["digest"] = cleaned_dig
        if cleaned_ap is not None:
            if cleaned_ver is not None:
                params["version"] = cleaned_ver
            path = f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/skills/{quoted}/bundle"
        else:
            ver = cleaned_ver or "latest"
            path = f"/api/v1/skills/{quoted}/versions/{_quote_segment(ver, 'version')}"
        return SharedSkillBundle.from_wire(self._request("GET", path, params=params, timeout=None))

    def update_shared_skill_shares(
        self,
        id: str,
        input: UpdateSharesInput | dict[str, Any],
        *,
        access_point: str | None = None,
        revision: int | None = None,
    ) -> SharedSkill:
        """Update visibility, grants, and optional owner on a shared skill."""
        quoted = _quote_segment(id, "id")
        ap = access_point if access_point is not None else getattr(input, "access_point", None)
        cleaned_ap = _clean_optional_param(ap, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/skills/{quoted}/shares"
            if cleaned_ap
            else f"/api/v1/skills/{quoted}/shares"
        )
        rev = revision if revision is not None else getattr(input, "expected_revision", None)
        headers: dict[str, str] | None = None
        if rev is not None and rev > 0:
            _validate_positive_revision(rev)
            headers = {"If-Match": str(rev)}
        body = _to_wire_payload(input, "input")
        return SharedSkill.from_wire(self._request("PUT", path, json_body=body, headers=headers))

    def fork_shared_skill(
        self,
        source_id: str,
        input: ForkResourceInput | dict[str, Any],
        *,
        access_point: str | None = None,
    ) -> SharedSkill:
        """Fork an authorized shared skill into the caller's ownership."""
        quoted = _quote_segment(source_id, "source_id")
        ap = access_point if access_point is not None else getattr(input, "access_point", None)
        cleaned_ap = _clean_optional_param(ap, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/skills/{quoted}/fork"
            if cleaned_ap
            else f"/api/v1/skills/{quoted}/fork"
        )
        body = _to_wire_payload(input, "input")
        return SharedSkill.from_wire(self._request("POST", path, json_body=body))

    def get_shared_skill_trust(
        self,
        id: str,
        *,
        access_point: str | None = None,
        version: str | None = None,
        digest: str | None = None,
    ) -> TrustSummary:
        """Return earned trust metrics for a shared skill version/digest."""
        quoted = _quote_segment(id, "id")
        cleaned_ap = _clean_optional_param(access_point, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/skills/{quoted}/trust"
            if cleaned_ap
            else f"/api/v1/skills/{quoted}/trust"
        )
        params: dict[str, str] = {}
        for k, v in (("version", version), ("digest", digest)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        return TrustSummary.from_wire(self._request("GET", path, params=params))

    def attest_shared_skill(
        self, id: str, input: TrustGovernanceInput | dict[str, Any]
    ) -> TrustAttestationResult:
        """Record an administrator attestation for a shared skill version/digest."""
        quoted = _quote_segment(id, "id")
        body = _to_wire_payload(input, "input")
        return TrustAttestationResult.from_wire(
            self._request("POST", f"/api/v1/skills/{quoted}/attest", json_body=body)
        )

    def revoke_shared_skill_attestation(
        self, id: str, *, version: str | None = None, digest: str | None = None
    ) -> TrustSummary:
        """Revoke an administrator attestation on a shared skill."""
        quoted = _quote_segment(id, "id")
        params: dict[str, str] = {}
        for k, v in (("version", version), ("digest", digest)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        return TrustSummary.from_wire(self._request("DELETE", f"/api/v1/skills/{quoted}/attest", params=params))

    def quarantine_shared_skill(
        self, id: str, input: TrustGovernanceInput | dict[str, Any]
    ) -> TrustQuarantineResult:
        """Place a shared skill version/digest (or all versions) under quarantine."""
        quoted = _quote_segment(id, "id")
        body = _to_wire_payload(input, "input")
        return TrustQuarantineResult.from_wire(
            self._request("POST", f"/api/v1/skills/{quoted}/quarantine", json_body=body)
        )

    def clear_shared_skill_quarantine(
        self, id: str, input: TrustGovernanceInput | dict[str, Any] | None = None
    ) -> TrustQuarantineResult:
        """Clear manual or automatic quarantine on a shared skill."""
        quoted = _quote_segment(id, "id")
        body = _to_wire_payload(input, "input") if input is not None else {}
        params: dict[str, str] = {}
        if body.get("all_versions"):
            params["all_versions"] = "true"
        for k in ("version", "digest"):
            v = _clean_optional_param(body.get(k), k)
            if v is not None:
                params[k] = v
        return TrustQuarantineResult.from_wire(
            self._request("DELETE", f"/api/v1/skills/{quoted}/quarantine", params=params, json_body=body)
        )

    # ---- Shared Agents & Open A2A Gateway ----

    def list_shared_agents(
        self,
        *,
        access_point: str | None = None,
        owner: str | None = None,
        owner_group: str | None = None,
        created_by_kind: str | None = None,
        visibility: str | None = None,
        min_trust_tier: str | None = None,
        q: str | None = None,
        tags: dict[str, str] | None = None,
        include_unadmitted: bool = False,
        limit: int | None = None,
    ) -> list[SharedAgent]:
        """List shared agents visible to the caller (via ``/ap/{ap}/agents`` when ``access_point`` is set)."""
        cleaned_ap = _clean_optional_param(access_point, "access_point")
        if cleaned_ap is not None:
            return self.list_access_point_agents(
                cleaned_ap,
                owner=owner,
                owner_group=owner_group,
                created_by_kind=created_by_kind,
                visibility=visibility,
                min_trust_tier=min_trust_tier,
                q=q,
                tags=tags,
                include_unadmitted=include_unadmitted,
                limit=limit,
            ).shared_agents
        params = _shared_query(
            owner=owner,
            owner_group=owner_group,
            created_by_kind=created_by_kind,
            visibility=visibility,
            min_trust_tier=min_trust_tier,
            q=q,
            tags=tags,
            include_unadmitted=include_unadmitted,
            limit=limit,
        )
        data = _expect_dict(self._request("GET", "/api/v1/a2a/shared", params=params), "shared_agent_list")
        return [SharedAgent.from_wire(x) for x in _expect_array_or_null(data.get("shared_agents"), "shared_agents")]

    def list_access_point_agents(
        self,
        access_point_id: str,
        *,
        owner: str | None = None,
        owner_group: str | None = None,
        created_by_kind: str | None = None,
        visibility: str | None = None,
        min_trust_tier: str | None = None,
        q: str | None = None,
        tags: dict[str, str] | None = None,
        include_unadmitted: bool = False,
        limit: int | None = None,
    ) -> AccessPointAgentsDiscovery:
        """List native cloud and shared agents exposed on an access point."""
        quoted_ap = _quote_segment(access_point_id, "access_point_id")
        params = _shared_query(
            owner=owner,
            owner_group=owner_group,
            created_by_kind=created_by_kind,
            visibility=visibility,
            min_trust_tier=min_trust_tier,
            q=q,
            tags=tags,
            include_unadmitted=include_unadmitted,
            limit=limit,
        )
        return AccessPointAgentsDiscovery.from_wire(
            self._request("GET", f"/ap/{quoted_ap}/agents", params=params)
        )

    def create_shared_agent(
        self, input: CreateSharedAgentInput | dict[str, Any], *, access_point: str | None = None
    ) -> SharedAgent:
        """Create a shared agent and its initial version."""
        ap = access_point if access_point is not None else getattr(input, "access_point", None)
        cleaned_ap = _clean_optional_param(ap, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/agents/shared"
            if cleaned_ap
            else "/api/v1/a2a/shared"
        )
        body = _to_wire_payload(input, "input")
        return SharedAgent.from_wire(self._request("POST", path, json_body=body))

    def get_shared_agent(self, id: str, access_point: str | None = None) -> SharedAgent:
        """Fetch metadata, version history, spec, and trust summary for one shared agent."""
        quoted = _quote_segment(id, "id")
        cleaned_ap = _clean_optional_param(access_point, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/agents/shared/{quoted}"
            if cleaned_ap
            else f"/api/v1/a2a/shared/{quoted}"
        )
        return SharedAgent.from_wire(self._request("GET", path))

    def publish_shared_agent_version(
        self,
        id: str,
        input: PublishSharedAgentVersionInput | dict[str, Any],
        *,
        access_point: str | None = None,
        revision: int | None = None,
    ) -> SharedAgentPublishResult:
        """Publish a new immutable version of a shared agent."""
        quoted = _quote_segment(id, "id")
        ap = access_point if access_point is not None else getattr(input, "access_point", None)
        cleaned_ap = _clean_optional_param(ap, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/agents/shared/{quoted}/versions"
            if cleaned_ap
            else f"/api/v1/a2a/shared/{quoted}/versions"
        )
        rev = revision if revision is not None else getattr(input, "expected_revision", None)
        headers: dict[str, str] | None = None
        if rev is not None and rev > 0:
            _validate_positive_revision(rev)
            headers = {"If-Match": str(rev)}
        body = _to_wire_payload(input, "input")
        return SharedAgentPublishResult.from_wire(self._request("POST", path, json_body=body, headers=headers))

    def update_shared_agent_shares(
        self,
        id: str,
        input: UpdateSharesInput | dict[str, Any],
        *,
        access_point: str | None = None,
        revision: int | None = None,
    ) -> SharedAgent:
        """Update visibility, grants, and optional owner on a shared agent."""
        quoted = _quote_segment(id, "id")
        ap = access_point if access_point is not None else getattr(input, "access_point", None)
        cleaned_ap = _clean_optional_param(ap, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/agents/shared/{quoted}/shares"
            if cleaned_ap
            else f"/api/v1/a2a/shared/{quoted}/shares"
        )
        rev = revision if revision is not None else getattr(input, "expected_revision", None)
        headers: dict[str, str] | None = None
        if rev is not None and rev > 0:
            _validate_positive_revision(rev)
            headers = {"If-Match": str(rev)}
        body = _to_wire_payload(input, "input")
        return SharedAgent.from_wire(self._request("PUT", path, json_body=body, headers=headers))

    def fork_shared_agent(
        self,
        source_id: str,
        input: ForkResourceInput | dict[str, Any],
        *,
        access_point: str | None = None,
    ) -> SharedAgent:
        """Fork an authorized shared agent into the caller's ownership."""
        quoted = _quote_segment(source_id, "source_id")
        ap = access_point if access_point is not None else getattr(input, "access_point", None)
        cleaned_ap = _clean_optional_param(ap, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/agents/shared/{quoted}/fork"
            if cleaned_ap
            else f"/api/v1/a2a/shared/{quoted}/fork"
        )
        body = _to_wire_payload(input, "input")
        return SharedAgent.from_wire(self._request("POST", path, json_body=body))

    def invoke_shared_agent(
        self,
        id: str,
        request: SharedAgentInvokeInput | dict[str, Any] | None = None,
        *,
        input: str | None = None,
        messages: list[dict[str, Any]] | None = None,
        operation: str | None = None,
        payload: Any = None,
        session_id: str | None = None,
        version: str | None = None,
        digest: str | None = None,
        access_point: str | None = None,
        client_request_id: str | None = None,
        tags: dict[str, str] | None = None,
    ) -> SharedAgentInvokeResult:
        """Invoke a shared agent via control-plane or access-point route with correlation propagation."""
        quoted = _quote_segment(id, "id")
        if request is not None:
            body = _to_wire_payload(request, "request")
            ap = access_point if access_point is not None else getattr(request, "access_point", None)
            crid = client_request_id if client_request_id is not None else getattr(request, "client_request_id", None)
            merged_tags = tags if tags is not None else getattr(request, "tags", None)
            ver = version if version is not None else body.get("version")
            dig = digest if digest is not None else body.get("digest")
        else:
            req = SharedAgentInvokeInput(
                input=input,
                messages=list(messages or []),
                operation=operation,
                payload=payload,
                session_id=session_id,
                version=version,
                digest=digest,
                access_point=access_point,
                client_request_id=client_request_id,
                tags=tags,
            )
            body = req.to_wire()
            ap = access_point
            crid = client_request_id
            merged_tags = tags
            ver = version
            dig = digest

        headers, sent_req_id = _execution_headers(crid, merged_tags)
        params: dict[str, str] = {}
        cleaned_ver = _clean_optional_param(ver, "version")
        cleaned_dig = _clean_optional_param(dig, "digest")
        if cleaned_ver is not None:
            params["version"] = cleaned_ver
        if cleaned_dig is not None:
            params["digest"] = cleaned_dig
        cleaned_ap = _clean_optional_param(ap, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/agents/{quoted}/invoke"
            if cleaned_ap
            else f"/api/v1/a2a/shared/{quoted}/invoke"
        )
        data, resp_headers = self._request_with_headers(
            "POST",
            path,
            params=params,
            json_body=body,
            headers=headers,
            timeout=None,
        )
        res = SharedAgentInvokeResult.from_wire(data)
        if res.request_id is None:
            req_id = _response_request_id(resp_headers, sent_req_id)
            if req_id is not None:
                res = replace(res, request_id=req_id)
        return res

    def get_shared_agent_trust(
        self,
        id: str,
        *,
        access_point: str | None = None,
        version: str | None = None,
        digest: str | None = None,
    ) -> TrustSummary:
        """Return earned trust metrics for a shared agent version/digest."""
        quoted = _quote_segment(id, "id")
        cleaned_ap = _clean_optional_param(access_point, "access_point")
        path = (
            f"/ap/{_quote_segment(cleaned_ap, 'access_point')}/agents/shared/{quoted}/trust"
            if cleaned_ap
            else f"/api/v1/a2a/shared/{quoted}/trust"
        )
        params: dict[str, str] = {}
        for k, v in (("version", version), ("digest", digest)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        return TrustSummary.from_wire(self._request("GET", path, params=params))

    def attest_shared_agent(
        self, id: str, input: TrustGovernanceInput | dict[str, Any]
    ) -> TrustAttestationResult:
        """Record an administrator attestation for a shared agent version/digest."""
        quoted = _quote_segment(id, "id")
        body = _to_wire_payload(input, "input")
        return TrustAttestationResult.from_wire(
            self._request("POST", f"/api/v1/a2a/shared/{quoted}/attest", json_body=body)
        )

    def revoke_shared_agent_attestation(
        self, id: str, *, version: str | None = None, digest: str | None = None
    ) -> TrustSummary:
        """Revoke an administrator attestation on a shared agent."""
        quoted = _quote_segment(id, "id")
        params: dict[str, str] = {}
        for k, v in (("version", version), ("digest", digest)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        return TrustSummary.from_wire(
            self._request("DELETE", f"/api/v1/a2a/shared/{quoted}/attest", params=params)
        )

    def quarantine_shared_agent(
        self, id: str, input: TrustGovernanceInput | dict[str, Any]
    ) -> TrustQuarantineResult:
        """Place a shared agent version/digest (or all versions) under quarantine."""
        quoted = _quote_segment(id, "id")
        body = _to_wire_payload(input, "input")
        return TrustQuarantineResult.from_wire(
            self._request("POST", f"/api/v1/a2a/shared/{quoted}/quarantine", json_body=body)
        )

    def clear_shared_agent_quarantine(
        self, id: str, input: TrustGovernanceInput | dict[str, Any] | None = None
    ) -> TrustQuarantineResult:
        """Clear manual or automatic quarantine on a shared agent."""
        quoted = _quote_segment(id, "id")
        body = _to_wire_payload(input, "input") if input is not None else {}
        params: dict[str, str] = {}
        if body.get("all_versions"):
            params["all_versions"] = "true"
        for k in ("version", "digest"):
            v = _clean_optional_param(body.get(k), k)
            if v is not None:
                params[k] = v
        return TrustQuarantineResult.from_wire(
            self._request("DELETE", f"/api/v1/a2a/shared/{quoted}/quarantine", params=params, json_body=body)
        )

    def update_agent_connection_shares(
        self,
        connection_id: str,
        input: UpdateSharesInput | dict[str, Any],
        *,
        revision: int | None = None,
    ) -> AgentConnectionSharesResult:
        """Configure sharing policy on a saved agent connection."""
        quoted = _quote_segment(connection_id, "connection_id")
        rev = revision if revision is not None else getattr(input, "expected_revision", None)
        headers: dict[str, str] | None = None
        if rev is not None and rev > 0:
            _validate_positive_revision(rev)
            headers = {"If-Match": str(rev)}
        body = _to_wire_payload(input, "input")
        return AgentConnectionSharesResult.from_wire(
            self._request("PUT", f"/api/v1/a2a/connections/{quoted}/shares", json_body=body, headers=headers)
        )

    def quarantine_agent_connection(self, connection_id: str, reason: str = "") -> TrustQuarantineResult:
        """Refuse all calls of a saved agent connection, also after a change of its settings."""
        quoted = _quote_segment(connection_id, "connection_id")
        return TrustQuarantineResult.from_wire(
            self._request("POST", f"/api/v1/a2a/connections/{quoted}/quarantine", json_body={"reason": reason})
        )

    def clear_agent_connection_quarantine(self, connection_id: str, reason: str = "") -> TrustQuarantineResult:
        """End the quarantine of a saved agent connection, whether an operator or feedback caused it."""
        quoted = _quote_segment(connection_id, "connection_id")
        return TrustQuarantineResult.from_wire(
            self._request("DELETE", f"/api/v1/a2a/connections/{quoted}/quarantine", json_body={"reason": reason})
        )

    def get_agent_connection_trust(self, connection_id: str) -> TrustSummary:
        """Fetch earned trust metrics for a saved agent connection."""
        quoted = _quote_segment(connection_id, "connection_id")
        return TrustSummary.from_wire(self._request("GET", f"/api/v1/a2a/connections/{quoted}/trust"))

    # ---- Open A2A Gateway ----

    def get_access_point_agent_card(self, apid: str) -> GatewayAgentCard:
        """Fetch the Open A2A gateway Agent Card for an access point."""
        quoted = _quote_segment(apid, "apid")
        return GatewayAgentCard.from_wire(self._request("GET", f"/ap/{quoted}/.well-known/agent.json"))

    def call_a2a_gateway(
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
        """Send one unary JSON-RPC 2.0 request to ``POST /ap/{apid}/a2a/{agent}``."""
        quoted_ap = _quote_segment(apid, "apid")
        quoted_agent = _quote_segment(agent, "agent")
        rpc_method = _clean_required_param(method, "method")
        headers, sent_req_id = _execution_headers(client_request_id, tags)
        body: dict[str, Any] = {
            "jsonrpc": "2.0",
            "id": 1 if rpc_id is None else _serialize_wire_value(rpc_id),
            "method": rpc_method,
        }
        if params is not None:
            body["params"] = _serialize_wire_value(params)
        data, resp_headers = self._request_with_headers(
            "POST",
            f"/ap/{quoted_ap}/a2a/{quoted_agent}",
            json_body=body,
            headers=headers,
            timeout=None,
        )
        return A2AGatewayRPCResponse.from_wire(
            data, request_id=_response_request_id(resp_headers, sent_req_id)
        )

    def send_a2a_task(
        self,
        apid: str,
        agent: str,
        rpc_id: Any = 1,
        params: dict[str, Any] | None = None,
        *,
        client_request_id: str | None = None,
        tags: dict[str, str] | None = None,
    ) -> A2AGatewayRPCResponse:
        """Invoke ``tasks/send`` through ``POST /ap/{apid}/a2a/{agent}``."""
        return self.call_a2a_gateway(
            apid,
            agent,
            method="tasks/send",
            rpc_id=rpc_id,
            params=params,
            client_request_id=client_request_id,
            tags=tags,
        )

    def get_a2a_task(
        self,
        apid: str,
        agent: str,
        rpc_id: Any = 1,
        params: dict[str, Any] | None = None,
        *,
        client_request_id: str | None = None,
        tags: dict[str, str] | None = None,
    ) -> A2AGatewayRPCResponse:
        """Invoke ``tasks/get`` through ``POST /ap/{apid}/a2a/{agent}``."""
        return self.call_a2a_gateway(
            apid,
            agent,
            method="tasks/get",
            rpc_id=rpc_id,
            params=params,
            client_request_id=client_request_id,
            tags=tags,
        )

    def cancel_a2a_task(
        self,
        apid: str,
        agent: str,
        rpc_id: Any = 1,
        params: dict[str, Any] | None = None,
        *,
        client_request_id: str | None = None,
        tags: dict[str, str] | None = None,
    ) -> A2AGatewayRPCResponse:
        """Invoke ``tasks/cancel`` through ``POST /ap/{apid}/a2a/{agent}``."""
        return self.call_a2a_gateway(
            apid,
            agent,
            method="tasks/cancel",
            rpc_id=rpc_id,
            params=params,
            client_request_id=client_request_id,
            tags=tags,
        )

    def stream_a2a_task(
        self,
        apid: str,
        agent: str,
        rpc_id: Any = 1,
        params: dict[str, Any] | None = None,
        *,
        client_request_id: str | None = None,
        tags: dict[str, str] | None = None,
    ) -> Iterator[dict[str, Any] | str]:
        """Invoke ``tasks/sendSubscribe`` over SSE and yield parsed JSON ``data:`` payloads or lines."""
        quoted_ap = _quote_segment(apid, "apid")
        quoted_agent = _quote_segment(agent, "agent")
        headers, _ = _execution_headers(client_request_id, tags)
        headers["Accept"] = "text/event-stream"
        body: dict[str, Any] = {
            "jsonrpc": "2.0",
            "id": 1 if rpc_id is None else _serialize_wire_value(rpc_id),
            "method": "tasks/sendSubscribe",
        }
        if params is not None:
            body["params"] = _serialize_wire_value(params)
        with self._open_stream(
            "POST",
            f"/ap/{quoted_ap}/a2a/{quoted_agent}",
            json_body=body,
            headers=headers,
            timeout=None,
        ) as resp:
            for line in resp.iter_lines():
                stripped = line.strip()
                if not stripped or stripped.startswith(":"):
                    continue
                if stripped.startswith("data:"):
                    payload_text = stripped[5:].strip()
                    if not payload_text or payload_text == "[DONE]":
                        continue
                    try:
                        yield _decode_json_strict(payload_text.encode("utf-8"))
                    except Exception:
                        yield payload_text

    # ---- MCP Tool Authorization, Invocation & Rules ----

    def list_tool_auth_types(self) -> ToolAuthCatalog:
        """Return supported MCP tool-connection auth types and tools-policy schema."""
        return ToolAuthCatalog.from_wire(self._request("GET", "/api/v1/mcp/auth-types"))

    def register_tool_connection(self, id: str) -> ToolConnection:
        """Trigger dynamic OAuth client registration on a tool connection."""
        quoted = _quote_segment(id, "id")
        return ToolConnection.from_wire(self._request("POST", f"/api/v1/mcp/connections/{quoted}/registration"))

    def update_tool_connection(
        self,
        id: str,
        change: ToolConnectionChange | Callable[[ToolConnection], ToolConnectionChange],
    ) -> ToolConnection:
        """Read-modify-write a tool connection with optimistic revision locking (``If-Match``)."""
        current = self.get_tool_connection(id)
        resolved_change = change(current) if callable(change) else change
        if not isinstance(resolved_change, ToolConnectionChange):
            raise ValueError("change must be a ToolConnectionChange or callable")
        current_spec = current.spec.to_wire() if current.spec is not None else dict(current.raw.get("spec") or {})
        updated_spec = _apply_tool_connection_change(current_spec, resolved_change)
        updated_spec["id"] = id
        quoted = _quote_segment(id, "id")
        data = self._request(
            "PUT",
            f"/api/v1/mcp/connections/{quoted}",
            json_body=updated_spec,
            headers={"If-Match": str(current.revision)},
        )
        return ToolConnection.from_wire(data)

    def start_tool_authorization(
        self, id: str, redirect_uri: str | None = None
    ) -> ToolAuthorizationChallenge:
        """Begin user delegated OAuth authorization for an MCP tool connection."""
        quoted = _quote_segment(id, "id")
        body: dict[str, Any] = {}
        cleaned = _clean_optional_param(redirect_uri, "redirect_uri")
        if cleaned is not None:
            body["redirect_uri"] = cleaned
        return ToolAuthorizationChallenge.from_wire(
            self._request("POST", f"/api/v1/mcp/connections/{quoted}/authorization", json_body=body)
        )

    def complete_tool_authorization(
        self, id: str, response: ToolAuthorizationResponse | dict[str, Any]
    ) -> ToolAuthorizationSessionInfo:
        """Complete user delegated OAuth authorization for an MCP tool connection."""
        quoted = _quote_segment(id, "id")
        body = _to_wire_payload(response, "response")
        return ToolAuthorizationSessionInfo.from_wire(
            self._request("POST", f"/api/v1/mcp/connections/{quoted}/authorization/complete", json_body=body)
        )

    def get_tool_authorization(self, id: str) -> ToolAuthorizationSessionInfo:
        """Read current user delegated OAuth session info for an MCP tool connection."""
        quoted = _quote_segment(id, "id")
        return ToolAuthorizationSessionInfo.from_wire(
            self._request("GET", f"/api/v1/mcp/connections/{quoted}/authorization")
        )

    def revoke_tool_authorization(self, id: str) -> None:
        """Revoke the caller's delegated OAuth session for an MCP tool connection."""
        quoted = _quote_segment(id, "id")
        self._request(
            "DELETE",
            f"/api/v1/mcp/connections/{quoted}/authorization",
            expect_no_content=True,
        )

    def list_connection_tools(
        self,
        id: str,
        *,
        client_request_id: str | None = None,
        tags: dict[str, str] | None = None,
        meta: dict[str, Any] | None = None,
    ) -> list[ConnectionTool]:
        """List tools advertised by a connection's MCP server via ``tools/list``."""
        quoted = _quote_segment(id, "id")
        headers, _ = _execution_headers(client_request_id, tags)
        tools: list[ConnectionTool] = []
        cursor: str | None = None
        seen_cursors: set[str] = set()
        page_num = 1
        while True:
            params: dict[str, Any] = {}
            if cursor is not None:
                params["cursor"] = cursor
            if meta:
                params["_meta"] = _serialize_wire_value(meta)
            req_body = {"jsonrpc": "2.0", "id": page_num, "method": "tools/list", "params": params}
            data = _expect_dict(
                self._request(
                    "POST",
                    f"/api/v1/mcp/connections/{quoted}/invoke",
                    json_body=req_body,
                    headers=headers,
                    timeout=None,
                ),
                "tools_list_response",
            )
            if isinstance(data.get("error"), dict):
                err_obj = data["error"]
                raise AiplexError(
                    str(err_obj.get("message") or "tools/list failed"),
                    code=str(err_obj.get("code") or "rpc_error"),
                    status_code=None,
                    details=err_obj.get("data") if isinstance(err_obj.get("data"), dict) else None,
                )
            result = _expect_dict(data.get("result") if "result" in data else data, "tools_list_result")
            for raw_tool in _expect_array_or_null(result.get("tools"), "tools"):
                tools.append(ConnectionTool.from_wire(raw_tool))
            next_cursor = result.get("nextCursor")
            if not isinstance(next_cursor, str) or next_cursor == "":
                break
            if next_cursor in seen_cursors:
                raise AiplexError(
                    "server returned a previously visited cursor",
                    code="pagination_stalled",
                    status_code=None,
                )
            seen_cursors.add(next_cursor)
            cursor = next_cursor
            page_num += 1
        return tools

    def call_connection_tool(
        self,
        id: str,
        tool: str,
        arguments: dict[str, Any] | None = None,
        *,
        client_request_id: str | None = None,
        tags: dict[str, str] | None = None,
        meta: dict[str, Any] | None = None,
    ) -> ToolCallResult:
        """Invoke a single MCP tool on a connection through the gateway."""
        quoted = _quote_segment(id, "id")
        tool_name = _clean_required_param(tool, "tool")
        headers, sent_req_id = _execution_headers(client_request_id, tags)
        if arguments is not None and not isinstance(arguments, dict):
            raise ValueError("arguments must be a dict or None")
        params: dict[str, Any] = {
            "name": tool_name,
            "arguments": _serialize_wire_value(arguments) if arguments is not None else {},
        }
        if meta:
            params["_meta"] = _serialize_wire_value(meta)
        req_body = {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params}
        data, resp_headers = self._request_with_headers(
            "POST",
            f"/api/v1/mcp/connections/{quoted}/invoke",
            json_body=req_body,
            headers=headers,
            timeout=None,
        )
        req_id = _response_request_id(resp_headers, sent_req_id)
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

    def test_tool_rules(
        self, id: str, request: ToolRulesTestRequest | dict[str, Any]
    ) -> ToolRulesTestResult:
        """Dry-run connection/access-point tool rules against synthetic arguments and annotations."""
        quoted = _quote_segment(id, "id")
        body = _to_wire_payload(request, "request")
        return ToolRulesTestResult.from_wire(
            self._request("POST", f"/api/v1/mcp/connections/{quoted}/rules/test", json_body=body)
        )

    # ---- Fleet Management ----

    def list_fleet_rings(self) -> list[FleetRingRecord]:
        """List all fleet deployment rings."""
        data = self._request("GET", "/api/v1/fleet/rings")
        return [FleetRingRecord.from_wire(x) for x in _expect_array_or_null(data, "fleet_rings")]

    def list_fleet_rings_page(
        self, limit: int = 100, cursor: str | None = None
    ) -> FleetRingPage:
        """Read one cursor-paginated page of fleet rings."""
        _validate_usage_limit(limit)
        params: dict[str, str] = {"limit": str(limit)}
        cleaned_cursor = _clean_optional_param(cursor, "cursor")
        if cleaned_cursor is not None:
            params["cursor"] = cleaned_cursor
        return FleetRingPage.from_wire(self._request("GET", "/api/v1/fleet/rings", params=params))

    def get_fleet_ring(self, id: str) -> FleetRingRecord:
        """Fetch one fleet ring by ID."""
        quoted = _quote_segment(id, "id")
        return FleetRingRecord.from_wire(self._request("GET", f"/api/v1/fleet/rings/{quoted}"))

    def put_fleet_ring(self, spec: FleetRing | dict[str, Any], revision: int = 0) -> FleetRingRecord:
        """Create (revision 0) or replace a fleet ring."""
        _validate_non_negative_revision(revision)
        body = _to_wire_payload(spec, "spec")
        rid = body.get("id")
        if not isinstance(rid, str):
            raise ValueError("spec.id is required")
        quoted = _quote_segment(rid, "spec.id")
        data = self._request(
            "PUT",
            f"/api/v1/fleet/rings/{quoted}",
            json_body=body,
            headers={"If-Match": str(revision)},
        )
        return FleetRingRecord.from_wire(data)

    def delete_fleet_ring(self, id: str, revision: int) -> None:
        """Delete a fleet ring at a positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/fleet/rings/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def list_fleet_rollouts(self) -> list[FleetRolloutRecord]:
        """List all fleet rollouts."""
        data = self._request("GET", "/api/v1/fleet/rollouts")
        return [FleetRolloutRecord.from_wire(x) for x in _expect_array_or_null(data, "fleet_rollouts")]

    def list_fleet_rollouts_page(
        self, limit: int = 100, cursor: str | None = None
    ) -> FleetRolloutPage:
        """Read one cursor-paginated page of fleet rollouts."""
        _validate_usage_limit(limit)
        params: dict[str, str] = {"limit": str(limit)}
        cleaned_cursor = _clean_optional_param(cursor, "cursor")
        if cleaned_cursor is not None:
            params["cursor"] = cleaned_cursor
        return FleetRolloutPage.from_wire(self._request("GET", "/api/v1/fleet/rollouts", params=params))

    def get_fleet_rollout(self, id: str) -> FleetRolloutRecord:
        """Fetch one fleet rollout by ID."""
        quoted = _quote_segment(id, "id")
        return FleetRolloutRecord.from_wire(self._request("GET", f"/api/v1/fleet/rollouts/{quoted}"))

    def put_fleet_rollout(
        self, spec: FleetRollout | dict[str, Any], revision: int = 0
    ) -> FleetRolloutRecord:
        """Create (revision 0) or replace a fleet rollout."""
        _validate_non_negative_revision(revision)
        body = _to_wire_payload(spec, "spec")
        rid = body.get("id")
        if not isinstance(rid, str):
            raise ValueError("spec.id is required")
        quoted = _quote_segment(rid, "spec.id")
        data = self._request(
            "PUT",
            f"/api/v1/fleet/rollouts/{quoted}",
            json_body=body,
            headers={"If-Match": str(revision)},
        )
        return FleetRolloutRecord.from_wire(data)

    def delete_fleet_rollout(self, id: str, revision: int) -> None:
        """Delete a fleet rollout at a positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/fleet/rollouts/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def get_fleet_rollout_status(self, id: str) -> FleetRolloutReport:
        """Fetch live ring and device verification status for a rollout."""
        quoted = _quote_segment(id, "id")
        return FleetRolloutReport.from_wire(self._request("GET", f"/api/v1/fleet/rollouts/{quoted}/status"))

    fleet_rollout_status = get_fleet_rollout_status

    def decide_fleet_rollout(
        self,
        id: str,
        revision: int,
        request: FleetDecisionRequest | dict[str, Any],
    ) -> FleetDecisionResult:
        """Record a lifecycle decision (advance, pause, halt, rollback) on a rollout."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        body = _to_wire_payload(request, "request")
        data = self._request(
            "POST",
            f"/api/v1/fleet/rollouts/{quoted}/decisions",
            json_body=body,
            headers={"If-Match": str(revision)},
        )
        return FleetDecisionResult.from_wire(data)

    def list_fleet_devices(self) -> list[FleetDeviceRecord]:
        """List all enrolled fleet devices."""
        data = self._request("GET", "/api/v1/fleet/devices")
        return [FleetDeviceRecord.from_wire(x) for x in _expect_array_or_null(data, "fleet_devices")]

    def list_fleet_devices_page(
        self, limit: int = 100, cursor: str | None = None
    ) -> FleetDevicePage:
        """Read one cursor-paginated page of fleet devices."""
        _validate_usage_limit(limit)
        params: dict[str, str] = {"limit": str(limit)}
        cleaned_cursor = _clean_optional_param(cursor, "cursor")
        if cleaned_cursor is not None:
            params["cursor"] = cleaned_cursor
        return FleetDevicePage.from_wire(self._request("GET", "/api/v1/fleet/devices", params=params))

    def get_fleet_device(self, id: str) -> FleetDeviceDetail:
        """Fetch a single fleet device record and live verification report."""
        quoted = _quote_segment(id, "id")
        return FleetDeviceDetail.from_wire(self._request("GET", f"/api/v1/fleet/devices/{quoted}"))

    def enroll_fleet_device(self, request: FleetEnrollRequest | dict[str, Any]) -> FleetDeviceRecord:
        """Enroll a new fleet device."""
        body = _to_wire_payload(request, "request")
        return FleetDeviceRecord.from_wire(self._request("POST", "/api/v1/fleet/devices", json_body=body))

    def update_fleet_device(
        self,
        id: str,
        revision: int,
        update: FleetDeviceUpdate | dict[str, Any],
    ) -> FleetDeviceRecord:
        """Update ring or OS assignment for an enrolled fleet device."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        body = _to_wire_payload(update, "update")
        data = self._request(
            "PUT",
            f"/api/v1/fleet/devices/{quoted}",
            json_body=body,
            headers={"If-Match": str(revision)},
        )
        return FleetDeviceRecord.from_wire(data)

    def delete_fleet_device(self, id: str, revision: int) -> None:
        """Delete an enrolled fleet device at a positive revision."""
        quoted = _quote_segment(id, "id")
        _validate_positive_revision(revision)
        self._request(
            "DELETE",
            f"/api/v1/fleet/devices/{quoted}",
            headers={"If-Match": str(revision)},
            expect_no_content=True,
        )

    def submit_fleet_receipt(self, receipt: FleetReceipt | dict[str, Any]) -> FleetReceiptResult:
        """Submit a device attestation/verification receipt."""
        body = _to_wire_payload(receipt, "receipt")
        return FleetReceiptResult.from_wire(self._request("POST", "/api/v1/fleet/receipts", json_body=body))

    # ---------------------------------------------------------------- Audit checkpoints

    def get_audit_checkpoint(self) -> AuditCheckpoint:
        """Fetch the signed audit chain checkpoint for the caller's tenant."""
        return AuditCheckpoint.from_wire(self._request("GET", "/api/v1/audit/checkpoint"))

    # ---------------------------------------------------------------- JIT step-up approvals

    def list_approvals(
        self,
        *,
        status: str | None = None,
        principal_id: str | None = None,
        plane: str | Plane | None = None,
        limit: int | None = None,
    ) -> list[ApprovalRequest]:
        """List step-up approval requests visible in the caller's tenant."""
        _validate_usage_limit(limit)
        params: dict[str, str] = {}
        for k, v in (("status", status), ("principal_id", principal_id), ("plane", plane)):
            cleaned = _clean_optional_param(v, k)
            if cleaned is not None:
                params[k] = cleaned
        if limit is not None:
            params["limit"] = str(limit)
        data = _expect_dict(self._request("GET", "/api/v1/approvals", params=params), "approvals")
        return [ApprovalRequest.from_wire(x) for x in _expect_array_or_null(data.get("approvals"), "approvals")]

    def get_approval(self, id: str) -> ApprovalRequest:
        """Fetch one visible step-up approval request."""
        quoted = _quote_segment(id, "id")
        return ApprovalRequest.from_wire(self._request("GET", f"/api/v1/approvals/{quoted}"))

    def _decide_approval(self, id: str, action: str, reason: str | None = None) -> ApprovalRequest:
        quoted = _quote_segment(id, "id")
        body = ApprovalDecisionRequest(reason=reason).to_wire()
        return ApprovalRequest.from_wire(
            self._request("POST", f"/api/v1/approvals/{quoted}/{action}", json_body=body)
        )

    def approve_request(self, id: str, reason: str | None = None) -> ApprovalRequest:
        """Approve a pending step-up approval request."""
        return self._decide_approval(id, "approve", reason)

    def deny_request(self, id: str, reason: str | None = None) -> ApprovalRequest:
        """Deny a pending step-up approval request."""
        return self._decide_approval(id, "deny", reason)

    def revoke_approval(self, id: str, reason: str | None = None) -> ApprovalRequest:
        """Revoke a pending or approved step-up grant."""
        return self._decide_approval(id, "revoke", reason)

    # ---------------------------------------------------------------- MemPlex namespaces & entries

    def list_memory_namespaces(
        self,
        *,
        owner_principal_id: str | None = None,
        owner_group: str | None = None,
        visibility: str | None = None,
        tags: dict[str, str] | None = None,
        q: str | None = None,
    ) -> list[MemoryNamespace]:
        """List MemPlex namespaces visible to the caller."""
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
        data = _expect_dict(self._request("GET", "/api/v1/memory/namespaces", params=params), "namespaces")
        return [MemoryNamespace.from_wire(x) for x in _expect_array_or_null(data.get("namespaces"), "namespaces")]

    def create_memory_namespace(self, request: CreateMemoryNamespaceRequest | dict[str, Any]) -> MemoryNamespace:
        """Create a governed MemPlex namespace."""
        body = _to_wire_payload(request, "request")
        ns_id = body.get("id")
        if not isinstance(ns_id, str) or not ns_id.strip():
            raise ValueError("request.id must be a non-empty string")
        return MemoryNamespace.from_wire(self._request("POST", "/api/v1/memory/namespaces", json_body=body))

    def get_memory_namespace(self, id: str) -> MemoryNamespace:
        """Fetch one visible MemPlex namespace."""
        quoted = _quote_segment(id, "id")
        return MemoryNamespace.from_wire(self._request("GET", f"/api/v1/memory/namespaces/{quoted}"))

    def update_memory_namespace(
        self,
        id: str,
        request: UpdateMemoryNamespaceRequest | dict[str, Any],
        expected_revision: int | None = None,
    ) -> MemoryNamespace:
        """Update mutable metadata and quotas on a MemPlex namespace."""
        quoted = _quote_segment(id, "id")
        body = _to_wire_payload(request, "request")
        headers: dict[str, str] | None = None
        if expected_revision is not None and expected_revision > 0:
            _validate_positive_revision(expected_revision)
            headers = {"If-Match": str(expected_revision)}
        return MemoryNamespace.from_wire(
            self._request("PUT", f"/api/v1/memory/namespaces/{quoted}", json_body=body, headers=headers)
        )

    def update_memory_namespace_shares(
        self,
        id: str,
        request: UpdateMemorySharesRequest | dict[str, Any],
        expected_revision: int | None = None,
    ) -> MemoryNamespace:
        """Update visibility, grants, and owner on a MemPlex namespace."""
        quoted = _quote_segment(id, "id")
        body = _to_wire_payload(request, "request")
        headers: dict[str, str] | None = None
        if expected_revision is not None and expected_revision > 0:
            _validate_positive_revision(expected_revision)
            headers = {"If-Match": str(expected_revision)}
        return MemoryNamespace.from_wire(
            self._request("PUT", f"/api/v1/memory/namespaces/{quoted}/shares", json_body=body, headers=headers)
        )

    def delete_memory_namespace(self, id: str, expected_revision: int | None = None) -> None:
        """Delete a MemPlex namespace."""
        quoted = _quote_segment(id, "id")
        headers: dict[str, str] | None = None
        if expected_revision is not None and expected_revision > 0:
            _validate_positive_revision(expected_revision)
            headers = {"If-Match": str(expected_revision)}
        self._request(
            "DELETE",
            f"/api/v1/memory/namespaces/{quoted}",
            headers=headers,
            expect_no_content=True,
        )

    def list_memory_entries(
        self,
        namespace: str,
        *,
        prefix: str | None = None,
        tag: str | None = None,
        tags: dict[str, str] | None = None,
        limit: int | None = None,
        cursor: str | None = None,
    ) -> MemoryEntriesPage:
        """List live entries in a MemPlex namespace."""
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
            self._request("GET", f"/api/v1/memory/namespaces/{quoted_ns}/entries", params=params)
        )

    def get_memory_entry(self, namespace: str, key: str) -> MemoryEntry:
        """Fetch one live entry from a MemPlex namespace."""
        quoted_ns = _quote_segment(namespace, "namespace")
        encoded_key = _quote_memory_key_path(key)
        return MemoryEntry.from_wire(
            self._request("GET", f"/api/v1/memory/namespaces/{quoted_ns}/entries/{encoded_key}")
        )

    def put_memory_entry(
        self,
        namespace: str,
        key: str,
        request: PutMemoryEntryRequest | dict[str, Any],
        expected_revision: int | None = None,
    ) -> MemoryEntry:
        """Write or update an entry in a MemPlex namespace."""
        quoted_ns = _quote_segment(namespace, "namespace")
        encoded_key = _quote_memory_key_path(key)
        body = _to_wire_payload(request, "request")
        headers: dict[str, str] | None = None
        if expected_revision is not None and expected_revision > 0:
            _validate_positive_revision(expected_revision)
            headers = {"If-Match": str(expected_revision)}
        return MemoryEntry.from_wire(
            self._request(
                "PUT",
                f"/api/v1/memory/namespaces/{quoted_ns}/entries/{encoded_key}",
                json_body=body,
                headers=headers,
            )
        )

    def delete_memory_entry(self, namespace: str, key: str, expected_revision: int | None = None) -> None:
        """Delete an entry from a MemPlex namespace."""
        quoted_ns = _quote_segment(namespace, "namespace")
        encoded_key = _quote_memory_key_path(key)
        headers: dict[str, str] | None = None
        if expected_revision is not None and expected_revision > 0:
            _validate_positive_revision(expected_revision)
            headers = {"If-Match": str(expected_revision)}
        self._request(
            "DELETE",
            f"/api/v1/memory/namespaces/{quoted_ns}/entries/{encoded_key}",
            headers=headers,
            expect_no_content=True,
        )

    def search_memory(
        self,
        namespace: str,
        request: SearchMemoryRequest | dict[str, Any],
    ) -> list[MemorySearchResult]:
        """Search live entries in a MemPlex namespace."""
        quoted_ns = _quote_segment(namespace, "namespace")
        body = _to_wire_payload(request, "request")
        data = _expect_dict(
            self._request("POST", f"/api/v1/memory/namespaces/{quoted_ns}/search", json_body=body),
            "search_memory",
        )
        return [MemorySearchResult.from_wire(x) for x in _expect_array_or_null(data.get("results"), "results")]

    # ---------------------------------------------------------------- Workspace attestations

    def create_attestation(self, request: CreateAttestationRequest | dict[str, Any]) -> WorkspaceAttestation:
        """Create and verify a workspace snapshot attestation."""
        body = _to_wire_payload(request, "request")
        return WorkspaceAttestation.from_wire(self._request("POST", "/api/v1/attestations", json_body=body))

    def list_attestations(
        self,
        *,
        run_id: str | None = None,
        request_id: str | None = None,
        actor_id: str | None = None,
        principal_id: str | None = None,
        limit: int | None = None,
    ) -> list[WorkspaceAttestation]:
        """List workspace snapshot attestations visible to the caller."""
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
        data = _expect_dict(self._request("GET", "/api/v1/attestations", params=params), "attestations")
        return [
            WorkspaceAttestation.from_wire(x)
            for x in _expect_array_or_null(data.get("attestations"), "attestations")
        ]

    def get_attestation(self, id: str) -> WorkspaceAttestation:
        """Fetch one visible workspace snapshot attestation."""
        quoted = _quote_segment(id, "id")
        return WorkspaceAttestation.from_wire(self._request("GET", f"/api/v1/attestations/{quoted}"))
