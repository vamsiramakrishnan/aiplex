"""Wave 4 typed dataclasses and enums for AIPlex control-plane & gateway parity."""

from __future__ import annotations

import copy
from dataclasses import dataclass, field
from enum import Enum
from typing import Any

from ._codec import (
    Cost,
    CostTotal,
    _cost_total_list,
    _decode_err,
    _dict_list,
    _expect_dict,
    _expect_list,
    _int_map,
    _list_field,
    _map_field,
    _opt_bool,
    _opt_dict,
    _opt_float,
    _opt_int,
    _opt_str,
    _raw_field,
    _req_int,
    _req_str,
    _serialize_timestamp,
    _serialize_wire_value,
    _str_dict,
    _str_list,
    _wire_object,
    _WireModel,
)


# ---------------------------------------------------------------------------
# Enums & correlation constants
# ---------------------------------------------------------------------------


class Plane(str, Enum):
    """AIPlex asset planes supported across catalog, policies, and analytics."""

    SKILL = "skill"
    TOOL = "tool"
    AGENT = "agent"
    MODEL = "model"
    MEMORY = "memory"


class UsagePlane(str, Enum):
    """Usage-ledger request planes."""

    LLM = "llm"
    MCP = "mcp"
    A2A = "a2a"
    SKILL = "skill"
    MODEL = "model"
    TOOL = "tool"
    AGENT = "agent"
    MEMORY = "memory"
    LLMPLEX = "llmplex"
    MCPLEX = "mcplex"
    A2APLEX = "a2aplex"
    SKILLSPLEX = "skillsplex"
    MEMPLEX = "memplex"


class DelegationStatus(str, Enum):
    """Lifecycle states of a recorded A2A delegation."""

    PENDING = "pending"
    RUNNING = "running"
    COMPLETED = "completed"
    FAILED = "failed"
    CANCELLED = "cancelled"


class SkillStatus(str, Enum):
    """Execution outcomes of a reported skill invocation."""

    UNKNOWN = "unknown"
    OK = "ok"
    ERROR = "error"


class ProbeStatus(str, Enum):
    """Subsystem health probe states reported by readiness and posture endpoints."""

    READY = "ready"
    NOT_READY = "not_ready"
    OK = "ok"
    DEGRADED = "degraded"
    UNAVAILABLE = "unavailable"
    DISABLED = "disabled"


class EgressDecision(str, Enum):
    """Admission outcome from an egress proxy evaluation."""

    ALLOW = "allow"
    DENY = "deny"


class EgressWireFormat(str, Enum):
    """Wire formats understood by the egress evaluation endpoint."""

    OPENAI_CHAT = "openai-chat"
    OPENAI_RESPONSES = "openai-responses"
    ANTHROPIC_MESSAGES = "anthropic-messages"
    GEMINI_GENERATE = "gemini-generate"
    HTTP_RAW = "http-raw"


HEADER_TAGS = "X-AIPlex-Tags"
HEADER_CLIENT_REQUEST_ID = "X-Client-Request-Id"
TAG_BY_DAG = "by_dag"
TAG_BY_BRANCH = "by_branch"
TAG_BY_TURN = "by_turn"
TAG_BY_TENANT = "by_tenant"
TAG_BY_HARNESS = "by_harness"
TAG_BY_SKILL_SET = "by_skill_set"
TAG_BY_SKILLS = "by_skills"
TAG_SJ_RUN = "sj_run"


def _opt_list(obj: dict[str, Any], key: str, cls: type[Any]) -> list[Any]:
    raw = obj.get(key)
    if raw is None:
        return []
    return [cls.from_wire(x) for x in _expect_list(raw, key)]


def _clean_cursor(d: dict[str, Any]) -> str | None:
    val = _opt_str(d, "next_cursor")
    return val if val else None


# ---------------------------------------------------------------------------
# Sharing & Trust models
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class ResourceOwner(_WireModel):
    principal_id: str | None = None
    group: str | None = None
    agent_id: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "principal_id": ("principal_id", "str"),
        "group": ("group", "str"),
        "agent_id": ("agent_id", "str"),
    }


@dataclass(frozen=True)
class ResourceLineageRef(_WireModel):
    resource_kind: str | None = None
    resource_id: str | None = None
    version: str | None = None
    digest: str | None = None
    owner_principal_id: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "resource_kind": ("resource_kind", "str"),
        "resource_id": ("resource_id", "str"),
        "version": ("version", "str"),
        "digest": ("digest", "str"),
        "owner_principal_id": ("owner_principal_id", "str"),
    }


@dataclass(frozen=True)
class ResourceProvenance(_WireModel):
    created_by_principal_id: str | None = None
    created_by_agent_id: str | None = None
    created_by_caller_kind: str | None = None
    created_at: str | None = None
    forked_from: ResourceLineageRef | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "created_by_principal_id": ("created_by_principal_id", "str"),
        "created_by_agent_id": ("created_by_agent_id", "str"),
        "created_by_caller_kind": ("created_by_caller_kind", "str"),
        "created_at": ("created_at", "optional_timestamp"),
        "forked_from": ("forked_from", ResourceLineageRef),
    }


@dataclass(frozen=True)
class ResourceGrant(_WireModel):
    id: str | None = None
    subject_kind: str | None = None
    subject: str | None = None
    verbs: list[str] = _list_field()
    pinned_version: str | None = None
    pinned_digest: str | None = None
    min_trust_tier: str | None = None
    expires_at: str | None = None
    granted_by: str | None = None
    granted_at: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "subject_kind": ("subject_kind", "str"),
        "subject": ("subject", "str"),
        "verbs": ("verbs", "strs"),
        "pinned_version": ("pinned_version", "str"),
        "pinned_digest": ("pinned_digest", "str"),
        "min_trust_tier": ("min_trust_tier", "str"),
        "expires_at": ("expires_at", "optional_timestamp"),
        "granted_by": ("granted_by", "str"),
        "granted_at": ("granted_at", "optional_timestamp"),
    }


@dataclass(frozen=True)
class TrustSummary:
    """Earned trust metrics for a digest-pinned skill or agent.

    Unknown metrics (``success_rate``, ``wilson_lower_bound``, ``trust_score``,
    ``distinct_groups``) remain ``None`` when omitted rather than zero.
    """

    tier: str | None = None
    digest: str | None = None
    attested: bool | None = None
    attested_by: str | None = None
    quarantined: bool | None = None
    quarantine_reason: str | None = None
    total_managed_uses: int | None = None
    deduplicated_uses: int | None = None
    self_uses: int | None = None
    distinct_principals: int | None = None
    distinct_non_owner_principals: int | None = None
    distinct_workforce_users: int | None = None
    distinct_groups: int | None = None
    errors: int | None = None
    denied: int | None = None
    consecutive_errors: int | None = None
    success_rate: float | None = None
    wilson_lower_bound: float | None = None
    trust_score: float | None = None
    positive_feedback_principals: int | None = None
    negative_feedback_principals: int | None = None
    reported_uses_advisory: int | None = None
    prior_lineage_uses: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TrustSummary:
        d = _expect_dict(data, "trust_summary")
        return cls(
            tier=_opt_str(d, "tier"),
            digest=_opt_str(d, "digest"),
            attested=_opt_bool(d, "attested"),
            attested_by=_opt_str(d, "attested_by"),
            quarantined=_opt_bool(d, "quarantined"),
            quarantine_reason=_opt_str(d, "quarantine_reason"),
            total_managed_uses=_opt_int(d, "total_managed_uses"),
            deduplicated_uses=_opt_int(d, "deduplicated_uses"),
            self_uses=_opt_int(d, "self_uses"),
            distinct_principals=_opt_int(d, "distinct_principals"),
            distinct_non_owner_principals=_opt_int(d, "distinct_non_owner_principals"),
            distinct_workforce_users=_opt_int(d, "distinct_workforce_users"),
            distinct_groups=_opt_int(d, "distinct_groups"),
            errors=_opt_int(d, "errors"),
            denied=_opt_int(d, "denied"),
            consecutive_errors=_opt_int(d, "consecutive_errors"),
            success_rate=_opt_float(d, "success_rate"),
            wilson_lower_bound=_opt_float(d, "wilson_lower_bound"),
            trust_score=_opt_float(d, "trust_score"),
            positive_feedback_principals=_opt_int(d, "positive_feedback_principals"),
            negative_feedback_principals=_opt_int(d, "negative_feedback_principals"),
            reported_uses_advisory=_opt_int(d, "reported_uses_advisory"),
            prior_lineage_uses=_opt_int(d, "prior_lineage_uses"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class TrustAttestation:
    resource_kind: str | None = None
    resource_id: str | None = None
    version: str | None = None
    digest: str | None = None
    attested_by: str | None = None
    attested_at: str | None = None
    notes: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TrustAttestation:
        d = _expect_dict(data, "trust_attestation")
        return cls(
            resource_kind=_opt_str(d, "resource_kind"),
            resource_id=_opt_str(d, "resource_id"),
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            attested_by=_opt_str(d, "attested_by"),
            attested_at=_opt_str(d, "attested_at"),
            notes=_opt_str(d, "notes"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class TrustAttestationResult:
    attestation: TrustAttestation | None = None
    trust: TrustSummary | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TrustAttestationResult:
        d = _expect_dict(data, "trust_attestation_result")
        return cls(
            attestation=TrustAttestation.from_wire(d["attestation"]) if d.get("attestation") is not None else None,
            trust=TrustSummary.from_wire(d["trust"]) if d.get("trust") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class TrustQuarantine:
    resource_kind: str | None = None
    resource_id: str | None = None
    version: str | None = None
    digest: str | None = None
    reason: str | None = None
    quarantined_by: str | None = None
    quarantined_at: str | None = None
    cleared_at: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TrustQuarantine:
        d = _expect_dict(data, "trust_quarantine")
        return cls(
            resource_kind=_opt_str(d, "resource_kind"),
            resource_id=_opt_str(d, "resource_id"),
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            reason=_opt_str(d, "reason"),
            quarantined_by=_opt_str(d, "quarantined_by"),
            quarantined_at=_opt_str(d, "quarantined_at"),
            cleared_at=_opt_str(d, "cleared_at"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class TrustQuarantineResult:
    quarantine: TrustQuarantine | None = None
    trust: TrustSummary | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TrustQuarantineResult:
        d = _expect_dict(data, "trust_quarantine_result")
        return cls(
            quarantine=TrustQuarantine.from_wire(d["quarantine"]) if d.get("quarantine") is not None else None,
            trust=TrustSummary.from_wire(d["trust"]) if d.get("trust") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class UpdateSharesInput:
    visibility: str | None = None
    grants: list[ResourceGrant | dict[str, Any]] = _list_field()
    owner: ResourceOwner | dict[str, Any] | None = None
    access_point: str | None = None
    expected_revision: int | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {"grants": [_serialize_wire_value(g) for g in self.grants]}
        if self.visibility is not None:
            out["visibility"] = self.visibility
        if self.owner is not None:
            out["owner"] = _serialize_wire_value(self.owner)
        if self.expected_revision is not None:
            out["expected_revision"] = self.expected_revision
        return out


@dataclass(frozen=True)
class ForkResourceInput:
    new_id: str
    new_name: str | None = None
    description: str | None = None
    version: str | None = None
    source_version: str | None = None
    initial_version: str | None = None
    owner: ResourceOwner | dict[str, Any] | None = None
    visibility: str | None = None
    grants: list[ResourceGrant | dict[str, Any]] = _list_field()
    access_point: str | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {"new_id": self.new_id}
        if self.new_name is not None:
            out["new_name"] = self.new_name
        if self.description is not None:
            out["description"] = self.description
        if self.version is not None:
            out["version"] = self.version
        if self.source_version is not None:
            out["source_version"] = self.source_version
        if self.initial_version is not None:
            out["initial_version"] = self.initial_version
        if self.owner is not None:
            out["owner"] = _serialize_wire_value(self.owner)
        if self.visibility is not None:
            out["visibility"] = self.visibility
        if self.grants:
            out["grants"] = [_serialize_wire_value(g) for g in self.grants]
        return out


@dataclass(frozen=True)
class TrustGovernanceInput:
    version: str | None = None
    digest: str | None = None
    notes: str | None = None
    reason: str | None = None
    all_versions: bool = False

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.version is not None:
            out["version"] = self.version
        if self.digest is not None:
            out["digest"] = self.digest
        if self.notes is not None:
            out["notes"] = self.notes
        if self.reason is not None:
            out["reason"] = self.reason
        if self.all_versions:
            out["all_versions"] = True
        return out


# ---------------------------------------------------------------------------
# Tenants
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class TenantSpec(_WireModel):
    id: str | None = None
    display_name: str | None = None
    description: str | None = None
    status: str | None = None
    isolation_tier: str | None = None
    allowed_domains: list[str] = _list_field()
    default_budget_usd: str | None = None
    contact_email: str | None = None
    self_service_topup_url: str | None = None
    tags: dict[str, str] = _map_field()
    created_at: str | None = None
    updated_at: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "display_name": ("display_name", "str"),
        "description": ("description", "str"),
        "status": ("status", "str"),
        "isolation_tier": ("isolation_tier", "str"),
        "allowed_domains": ("allowed_domains", "strs"),
        "default_budget_usd": ("default_budget_usd", "str"),
        "contact_email": ("contact_email", "str"),
        "self_service_topup_url": ("self_service_topup_url", "str"),
        "tags": ("tags", "str_map"),
        "created_at": ("created_at", "optional_timestamp"),
        "updated_at": ("updated_at", "optional_timestamp"),
    }


@dataclass(frozen=True)
class TenantCounts:
    access_points: int | None = None
    access_policies: int | None = None
    budgets: int | None = None
    model_surfaces: int | None = None
    tool_connections: int | None = None
    agent_connections: int | None = None
    hook_policies: int | None = None
    alert_webhooks: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TenantCounts:
        d = _expect_dict(data, "tenant_counts")
        return cls(
            access_points=_opt_int(d, "access_points"),
            access_policies=_opt_int(d, "access_policies"),
            budgets=_opt_int(d, "budgets"),
            model_surfaces=_opt_int(d, "model_surfaces"),
            tool_connections=_opt_int(d, "tool_connections"),
            agent_connections=_opt_int(d, "agent_connections"),
            hook_policies=_opt_int(d, "hook_policies"),
            alert_webhooks=_opt_int(d, "alert_webhooks"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class TenantUsage24h:
    requests: int | None = None
    denied: int | None = None
    errors: int | None = None
    unknown_cost_records: int | None = None
    cost_totals: list[CostTotal] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TenantUsage24h:
        d = _expect_dict(data, "tenant_usage_24h")
        return cls(
            requests=_opt_int(d, "requests"),
            denied=_opt_int(d, "denied"),
            errors=_opt_int(d, "errors"),
            unknown_cost_records=_opt_int(d, "unknown_cost_records"),
            cost_totals=_cost_total_list(d, "cost_totals"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class TenantView:
    id: str
    revision: int
    registered: bool | None = None
    is_home: bool | None = None
    spec: TenantSpec | None = None
    counts: TenantCounts | None = None
    usage_24h: TenantUsage24h | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TenantView:
        d = _expect_dict(data, "tenant_view")
        return cls(
            id=_req_str(d, "id"),
            revision=_req_int(d, "revision"),
            registered=_opt_bool(d, "registered"),
            is_home=_opt_bool(d, "is_home"),
            spec=TenantSpec.from_wire(d["spec"]) if d.get("spec") is not None else None,
            counts=TenantCounts.from_wire(d["counts"]) if d.get("counts") is not None else None,
            usage_24h=TenantUsage24h.from_wire(d["usage_24h"]) if d.get("usage_24h") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class TenantListResponse:
    tenants: list[TenantView] = _list_field()
    tenancy_mode: str | None = None
    home_tenant: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TenantListResponse:
        d = _expect_dict(data, "tenant_list_response")
        return cls(
            tenants=_opt_list(d, "tenants", TenantView),
            tenancy_mode=_opt_str(d, "tenancy_mode"),
            home_tenant=_opt_str(d, "home_tenant"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class CurrentTenantResponse:
    tenant: TenantView | None = None
    tenancy_mode: str | None = None
    home_tenant: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> CurrentTenantResponse:
        d = _expect_dict(data, "current_tenant_response")
        return cls(
            tenant=TenantView.from_wire(d["tenant"]) if d.get("tenant") is not None else None,
            tenancy_mode=_opt_str(d, "tenancy_mode"),
            home_tenant=_opt_str(d, "home_tenant"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class TenantSummary:
    tenant: TenantView | None = None
    access_points: list[str] = _list_field()
    budgets: list[str] = _list_field()
    recent_audit: list[dict[str, Any]] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> TenantSummary:
        d = _expect_dict(data, "tenant_summary")
        return cls(
            tenant=TenantView.from_wire(d["tenant"]) if d.get("tenant") is not None else None,
            access_points=_str_list(d, "access_points"),
            budgets=_str_list(d, "budgets"),
            recent_audit=_dict_list(d, "recent_audit"),
            raw=dict(d),
        )


# ---------------------------------------------------------------------------
# Marketplace
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class MarketplaceCatalogEntry:
    id: str
    plane: str | None = None
    resource_kind: str | None = None
    name: str | None = None
    description: str | None = None
    latest_version: str | None = None
    latest_digest: str | None = None
    owner: ResourceOwner | None = None
    visibility: str | None = None
    tags: dict[str, str] = _map_field()
    trust_tier: str | None = None
    trust_score: float | None = None
    sample_count: int | None = None
    distinct_principals: int | None = None
    distinct_workforce_users: int | None = None
    distinct_groups: int | None = None
    capabilities: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MarketplaceCatalogEntry:
        d = _expect_dict(data, "marketplace_catalog_entry")
        return cls(
            id=_req_str(d, "id"),
            plane=_opt_str(d, "plane"),
            resource_kind=_opt_str(d, "resource_kind"),
            name=_opt_str(d, "name"),
            description=_opt_str(d, "description"),
            latest_version=_opt_str(d, "latest_version"),
            latest_digest=_opt_str(d, "latest_digest"),
            owner=ResourceOwner.from_wire(d["owner"]) if d.get("owner") is not None else None,
            visibility=_opt_str(d, "visibility"),
            tags=_str_dict(d, "tags"),
            trust_tier=_opt_str(d, "trust_tier"),
            trust_score=_opt_float(d, "trust_score"),
            sample_count=_opt_int(d, "sample_count"),
            distinct_principals=_opt_int(d, "distinct_principals"),
            distinct_workforce_users=_opt_int(d, "distinct_workforce_users"),
            distinct_groups=_opt_int(d, "distinct_groups"),
            capabilities=_str_list(d, "capabilities"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class MarketplaceCatalogPage:
    entries: list[MarketplaceCatalogEntry] = _list_field()
    total: int | None = None
    limit: int | None = None
    offset: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MarketplaceCatalogPage:
        d = _expect_dict(data, "marketplace_catalog_page")
        return cls(
            entries=_opt_list(d, "entries", MarketplaceCatalogEntry),
            total=_opt_int(d, "total"),
            limit=_opt_int(d, "limit"),
            offset=_opt_int(d, "offset"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class SkillActivationAnalytics:
    reported_activations: int | None = None
    corroborated_activations: int | None = None
    corroborated_traces: int | None = None
    corroborated_principals: int | None = None
    trigger_explicit: int | None = None
    trigger_proactive: int | None = None
    trigger_nested: int | None = None
    trigger_unknown: int | None = None
    corroborated_explicit: int | None = None
    corroborated_proactive: int | None = None
    corroborated_nested: int | None = None
    corroborated_trigger_unknown: int | None = None
    plugin_installed_count: int | None = None
    plugin_loaded_count: int | None = None
    redacted_count: int | None = None
    managed_llm_records: int | None = None
    managed_tokens: dict[str, int] = _map_field()
    managed_tokens_unknown: dict[str, int] = _map_field()
    managed_cache_hit_ratio: float | None = None
    managed_uncached_input_tokens: int | None = None
    managed_cost: list[CostTotal] = _list_field()
    managed_unknown_cost_records: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SkillActivationAnalytics:
        d = _expect_dict(data, "skill_activation_analytics")
        return cls(
            reported_activations=_opt_int(d, "reported_activations"),
            corroborated_activations=_opt_int(d, "corroborated_activations"),
            corroborated_traces=_opt_int(d, "corroborated_traces"),
            corroborated_principals=_opt_int(d, "corroborated_principals"),
            trigger_explicit=_opt_int(d, "trigger_explicit"),
            trigger_proactive=_opt_int(d, "trigger_proactive"),
            trigger_nested=_opt_int(d, "trigger_nested"),
            trigger_unknown=_opt_int(d, "trigger_unknown"),
            corroborated_explicit=_opt_int(d, "corroborated_explicit"),
            corroborated_proactive=_opt_int(d, "corroborated_proactive"),
            corroborated_nested=_opt_int(d, "corroborated_nested"),
            corroborated_trigger_unknown=_opt_int(d, "corroborated_trigger_unknown"),
            plugin_installed_count=_opt_int(d, "plugin_installed_count"),
            plugin_loaded_count=_opt_int(d, "plugin_loaded_count"),
            redacted_count=_opt_int(d, "redacted_count"),
            managed_llm_records=_opt_int(d, "managed_llm_records"),
            managed_tokens=_int_map(d, "managed_tokens"),
            managed_tokens_unknown=_int_map(d, "managed_tokens_unknown"),
            managed_cache_hit_ratio=_opt_float(d, "managed_cache_hit_ratio"),
            managed_uncached_input_tokens=_opt_int(d, "managed_uncached_input_tokens"),
            managed_cost=_cost_total_list(d, "managed_cost"),
            managed_unknown_cost_records=_opt_int(d, "managed_unknown_cost_records"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class MarketplaceAnalyticsRow:
    plane: str | None = None
    resource_kind: str | None = None
    resource_id: str | None = None
    version: str | None = None
    digest: str | None = None
    invocations: int | None = None
    ok_count: int | None = None
    error_count: int | None = None
    denied_count: int | None = None
    reported_count: int | None = None
    reported_unique_principals: int | None = None
    success_rate: float | None = None
    unique_principals: int | None = None
    unique_groups: int | None = None
    latency_p50_ms: int | None = None
    latency_p95_ms: int | None = None
    currency: str | None = None
    total_cost_minor: str | None = None
    known_cost_minor: str | None = None
    cost: list[CostTotal] = _list_field()
    unknown_cost_count: int | None = None
    activations: SkillActivationAnalytics | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MarketplaceAnalyticsRow:
        d = _expect_dict(data, "marketplace_analytics_row")
        return cls(
            plane=_opt_str(d, "plane"),
            resource_kind=_opt_str(d, "resource_kind"),
            resource_id=_opt_str(d, "resource_id"),
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            invocations=_opt_int(d, "invocations"),
            ok_count=_opt_int(d, "ok_count"),
            error_count=_opt_int(d, "error_count"),
            denied_count=_opt_int(d, "denied_count"),
            reported_count=_opt_int(d, "reported_count"),
            reported_unique_principals=_opt_int(d, "reported_unique_principals"),
            success_rate=_opt_float(d, "success_rate"),
            unique_principals=_opt_int(d, "unique_principals"),
            unique_groups=_opt_int(d, "unique_groups"),
            latency_p50_ms=_opt_int(d, "latency_p50_ms"),
            latency_p95_ms=_opt_int(d, "latency_p95_ms"),
            currency=_opt_str(d, "currency"),
            total_cost_minor=_opt_str(d, "total_cost_minor"),
            known_cost_minor=_opt_str(d, "known_cost_minor"),
            cost=_cost_total_list(d, "cost"),
            unknown_cost_count=_opt_int(d, "unknown_cost_count"),
            activations=SkillActivationAnalytics.from_wire(d["activations"])
            if d.get("activations") is not None
            else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class MarketplaceVersionDelta:
    asset_id: str | None = None
    plane: str | None = None
    from_version: str | None = None
    from_digest: str | None = None
    to_version: str | None = None
    to_digest: str | None = None
    from_success_rate: float | None = None
    to_success_rate: float | None = None
    success_rate_delta: float | None = None
    from_p95_ms: int | None = None
    to_p95_ms: int | None = None
    notes: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MarketplaceVersionDelta:
        d = _expect_dict(data, "marketplace_version_delta")
        return cls(
            asset_id=_opt_str(d, "asset_id"),
            plane=_opt_str(d, "plane"),
            from_version=_opt_str(d, "from_version"),
            from_digest=_opt_str(d, "from_digest"),
            to_version=_opt_str(d, "to_version"),
            to_digest=_opt_str(d, "to_digest"),
            from_success_rate=_opt_float(d, "from_success_rate"),
            to_success_rate=_opt_float(d, "to_success_rate"),
            success_rate_delta=_opt_float(d, "success_rate_delta"),
            from_p95_ms=_opt_int(d, "from_p95_ms"),
            to_p95_ms=_opt_int(d, "to_p95_ms"),
            notes=_opt_str(d, "notes"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class MarketplaceAnalyticsReport:
    rows: list[MarketplaceAnalyticsRow] = _list_field()
    deltas: list[MarketplaceVersionDelta] = _list_field()
    truncated: bool | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MarketplaceAnalyticsReport:
        d = _expect_dict(data, "marketplace_analytics_report")
        return cls(
            rows=_opt_list(d, "rows", MarketplaceAnalyticsRow),
            deltas=_opt_list(d, "deltas", MarketplaceVersionDelta),
            truncated=_opt_bool(d, "truncated"),
            raw=dict(d),
        )


# ---------------------------------------------------------------------------
# Dashboard, Execution Runs & Delegations
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class DashboardStats:
    total_instances: int | None = None
    running_instances: int | None = None
    registered_agents: int | None = None
    active_planes: int | None = None
    mcplex_instances: int | None = None
    a2aplex_instances: int | None = None
    llmplex_instances: int | None = None
    skillsplex_instances: int | None = None
    daily_cost_usd: float | None = None
    daily_cost: list[CostTotal] = _list_field()
    daily_tokens: int | None = None
    daily_requests: int | None = None
    daily_usage_truncated: bool | None = None
    daily_unknown_cost_records: int | None = None
    daily_unknown_usage_records: int | None = None
    usage_source: str | None = None
    tool_calls_24h: int | None = None
    delegations_recorded_total: int | None = None
    a2a_delegations_24h: int | None = None
    policy_denials_24h: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> DashboardStats:
        d = _expect_dict(data, "dashboard_stats")
        return cls(
            total_instances=_opt_int(d, "total_instances"),
            running_instances=_opt_int(d, "running_instances"),
            registered_agents=_opt_int(d, "registered_agents"),
            active_planes=_opt_int(d, "active_planes"),
            mcplex_instances=_opt_int(d, "mcplex_instances"),
            a2aplex_instances=_opt_int(d, "a2aplex_instances"),
            llmplex_instances=_opt_int(d, "llmplex_instances"),
            skillsplex_instances=_opt_int(d, "skillsplex_instances"),
            daily_cost_usd=_opt_float(d, "daily_cost_usd"),
            daily_cost=_cost_total_list(d, "daily_cost"),
            daily_tokens=_opt_int(d, "daily_tokens"),
            daily_requests=_opt_int(d, "daily_requests"),
            daily_usage_truncated=_opt_bool(d, "daily_usage_truncated"),
            daily_unknown_cost_records=_opt_int(d, "daily_unknown_cost_records"),
            daily_unknown_usage_records=_opt_int(d, "daily_unknown_usage_records"),
            usage_source=_opt_str(d, "usage_source"),
            tool_calls_24h=_opt_int(d, "tool_calls_24h"),
            delegations_recorded_total=_opt_int(d, "delegations_recorded_total"),
            a2a_delegations_24h=_opt_int(d, "a2a_delegations_24h"),
            policy_denials_24h=_opt_int(d, "policy_denials_24h"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class PolicyDenial(_WireModel):
    id: str | None = None
    timestamp: str | None = None
    plane: str | None = None
    agent_id: str | None = None
    user_id: str | None = None
    action: str | None = None
    scope: str | None = None
    reason: str | None = None
    request_id: str | None = None
    trace_id: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "timestamp": ("timestamp", "optional_timestamp"),
        "plane": ("plane", "str"),
        "agent_id": ("agent_id", "str"),
        "user_id": ("user_id", "str"),
        "action": ("action", "str"),
        "scope": ("scope", "str"),
        "reason": ("reason", "str"),
        "request_id": ("request_id", "str"),
        "trace_id": ("trace_id", "str"),
    }


@dataclass(frozen=True)
class PolicyDenialsPage:
    denials: list[PolicyDenial] = _list_field()
    next_cursor: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> PolicyDenialsPage:
        d = _expect_dict(data, "policy_denials_page")
        return cls(
            denials=_opt_list(d, "denials", PolicyDenial),
            next_cursor=_clean_cursor(d),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ExecutionRun:
    run_id: str
    tenant_id: str | None = None
    agent_id: str | None = None
    plane: str | None = None
    actor: str | None = None
    subject: str | None = None
    aiplex_instance_id: str | None = None
    status: str | None = None
    started_at: str | None = None
    ended_at: str | None = None
    decisions_count: int | None = None
    effects_count: int | None = None
    unknown_effects: int | None = None
    obligations: int | None = None
    policy_violations: int | None = None
    budget_usd_charged: float | None = None
    budget_charged: Cost | None = None
    compacted: bool | None = None
    compacted_at: str | None = None
    retained_until: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ExecutionRun:
        d = _expect_dict(data, "execution_run")
        return cls(
            run_id=_req_str(d, "run_id"),
            tenant_id=_opt_str(d, "tenant_id"),
            agent_id=_opt_str(d, "agent_id"),
            plane=_opt_str(d, "plane"),
            actor=_opt_str(d, "actor"),
            subject=_opt_str(d, "subject"),
            aiplex_instance_id=_opt_str(d, "aiplex_instance_id"),
            status=_opt_str(d, "status"),
            started_at=_opt_str(d, "started_at"),
            ended_at=_opt_str(d, "ended_at"),
            decisions_count=_opt_int(d, "decisions_count"),
            effects_count=_opt_int(d, "effects_count"),
            unknown_effects=_opt_int(d, "unknown_effects"),
            obligations=_opt_int(d, "obligations"),
            policy_violations=_opt_int(d, "policy_violations"),
            budget_usd_charged=_opt_float(d, "budget_usd_charged"),
            budget_charged=Cost.from_wire(d["budget_charged"])
            if d.get("budget_charged") is not None
            else None,
            compacted=_opt_bool(d, "compacted"),
            compacted_at=_opt_str(d, "compacted_at"),
            retained_until=_opt_str(d, "retained_until"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class RunsPage:
    runs: list[ExecutionRun] = _list_field()
    scanned: int | None = None
    truncated: bool | None = None
    next_cursor: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> RunsPage:
        d = _expect_dict(data, "runs_page")
        return cls(
            runs=_opt_list(d, "runs", ExecutionRun),
            scanned=_opt_int(d, "scanned"),
            truncated=_opt_bool(d, "truncated"),
            next_cursor=_clean_cursor(d),
            raw=dict(d),
        )


@dataclass(frozen=True)
class RunsHealth:
    last_ingest_at: str | None = None
    has_runs: bool | None = None
    tape_instances_count: int | None = None
    operator_actions_available: bool | None = None
    now: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> RunsHealth:
        d = _expect_dict(data, "runs_health")
        return cls(
            last_ingest_at=_opt_str(d, "last_ingest_at"),
            has_runs=_opt_bool(d, "has_runs"),
            tape_instances_count=_opt_int(d, "tape_instances_count"),
            operator_actions_available=_opt_bool(d, "operator_actions_available"),
            now=_opt_str(d, "now"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ExecutionEvent:
    run_id: str
    seq: int | None = None
    tenant_id: str | None = None
    agent_id: str | None = None
    plane: str | None = None
    actor: str | None = None
    subject: str | None = None
    aiplex_instance_id: str | None = None
    kind: str | None = None
    scope: str | None = None
    tool: str | None = None
    timestamp: str | None = None
    payload_json: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ExecutionEvent:
        d = _expect_dict(data, "execution_event")
        return cls(
            run_id=_req_str(d, "run_id"),
            seq=_opt_int(d, "seq"),
            tenant_id=_opt_str(d, "tenant_id"),
            agent_id=_opt_str(d, "agent_id"),
            plane=_opt_str(d, "plane"),
            actor=_opt_str(d, "actor"),
            subject=_opt_str(d, "subject"),
            aiplex_instance_id=_opt_str(d, "aiplex_instance_id"),
            kind=_opt_str(d, "kind"),
            scope=_opt_str(d, "scope"),
            tool=_opt_str(d, "tool"),
            timestamp=_opt_str(d, "timestamp"),
            payload_json=_opt_str(d, "payload_json"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class OperatorAudit:
    id: str
    run_id: str | None = None
    action: str | None = None
    actor: str | None = None
    at: str | None = None
    reason: str | None = None
    gate_name: str | None = None
    resolution: str | None = None
    status: str | None = None
    error: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> OperatorAudit:
        d = _expect_dict(data, "operator_audit")
        return cls(
            id=_req_str(d, "id"),
            run_id=_opt_str(d, "run_id"),
            action=_opt_str(d, "action"),
            actor=_opt_str(d, "actor"),
            at=_opt_str(d, "at"),
            reason=_opt_str(d, "reason"),
            gate_name=_opt_str(d, "gate_name"),
            resolution=_opt_str(d, "resolution"),
            status=_opt_str(d, "status"),
            error=_opt_str(d, "error"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class Delegation:
    id: str
    reported_by: str | None = None
    reported_at: str | None = None
    updated_by: str | None = None
    updated_at: str | None = None
    caller_agent_id: str | None = None
    callee_agent_id: str | None = None
    caller_instance_id: str | None = None
    callee_instance_id: str | None = None
    task_type: str | None = None
    status: str | None = None
    user_id: str | None = None
    started_at: str | None = None
    completed_at: str | None = None
    duration_ms: int | None = None
    error: str | None = None
    parent_id: str | None = None
    trace_id: str | None = None
    span_id: str | None = None
    parent_span_id: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> Delegation:
        d = _expect_dict(data, "delegation")
        return cls(
            id=_req_str(d, "id"),
            reported_by=_opt_str(d, "reported_by"),
            reported_at=_opt_str(d, "reported_at"),
            updated_by=_opt_str(d, "updated_by"),
            updated_at=_opt_str(d, "updated_at"),
            caller_agent_id=_opt_str(d, "caller_agent_id"),
            callee_agent_id=_opt_str(d, "callee_agent_id"),
            caller_instance_id=_opt_str(d, "caller_instance_id"),
            callee_instance_id=_opt_str(d, "callee_instance_id"),
            task_type=_opt_str(d, "task_type"),
            status=_opt_str(d, "status"),
            user_id=_opt_str(d, "user_id"),
            started_at=_opt_str(d, "started_at"),
            completed_at=_opt_str(d, "completed_at"),
            duration_ms=_opt_int(d, "duration_ms"),
            error=_opt_str(d, "error"),
            parent_id=_opt_str(d, "parent_id"),
            trace_id=_opt_str(d, "trace_id"),
            span_id=_opt_str(d, "span_id"),
            parent_span_id=_opt_str(d, "parent_span_id"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class DelegationChain:
    root: Delegation | None = None
    children: list[DelegationChain] = _list_field()
    depth: int | None = None
    total_duration_ms: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> DelegationChain:
        d = _expect_dict(data, "delegation_chain")
        return cls(
            root=Delegation.from_wire(d["root"]) if d.get("root") is not None else None,
            children=_opt_list(d, "children", DelegationChain),
            depth=_opt_int(d, "depth"),
            total_duration_ms=_opt_int(d, "total_duration_ms"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class DelegationsPage:
    delegations: list[Delegation] = _list_field()
    next_cursor: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> DelegationsPage:
        d = _expect_dict(data, "delegations_page")
        return cls(
            delegations=_opt_list(d, "delegations", Delegation),
            next_cursor=_clean_cursor(d),
            raw=dict(d),
        )


@dataclass(frozen=True)
class RecordDelegationRequest(_WireModel):
    id: str | None = None
    caller_agent_id: str | None = None
    callee_agent_id: str | None = None
    caller_instance_id: str | None = None
    callee_instance_id: str | None = None
    task_type: str | None = None
    status: str | None = None
    user_id: str | None = None
    started_at: str | None = None
    completed_at: str | None = None
    duration_ms: int | None = None
    error: str | None = None
    parent_id: str | None = None
    trace_id: str | None = None
    span_id: str | None = None
    parent_span_id: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "caller_agent_id": ("caller_agent_id", "str"),
        "callee_agent_id": ("callee_agent_id", "str"),
        "caller_instance_id": ("caller_instance_id", "str"),
        "callee_instance_id": ("callee_instance_id", "str"),
        "task_type": ("task_type", "str"),
        "status": ("status", "str"),
        "user_id": ("user_id", "str"),
        "started_at": ("started_at", "optional_timestamp"),
        "completed_at": ("completed_at", "optional_timestamp"),
        "duration_ms": ("duration_ms", "int"),
        "error": ("error", "str"),
        "parent_id": ("parent_id", "str"),
        "trace_id": ("trace_id", "str"),
        "span_id": ("span_id", "str"),
        "parent_span_id": ("parent_span_id", "str"),
    }


@dataclass(frozen=True)
class UpdateDelegationRequest:
    status: str
    error: str | None = None

    def to_wire(self) -> dict[str, Any]:
        status = self.status.strip() if isinstance(self.status, str) else ""
        if status not in {s.value for s in DelegationStatus}:
            raise ValueError(f"invalid delegation status: {self.status!r}")
        out: dict[str, Any] = {"status": status}
        if self.error is not None:
            out["error"] = self.error
        return out


# ---------------------------------------------------------------------------
# Skills & Shared Skills
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class SkillServerSummary:
    instance_id: str
    name: str | None = None
    url: str | None = None
    skill_bundle: str | None = None
    skills: list[str] = _list_field()
    status: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SkillServerSummary:
        d = _expect_dict(data, "skill_server_summary")
        return cls(
            instance_id=_req_str(d, "instance_id"),
            name=_opt_str(d, "name"),
            url=_opt_str(d, "url"),
            skill_bundle=_opt_str(d, "skill_bundle"),
            skills=_str_list(d, "skills"),
            status=_opt_str(d, "status"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class SkillInvocation:
    id: str
    reported_by: str | None = None
    reported_at: str | None = None
    agent_id: str | None = None
    instance_id: str | None = None
    skill_name: str | None = None
    user_id: str | None = None
    status: str | None = None
    started_at: str | None = None
    duration_ms: int | None = None
    error: str | None = None
    trace_id: str | None = None
    span_id: str | None = None
    parent_span_id: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SkillInvocation:
        d = _expect_dict(data, "skill_invocation")
        return cls(
            id=_req_str(d, "id"),
            reported_by=_opt_str(d, "reported_by"),
            reported_at=_opt_str(d, "reported_at"),
            agent_id=_opt_str(d, "agent_id"),
            instance_id=_opt_str(d, "instance_id"),
            skill_name=_opt_str(d, "skill_name"),
            user_id=_opt_str(d, "user_id"),
            status=_opt_str(d, "status"),
            started_at=_opt_str(d, "started_at"),
            duration_ms=_opt_int(d, "duration_ms"),
            error=_opt_str(d, "error"),
            trace_id=_opt_str(d, "trace_id"),
            span_id=_opt_str(d, "span_id"),
            parent_span_id=_opt_str(d, "parent_span_id"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class RecordSkillInvocationRequest(_WireModel):
    agent_id: str | None = None
    instance_id: str | None = None
    skill_name: str | None = None
    user_id: str | None = None
    status: str | None = None
    started_at: str | None = None
    duration_ms: int | None = None
    error: str | None = None
    trace_id: str | None = None
    span_id: str | None = None
    parent_span_id: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "agent_id": ("agent_id", "str"),
        "instance_id": ("instance_id", "str"),
        "skill_name": ("skill_name", "str"),
        "user_id": ("user_id", "str"),
        "status": ("status", "str"),
        "started_at": ("started_at", "optional_timestamp"),
        "duration_ms": ("duration_ms", "int"),
        "error": ("error", "str"),
        "trace_id": ("trace_id", "str"),
        "span_id": ("span_id", "str"),
        "parent_span_id": ("parent_span_id", "str"),
    }


@dataclass(frozen=True)
class SkillFile(_WireModel):
    path: str | None = None
    content: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"path": ("path", "str"), "content": ("content", "str")}


@dataclass(frozen=True)
class SkillVersionSummary:
    version: str | None = None
    digest: str | None = None
    size_bytes: int | None = None
    file_count: int | None = None
    published_by: str | None = None
    published_at: str | None = None
    notes: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SkillVersionSummary:
        d = _expect_dict(data, "skill_version_summary")
        return cls(
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            size_bytes=_opt_int(d, "size_bytes"),
            file_count=_opt_int(d, "file_count"),
            published_by=_opt_str(d, "published_by"),
            published_at=_opt_str(d, "published_at"),
            notes=_opt_str(d, "notes"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class SkillVersion:
    skill_id: str | None = None
    tenant_id: str | None = None
    version: str | None = None
    digest: str | None = None
    files: list[SkillFile] = _list_field()
    size_bytes: int | None = None
    notes: str | None = None
    provenance: ResourceProvenance | None = None
    revision: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SkillVersion:
        d = _expect_dict(data, "skill_version")
        return cls(
            skill_id=_opt_str(d, "skill_id"),
            tenant_id=_opt_str(d, "tenant_id"),
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            files=_opt_list(d, "files", SkillFile),
            size_bytes=_opt_int(d, "size_bytes"),
            notes=_opt_str(d, "notes"),
            provenance=ResourceProvenance.from_wire(d["provenance"])
            if d.get("provenance") is not None
            else None,
            revision=_opt_int(d, "revision"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class SharedSkill:
    id: str
    tenant_id: str | None = None
    name: str | None = None
    description: str | None = None
    tags: dict[str, str] = _map_field()
    owner: ResourceOwner | None = None
    visibility: str | None = None
    grants: list[ResourceGrant] = _list_field()
    provenance: ResourceProvenance | None = None
    latest_version: str | None = None
    latest_digest: str | None = None
    versions: list[SkillVersionSummary] = _list_field()
    revision: int | None = None
    updated_at: str | None = None
    version: str | None = None
    digest: str | None = None
    trust: TrustSummary | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SharedSkill:
        d = _expect_dict(data, "shared_skill")
        return cls(
            id=_req_str(d, "id"),
            tenant_id=_opt_str(d, "tenant_id"),
            name=_opt_str(d, "name"),
            description=_opt_str(d, "description"),
            tags=_str_dict(d, "tags"),
            owner=ResourceOwner.from_wire(d["owner"]) if d.get("owner") is not None else None,
            visibility=_opt_str(d, "visibility"),
            grants=_opt_list(d, "grants", ResourceGrant),
            provenance=ResourceProvenance.from_wire(d["provenance"])
            if d.get("provenance") is not None
            else None,
            latest_version=_opt_str(d, "latest_version"),
            latest_digest=_opt_str(d, "latest_digest"),
            versions=_opt_list(d, "versions", SkillVersionSummary),
            revision=_opt_int(d, "revision"),
            updated_at=_opt_str(d, "updated_at"),
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            trust=TrustSummary.from_wire(d["trust"]) if d.get("trust") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class SharedSkillPublishResult:
    skill: SharedSkill | None = None
    version: str | None = None
    digest: str | None = None
    published_version: SkillVersion | None = None
    trust: TrustSummary | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SharedSkillPublishResult:
        d = _expect_dict(data, "shared_skill_publish_result")
        skill = SharedSkill.from_wire(d) if isinstance(d.get("id"), str) else None
        return cls(
            skill=skill,
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            published_version=SkillVersion.from_wire(d["published_version"])
            if d.get("published_version") is not None
            else None,
            trust=TrustSummary.from_wire(d["trust"]) if d.get("trust") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class SharedSkillBundle:
    id: str
    name: str | None = None
    description: str | None = None
    version: str | None = None
    digest: str | None = None
    visibility: str | None = None
    owner: ResourceOwner | None = None
    provenance: ResourceProvenance | None = None
    trust: TrustSummary | None = None
    request_id: str | None = None
    files: list[SkillFile] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SharedSkillBundle:
        d = _expect_dict(data, "shared_skill_bundle")
        return cls(
            id=_req_str(d, "id"),
            name=_opt_str(d, "name"),
            description=_opt_str(d, "description"),
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            visibility=_opt_str(d, "visibility"),
            owner=ResourceOwner.from_wire(d["owner"]) if d.get("owner") is not None else None,
            provenance=ResourceProvenance.from_wire(d["provenance"])
            if d.get("provenance") is not None
            else None,
            trust=TrustSummary.from_wire(d["trust"]) if d.get("trust") is not None else None,
            request_id=_opt_str(d, "request_id"),
            files=_opt_list(d, "files", SkillFile),
            raw=dict(d),
        )


# ---------------------------------------------------------------------------
# Shared Agents & Open A2A Gateway
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class AgentSkillPin(_WireModel):
    skill_id: str | None = None
    version: str | None = None
    digest: str | None = None
    min_trust_tier: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "skill_id": ("skill_id", "str"),
        "version": ("version", "str"),
        "digest": ("digest", "str"),
        "min_trust_tier": ("min_trust_tier", "str"),
    }


@dataclass(frozen=True)
class AgentDelegationPin(_WireModel):
    agent_id: str | None = None
    digest: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"agent_id": ("agent_id", "str"), "digest": ("digest", "str")}


@dataclass(frozen=True)
class AgentDelegationSpec(_WireModel):
    children: list[AgentDelegationPin] = _list_field()
    max_cost_usd: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "children": ("children", [AgentDelegationPin]),
        "max_cost_usd": ("max_cost_usd", "str"),
    }


@dataclass(frozen=True)
class SharedAgentSpec(_WireModel):
    name: str | None = None
    description: str | None = None
    instructions: str | None = None
    model: str | None = None
    access_point_id: str | None = None
    delegate_connection_id: str | None = None
    delegation: AgentDelegationSpec | None = None
    skill_refs: list[AgentSkillPin] = _list_field()
    tool_refs: list[str] = _list_field()
    subagent_refs: list[str] = _list_field()
    max_tokens: int | None = None
    temperature: float | None = None
    input_schema: dict[str, Any] | None = None
    output_schema: dict[str, Any] | None = None
    tags: dict[str, str] = _map_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "name": ("name", "str"),
        "description": ("description", "str"),
        "instructions": ("instructions", "str"),
        "model": ("model", "str"),
        "access_point_id": ("access_point_id", "str"),
        "delegate_connection_id": ("delegate_connection_id", "str"),
        "delegation": ("delegation", AgentDelegationSpec),
        "skill_refs": ("skill_refs", [AgentSkillPin]),
        "tool_refs": ("tool_refs", "strs"),
        "subagent_refs": ("subagent_refs", "strs"),
        "max_tokens": ("max_tokens", "int"),
        "temperature": ("temperature", "float"),
        "input_schema": ("input_schema", "dict"),
        "output_schema": ("output_schema", "dict"),
        "tags": ("tags", "str_map"),
    }


@dataclass(frozen=True)
class SharedAgentVersionSummary:
    version: str | None = None
    digest: str | None = None
    published_by: str | None = None
    published_at: str | None = None
    notes: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SharedAgentVersionSummary:
        d = _expect_dict(data, "shared_agent_version_summary")
        return cls(
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            published_by=_opt_str(d, "published_by"),
            published_at=_opt_str(d, "published_at"),
            notes=_opt_str(d, "notes"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class SharedAgent:
    id: str
    tenant_id: str | None = None
    name: str | None = None
    description: str | None = None
    tags: dict[str, str] = _map_field()
    owner: ResourceOwner | None = None
    visibility: str | None = None
    grants: list[ResourceGrant] = _list_field()
    provenance: ResourceProvenance | None = None
    latest_version: str | None = None
    latest_digest: str | None = None
    versions: list[SharedAgentVersionSummary] = _list_field()
    revision: int | None = None
    updated_at: str | None = None
    version: str | None = None
    digest: str | None = None
    spec: SharedAgentSpec | None = None
    trust: TrustSummary | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SharedAgent:
        d = _expect_dict(data, "shared_agent")
        return cls(
            id=_req_str(d, "id"),
            tenant_id=_opt_str(d, "tenant_id"),
            name=_opt_str(d, "name"),
            description=_opt_str(d, "description"),
            tags=_str_dict(d, "tags"),
            owner=ResourceOwner.from_wire(d["owner"]) if d.get("owner") is not None else None,
            visibility=_opt_str(d, "visibility"),
            grants=_opt_list(d, "grants", ResourceGrant),
            provenance=ResourceProvenance.from_wire(d["provenance"])
            if d.get("provenance") is not None
            else None,
            latest_version=_opt_str(d, "latest_version"),
            latest_digest=_opt_str(d, "latest_digest"),
            versions=_opt_list(d, "versions", SharedAgentVersionSummary),
            revision=_opt_int(d, "revision"),
            updated_at=_opt_str(d, "updated_at"),
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            spec=SharedAgentSpec.from_wire(d["spec"]) if d.get("spec") is not None else None,
            trust=TrustSummary.from_wire(d["trust"]) if d.get("trust") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class SharedAgentVersion:
    agent_id: str | None = None
    tenant_id: str | None = None
    version: str | None = None
    digest: str | None = None
    spec: SharedAgentSpec | None = None
    notes: str | None = None
    provenance: ResourceProvenance | None = None
    revision: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SharedAgentVersion:
        d = _expect_dict(data, "shared_agent_version")
        return cls(
            agent_id=_opt_str(d, "agent_id"),
            tenant_id=_opt_str(d, "tenant_id"),
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            spec=SharedAgentSpec.from_wire(d["spec"]) if d.get("spec") is not None else None,
            notes=_opt_str(d, "notes"),
            provenance=ResourceProvenance.from_wire(d["provenance"])
            if d.get("provenance") is not None
            else None,
            revision=_opt_int(d, "revision"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class SharedAgentPublishResult:
    agent: SharedAgent | None = None
    version: str | None = None
    digest: str | None = None
    published_version: SharedAgentVersion | None = None
    trust: TrustSummary | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SharedAgentPublishResult:
        d = _expect_dict(data, "shared_agent_publish_result")
        agent = SharedAgent.from_wire(d) if isinstance(d.get("id"), str) else None
        return cls(
            agent=agent,
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            published_version=SharedAgentVersion.from_wire(d["published_version"])
            if d.get("published_version") is not None
            else None,
            trust=TrustSummary.from_wire(d["trust"]) if d.get("trust") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class SharedAgentInvokeInput:
    input: str | None = None
    messages: list[dict[str, Any]] = _list_field()
    operation: str | None = None
    payload: Any = None
    session_id: str | None = None
    version: str | None = None
    digest: str | None = None
    access_point: str | None = None
    client_request_id: str | None = None
    tags: dict[str, str] | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.input is not None:
            out["input"] = self.input
        if self.messages:
            out["messages"] = _serialize_wire_value(self.messages)
        if self.operation is not None:
            out["operation"] = self.operation
        if self.payload is not None:
            out["payload"] = _serialize_wire_value(self.payload)
        if self.session_id is not None:
            out["session_id"] = self.session_id
        if self.version is not None:
            out["version"] = self.version
        if self.digest is not None:
            out["digest"] = self.digest
        return out


@dataclass(frozen=True)
class ChildInvocation:
    agent_id: str | None = None
    digest: str | None = None
    request_id: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ChildInvocation:
        d = _expect_dict(data, "child_invocation")
        return cls(
            agent_id=_opt_str(d, "agent_id"),
            digest=_opt_str(d, "digest"),
            request_id=_opt_str(d, "request_id"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class SharedAgentInvokeResult:
    agent_id: str | None = None
    version: str | None = None
    digest: str | None = None
    request_id: str | None = None
    model: str | None = None
    delegate_connection_id: str | None = None
    skill_digests: dict[str, str] = _map_field()
    output: str | None = None
    response: Any = None
    root_request_id: str | None = None
    delegation_run_id: str | None = None
    children: list[ChildInvocation] = _list_field()
    trust: TrustSummary | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SharedAgentInvokeResult:
        d = _expect_dict(data, "shared_agent_invoke_result")
        return cls(
            agent_id=_opt_str(d, "agent_id"),
            version=_opt_str(d, "version"),
            digest=_opt_str(d, "digest"),
            request_id=_opt_str(d, "request_id"),
            model=_opt_str(d, "model"),
            delegate_connection_id=_opt_str(d, "delegate_connection_id"),
            skill_digests=_str_dict(d, "skill_digests"),
            output=_opt_str(d, "output"),
            response=copy.deepcopy(d.get("response")),
            root_request_id=_opt_str(d, "root_request_id"),
            delegation_run_id=_opt_str(d, "delegation_run_id"),
            children=_opt_list(d, "children", ChildInvocation),
            trust=TrustSummary.from_wire(d["trust"]) if d.get("trust") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class AccessPointAgentsDiscovery:
    access_point_id: str | None = None
    agents: list[dict[str, Any]] = _list_field()
    shared_agents: list[SharedAgent] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AccessPointAgentsDiscovery:
        d = _expect_dict(data, "access_point_agents_discovery")
        return cls(
            access_point_id=_opt_str(d, "access_point_id"),
            agents=_dict_list(d, "agents"),
            shared_agents=_opt_list(d, "shared_agents", SharedAgent),
            raw=dict(d),
        )


@dataclass(frozen=True)
class AgentConnectionSharesResult:
    connection_id: str | None = None
    tenant_id: str | None = None
    owner: ResourceOwner | None = None
    visibility: str | None = None
    grants: list[ResourceGrant] = _list_field()
    revision: int | None = None
    trust: TrustSummary | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AgentConnectionSharesResult:
        d = _expect_dict(data, "agent_connection_shares_result")
        return cls(
            connection_id=_opt_str(d, "connection_id"),
            tenant_id=_opt_str(d, "tenant_id"),
            owner=ResourceOwner.from_wire(d["owner"]) if d.get("owner") is not None else None,
            visibility=_opt_str(d, "visibility"),
            grants=_opt_list(d, "grants", ResourceGrant),
            revision=_opt_int(d, "revision"),
            trust=TrustSummary.from_wire(d["trust"]) if d.get("trust") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class GatewayAgentCapabilities:
    streaming: bool | None = None
    push_notifications: bool | None = None
    state_transition_history: bool | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> GatewayAgentCapabilities:
        d = _expect_dict(data, "gateway_agent_capabilities")
        return cls(
            streaming=_opt_bool(d, "streaming"),
            push_notifications=_opt_bool(d, "pushNotifications")
            if "pushNotifications" in d
            else _opt_bool(d, "push_notifications"),
            state_transition_history=_opt_bool(d, "stateTransitionHistory")
            if "stateTransitionHistory" in d
            else _opt_bool(d, "state_transition_history"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class GatewayAgentSkill:
    id: str | None = None
    name: str | None = None
    description: str | None = None
    tags: list[str] = _list_field()
    examples: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> GatewayAgentSkill:
        d = _expect_dict(data, "gateway_agent_skill")
        return cls(
            id=_opt_str(d, "id"),
            name=_opt_str(d, "name"),
            description=_opt_str(d, "description"),
            tags=_str_list(d, "tags"),
            examples=_str_list(d, "examples"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class GatewayAgentCard:
    name: str | None = None
    description: str | None = None
    url: str | None = None
    version: str | None = None
    capabilities: GatewayAgentCapabilities | None = None
    skills: list[GatewayAgentSkill] = _list_field()
    default_input_modes: list[str] = _list_field()
    default_output_modes: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> GatewayAgentCard:
        d = _expect_dict(data, "gateway_agent_card")
        return cls(
            name=_opt_str(d, "name"),
            description=_opt_str(d, "description"),
            url=_opt_str(d, "url"),
            version=_opt_str(d, "version"),
            capabilities=GatewayAgentCapabilities.from_wire(d["capabilities"])
            if d.get("capabilities") is not None
            else None,
            skills=_opt_list(d, "skills", GatewayAgentSkill),
            default_input_modes=_str_list(d, "defaultInputModes"),
            default_output_modes=_str_list(d, "defaultOutputModes"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class A2AGatewayRPCError:
    code: int
    message: str
    data: Any = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> A2AGatewayRPCError:
        d = _expect_dict(data, "a2a_gateway_rpc_error")
        return cls(
            code=_req_int(d, "code"),
            message=_req_str(d, "message"),
            data=copy.deepcopy(d.get("data")),
            raw=dict(d),
        )


@dataclass(frozen=True)
class A2AGatewayRPCResponse:
    jsonrpc: str
    id: Any = None
    result: Any = None
    error: A2AGatewayRPCError | None = None
    request_id: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any, *, request_id: str | None = None) -> A2AGatewayRPCResponse:
        d = _expect_dict(data, "a2a_gateway_rpc_response")
        return cls(
            jsonrpc=_opt_str(d, "jsonrpc") or "2.0",
            id=copy.deepcopy(d.get("id")),
            result=copy.deepcopy(d.get("result")),
            error=A2AGatewayRPCError.from_wire(d["error"]) if d.get("error") is not None else None,
            request_id=request_id,
            raw=dict(d),
        )


# ---------------------------------------------------------------------------
# Audit & Alerts
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class AuditEvent:
    id: str
    timestamp: str | None = None
    tenant_id: str | None = None
    principal_id: str | None = None
    actor_id: str | None = None
    method: str | None = None
    path: str | None = None
    action: str | None = None
    resource_kind: str | None = None
    resource_id: str | None = None
    status_code: int | None = None
    duration_ms: int | None = None
    request_id: str | None = None
    trace_id: str | None = None
    summary: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AuditEvent:
        d = _expect_dict(data, "audit_event")
        return cls(
            id=_req_str(d, "id"),
            timestamp=_opt_str(d, "timestamp"),
            tenant_id=_opt_str(d, "tenant_id"),
            principal_id=_opt_str(d, "principal_id"),
            actor_id=_opt_str(d, "actor_id"),
            method=_opt_str(d, "method"),
            path=_opt_str(d, "path"),
            action=_opt_str(d, "action"),
            resource_kind=_opt_str(d, "resource_kind"),
            resource_id=_opt_str(d, "resource_id"),
            status_code=_opt_int(d, "status_code"),
            duration_ms=_opt_int(d, "duration_ms"),
            request_id=_opt_str(d, "request_id"),
            trace_id=_opt_str(d, "trace_id"),
            summary=_opt_str(d, "summary"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class AuditPage:
    events: list[AuditEvent] = _list_field()
    next_cursor: str | None = None
    total: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AuditPage:
        d = _expect_dict(data, "audit_page")
        return cls(
            events=_opt_list(d, "events", AuditEvent),
            next_cursor=_clean_cursor(d),
            total=_opt_int(d, "total"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class AuditExportTrailer:
    export_status: str
    events: int | None = None
    next_cursor: str | None = None
    error: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AuditExportTrailer:
        d = _expect_dict(data, "audit_export_trailer")
        return cls(
            export_status=_req_str(d, "export_status"),
            events=_opt_int(d, "events"),
            next_cursor=_clean_cursor(d),
            error=_opt_str(d, "error"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class AuditExportResult:
    events: list[AuditEvent] = _list_field()
    trailer: AuditExportTrailer | None = None
    next_cursor: str | None = None
    truncated: bool = False


@dataclass(frozen=True)
class AlertEventType:
    """One alert a webhook can subscribe to."""

    type: str
    severities: list[str] = _list_field()
    description: str | None = None
    details: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AlertEventType:
        d = _expect_dict(data, "alert_event_type")
        return cls(
            type=_req_str(d, "type"),
            severities=_str_list(d, "severities"),
            description=_opt_str(d, "description"),
            details=_str_list(d, "details"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class AlertEventCatalog:
    events: list[str] = _list_field()
    formats: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()
    # Empty when the server is release 2.2 or earlier.
    event_types: list[AlertEventType] = _list_field()

    @classmethod
    def from_wire(cls, data: Any) -> AlertEventCatalog:
        d = _expect_dict(data, "alert_event_catalog")
        return cls(
            events=_str_list(d, "events"),
            formats=_str_list(d, "formats"),
            raw=dict(d),
            event_types=_opt_list(d, "event_types", AlertEventType),
        )


@dataclass(frozen=True)
class AlertWebhookSpec(_WireModel):
    id: str | None = None
    display_name: str | None = None
    enabled: bool | None = None
    format: str | None = None
    url: str | None = None
    signing_secret_ref: str | None = None
    events: list[str] = _list_field()
    budget_ids: list[str] = _list_field()
    timeout_ms: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "display_name": ("display_name", "str"),
        "enabled": ("enabled", "bool"),
        "format": ("format", "str"),
        "url": ("url", "str"),
        "signing_secret_ref": ("signing_secret_ref", "str"),
        "events": ("events", "strs"),
        "budget_ids": ("budget_ids", "strs"),
        "timeout_ms": ("timeout_ms", "int"),
    }


@dataclass(frozen=True)
class AlertWebhookRecord:
    id: str
    revision: int
    spec: AlertWebhookSpec | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AlertWebhookRecord:
        d = _expect_dict(data, "alert_webhook_record")
        return cls(
            id=_req_str(d, "id"),
            revision=_req_int(d, "revision"),
            spec=AlertWebhookSpec.from_wire(d["spec"]) if d.get("spec") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class AlertDeliveryResult:
    webhook_id: str | None = None
    event_id: str | None = None
    status_code: int | None = None
    delivered: bool | None = None
    duration_ms: int | None = None
    error: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AlertDeliveryResult:
        d = _expect_dict(data, "alert_delivery_result")
        return cls(
            webhook_id=_opt_str(d, "webhook_id"),
            event_id=_opt_str(d, "event_id"),
            status_code=_opt_int(d, "status_code"),
            delivered=_opt_bool(d, "delivered"),
            duration_ms=_opt_int(d, "duration_ms"),
            error=_opt_str(d, "error"),
            raw=dict(d),
        )


# ---------------------------------------------------------------------------
# Budget Adjustments & Top-Ups
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class BudgetAdjustmentEntry(_WireModel):
    id: str | None = None
    kind: str | None = None
    unit: str | None = None
    currency: str | None = None
    amount: str | None = None
    window_id: str | None = None
    model: str | None = None
    window_start: str | None = None
    expires_at: str | None = None
    reason: str | None = None
    granted_by: str | None = None
    created_at: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "kind": ("kind", "str"),
        "unit": ("unit", "str"),
        "currency": ("currency", "str"),
        "amount": ("amount", "str"),
        "window_id": ("window_id", "str"),
        "model": ("model", "str"),
        "window_start": ("window_start", "optional_timestamp"),
        "expires_at": ("expires_at", "optional_timestamp"),
        "reason": ("reason", "str"),
        "granted_by": ("granted_by", "str"),
        "created_at": ("created_at", "optional_timestamp"),
    }


@dataclass(frozen=True)
class BudgetAdjustment(_WireModel):
    id: str | None = None
    target_kind: str | None = None
    target_id: str | None = None
    scope_key: str | None = None
    principal_id: str | None = None
    entries: list[BudgetAdjustmentEntry] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "target_kind": ("target_kind", "str"),
        "target_id": ("target_id", "str"),
        "scope_key": ("scope_key", "str"),
        "principal_id": ("principal_id", "str"),
        "entries": ("entries", [BudgetAdjustmentEntry]),
    }


@dataclass(frozen=True)
class BudgetAdjustmentRecord:
    id: str
    revision: int
    tenant_id: str | None = None
    kind: str | None = None
    adjustment: BudgetAdjustment | None = None
    spec: dict[str, Any] | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> BudgetAdjustmentRecord:
        d = _expect_dict(data, "budget_adjustment_record")
        adj_raw = d.get("adjustment")
        spec_raw = d.get("spec")
        if adj_raw is None and isinstance(spec_raw, dict):
            adj_raw = spec_raw
        return cls(
            id=_req_str(d, "id"),
            revision=_req_int(d, "revision"),
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            adjustment=BudgetAdjustment.from_wire(adj_raw) if adj_raw is not None else None,
            spec=dict(spec_raw) if isinstance(spec_raw, dict) else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class BudgetTopUpRequest(_WireModel):
    scope_key: str | None = None
    entry_id: str | None = None
    amount: str | None = None
    unit: str | None = None
    currency: str | None = None
    model: str | None = None
    window_id: str | None = None
    window_start: str | None = None
    expires_at: str | None = None
    expires_in_seconds: int | None = None
    reason: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "scope_key": ("scope_key", "str"),
        "entry_id": ("entry_id", "str"),
        "amount": ("amount", "str"),
        "unit": ("unit", "str"),
        "currency": ("currency", "str"),
        "model": ("model", "str"),
        "window_id": ("window_id", "str"),
        "window_start": ("window_start", "optional_timestamp"),
        "expires_at": ("expires_at", "optional_timestamp"),
        "expires_in_seconds": ("expires_in_seconds", "int"),
        "reason": ("reason", "str"),
    }


@dataclass(frozen=True)
class VoidBudgetAdjustmentResult:
    deleted: bool
    record: BudgetAdjustmentRecord | None = None


# ---------------------------------------------------------------------------
# Price Catalog & Usage Backfill
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class PriceCatalogTier:
    above_input_tokens: int | None = None
    rates: PriceCatalogRates | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> PriceCatalogTier:
        d = _expect_dict(data, "price_catalog_tier")
        return cls(
            above_input_tokens=_opt_int(d, "above_input_tokens"),
            rates=PriceCatalogRates.from_wire(d["rates"]) if d.get("rates") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class PriceCatalogRates:
    input: str | None = None
    output: str | None = None
    cache_read: str | None = None
    cache_write: str | None = None
    cache_write_1h: str | None = None
    input_audio: str | None = None
    input_image: str | None = None
    input_video: str | None = None
    output_audio: str | None = None
    output_image: str | None = None
    tiers: list[PriceCatalogTier] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> PriceCatalogRates:
        d = _expect_dict(data, "price_catalog_rates")
        return cls(
            input=_opt_str(d, "input"),
            output=_opt_str(d, "output"),
            cache_read=_opt_str(d, "cache_read"),
            cache_write=_opt_str(d, "cache_write"),
            cache_write_1h=_opt_str(d, "cache_write_1h"),
            input_audio=_opt_str(d, "input_audio"),
            input_image=_opt_str(d, "input_image"),
            input_video=_opt_str(d, "input_video"),
            output_audio=_opt_str(d, "output_audio"),
            output_image=_opt_str(d, "output_image"),
            tiers=_opt_list(d, "tiers", PriceCatalogTier),
            raw=dict(d),
        )


@dataclass(frozen=True)
class PriceCatalogEntry:
    provider: str | None = None
    model: str | None = None
    mode: str | None = None
    context_window: int | None = None
    max_output_tokens: int | None = None
    source: str | None = None
    upstream: str | None = None
    per_mtok: PriceCatalogRates | None = None
    batch_per_mtok: PriceCatalogRates | None = None
    priority_per_mtok: PriceCatalogRates | None = None
    flex_per_mtok: PriceCatalogRates | None = None
    server_tools_per_call: dict[str, str] = _map_field()
    blocking: list[str] = _list_field()
    left_out: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> PriceCatalogEntry:
        d = _expect_dict(data, "price_catalog_entry")
        return cls(
            provider=_opt_str(d, "provider"),
            model=_opt_str(d, "model"),
            mode=_opt_str(d, "mode"),
            context_window=_opt_int(d, "context_window"),
            max_output_tokens=_opt_int(d, "max_output_tokens"),
            source=_opt_str(d, "source"),
            upstream=_opt_str(d, "upstream"),
            per_mtok=PriceCatalogRates.from_wire(d["per_mtok"]) if d.get("per_mtok") is not None else None,
            batch_per_mtok=PriceCatalogRates.from_wire(d["batch_per_mtok"])
            if d.get("batch_per_mtok") is not None
            else None,
            priority_per_mtok=PriceCatalogRates.from_wire(d["priority_per_mtok"])
            if d.get("priority_per_mtok") is not None
            else None,
            flex_per_mtok=PriceCatalogRates.from_wire(d["flex_per_mtok"])
            if d.get("flex_per_mtok") is not None
            else None,
            server_tools_per_call=_str_dict(d, "server_tools_per_call"),
            blocking=_str_list(d, "blocking"),
            left_out=_str_list(d, "left_out"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class PriceCatalogSearchResponse:
    source: str | None = None
    sources: list[str] = _list_field()
    providers: list[str] = _list_field()
    meta: dict[str, Any] = _map_field()
    total: int | None = None
    entries: list[PriceCatalogEntry] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> PriceCatalogSearchResponse:
        d = _expect_dict(data, "price_catalog_search_response")
        return cls(
            source=_opt_str(d, "source"),
            sources=_str_list(d, "sources"),
            providers=_str_list(d, "providers"),
            meta=_opt_dict(d, "meta") or {},
            total=_opt_int(d, "total"),
            entries=_opt_list(d, "entries", PriceCatalogEntry),
            raw=dict(d),
        )


@dataclass(frozen=True)
class PriceCatalogImportRequest(_WireModel):
    ids: list[str] = _list_field()
    source: str | None = None
    replace: bool = False
    accept_partial: bool = False
    reasoning_included: bool = False
    dry_run: bool = False
    discounts: list[dict[str, Any]] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "source": ("source", "str"),
        "ids": ("ids", "strs"),
        "replace": ("replace", "bool"),
        "accept_partial": ("accept_partial", "bool"),
        "reasoning_included": ("reasoning_included", "bool"),
        "dry_run": ("dry_run", "bool"),
        "discounts": ("discounts", "dicts"),
    }


@dataclass(frozen=True)
class PriceCatalogImportItemResult:
    catalog_id: str | None = None
    price_id: str | None = None
    action: str | None = None
    error: str | None = None
    warnings: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> PriceCatalogImportItemResult:
        d = _expect_dict(data, "price_catalog_import_item_result")
        return cls(
            catalog_id=_opt_str(d, "catalog_id"),
            price_id=_opt_str(d, "price_id"),
            action=_opt_str(d, "action"),
            error=_opt_str(d, "error"),
            warnings=_str_list(d, "warnings"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class PriceCatalogImportResponse:
    source: str | None = None
    dry_run: bool | None = None
    imported: int | None = None
    results: list[PriceCatalogImportItemResult] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> PriceCatalogImportResponse:
        d = _expect_dict(data, "price_catalog_import_response")
        return cls(
            source=_opt_str(d, "source"),
            dry_run=_opt_bool(d, "dry_run"),
            imported=_opt_int(d, "imported"),
            results=_opt_list(d, "results", PriceCatalogImportItemResult),
            raw=dict(d),
        )


@dataclass(frozen=True)
class UsageBackfillRequest(_WireModel):
    since: str | None = None
    until: str | None = None
    model_id: str | None = None
    provider: str | None = None
    dry_run: bool = False
    limit: int | None = None
    cursor: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "since": ("since", "optional_timestamp"),
        "until": ("until", "optional_timestamp"),
        "model_id": ("model_id", "str"),
        "provider": ("provider", "str"),
        "dry_run": ("dry_run", "bool"),
        "limit": ("limit", "int"),
        "cursor": ("cursor", "str"),
    }


@dataclass(frozen=True)
class UsageBackfillReasons:
    usage_not_final: int | None = None
    no_price: int | None = None
    changed: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> UsageBackfillReasons:
        d = _expect_dict(data, "usage_backfill_reasons")
        return cls(
            usage_not_final=_opt_int(d, "usage_not_final"),
            no_price=_opt_int(d, "no_price"),
            changed=_opt_int(d, "changed"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class UsageBackfillResult:
    scanned: int | None = None
    eligible: int | None = None
    updated: int | None = None
    skipped: UsageBackfillReasons | None = None
    totals: list[CostTotal] = _list_field()
    next_cursor: str | None = None
    dry_run: bool | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> UsageBackfillResult:
        d = _expect_dict(data, "usage_backfill_result")
        return cls(
            scanned=_opt_int(d, "scanned"),
            eligible=_opt_int(d, "eligible"),
            updated=_opt_int(d, "updated"),
            skipped=UsageBackfillReasons.from_wire(d["skipped"]) if d.get("skipped") is not None else None,
            totals=_cost_total_list(d, "totals"),
            next_cursor=_clean_cursor(d),
            dry_run=_opt_bool(d, "dry_run"),
            raw=dict(d),
        )


# ---------------------------------------------------------------------------
# Egress & Integrations
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class EgressEvaluateRequest:
    proxy_id: str
    destination_host: str
    destination_path: str
    method: str
    wire_format: str
    access_point_id: str | None = None
    model: str | None = None
    body: Any = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "proxy_id": self.proxy_id,
            "destination_host": self.destination_host,
            "destination_path": self.destination_path,
            "method": self.method,
            "wire_format": self.wire_format,
        }
        if self.access_point_id is not None:
            out["access_point_id"] = self.access_point_id
        if self.model is not None:
            out["model"] = self.model
        if self.body is not None:
            out["body"] = _serialize_wire_value(self.body)
        return out


@dataclass(frozen=True)
class EgressEvaluateResponse:
    decision: str | None = None
    reservation_id: str | None = None
    code: str | None = None
    message: str | None = None
    policy_id: str | None = None
    policy_rule: str | None = None
    audit_policy_rules: list[str] = _list_field()
    hook_decision: str | None = None
    budget_ids: list[str] = _list_field()
    retry_after_seconds: int | None = None
    observed_model: str | None = None
    observed_provider: str | None = None
    usage_unknown_hint: bool | None = None
    transformed_body: Any = None
    elevation_id: str | None = None
    www_authenticate: str | None = None
    self_service_top_up_url: str | None = None
    budget_id: str | None = None
    remaining: str | None = None
    reservation: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> EgressEvaluateResponse:
        d = _expect_dict(data, "egress_evaluate_response")
        return cls(
            decision=_opt_str(d, "decision"),
            reservation_id=_opt_str(d, "reservation_id"),
            code=_opt_str(d, "code"),
            message=_opt_str(d, "message"),
            policy_id=_opt_str(d, "policy_id"),
            policy_rule=_opt_str(d, "policy_rule"),
            audit_policy_rules=_str_list(d, "audit_policy_rules"),
            hook_decision=_opt_str(d, "hook_decision"),
            budget_ids=_str_list(d, "budget_ids"),
            retry_after_seconds=_opt_int(d, "retry_after_seconds"),
            observed_model=_opt_str(d, "observed_model"),
            observed_provider=_opt_str(d, "observed_provider"),
            usage_unknown_hint=_opt_bool(d, "usage_unknown_hint"),
            transformed_body=d.get("transformed_body"),
            elevation_id=_opt_str(d, "elevation_id"),
            www_authenticate=_opt_str(d, "www_authenticate"),
            self_service_top_up_url=_opt_str(d, "self_service_top_up_url"),
            budget_id=_opt_str(d, "budget_id"),
            remaining=_opt_str(d, "remaining"),
            reservation=_opt_str(d, "reservation"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class EgressSettleRequest:
    reservation_id: str
    http_status: int
    aborted: bool = False
    latency_ms: int | None = None
    response_content_type: str | None = None
    response_body: Any = None
    response_text: str | None = None
    observed_usage: dict[str, Any] | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "reservation_id": self.reservation_id,
            "http_status": self.http_status,
        }
        if self.aborted:
            out["aborted"] = True
        if self.latency_ms is not None:
            out["latency_ms"] = self.latency_ms
        if self.response_content_type is not None:
            out["response_content_type"] = self.response_content_type
        if self.response_body is not None:
            out["response_body"] = _serialize_wire_value(self.response_body)
        if self.response_text is not None:
            out["response_text"] = self.response_text
        if self.observed_usage is not None:
            out["observed_usage"] = _serialize_wire_value(self.observed_usage)
        return out


@dataclass(frozen=True)
class EgressSettleResponse:
    settled: bool | None = None
    decision: str | None = None
    ledger_record_id: str | None = None
    hook_decision: str | None = None
    unknown_exposure: bool | None = None
    code: str | None = None
    message: str | None = None
    transformed_body: Any = None
    transformed_text: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> EgressSettleResponse:
        d = _expect_dict(data, "egress_settle_response")
        return cls(
            settled=_opt_bool(d, "settled"),
            decision=_opt_str(d, "decision"),
            ledger_record_id=_opt_str(d, "ledger_record_id"),
            hook_decision=_opt_str(d, "hook_decision"),
            unknown_exposure=_opt_bool(d, "unknown_exposure"),
            code=_opt_str(d, "code"),
            message=_opt_str(d, "message"),
            transformed_body=d.get("transformed_body"),
            transformed_text=_opt_str(d, "transformed_text"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class SubsystemProbe:
    name: str | None = None
    healthy: bool | None = None
    status: str | None = None
    detail: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SubsystemProbe:
        d = _expect_dict(data, "subsystem_probe")
        return cls(
            name=_opt_str(d, "name"),
            healthy=_opt_bool(d, "healthy"),
            status=_opt_str(d, "status"),
            detail=_opt_str(d, "detail"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class PlatformPosture:
    storage_backend: str | None = None
    iap_enabled: bool | None = None
    otel_traces_exported: bool | None = None
    otel_metrics_exported: bool | None = None
    otel_logs_exported: bool | None = None
    development_mode: bool | None = None
    role_binding_pins_required: bool | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> PlatformPosture:
        d = _expect_dict(data, "platform_posture")
        return cls(
            storage_backend=_opt_str(d, "storage_backend"),
            iap_enabled=_opt_bool(d, "iap_enabled"),
            otel_traces_exported=_opt_bool(d, "otel_traces_exported"),
            otel_metrics_exported=_opt_bool(d, "otel_metrics_exported"),
            otel_logs_exported=_opt_bool(d, "otel_logs_exported"),
            development_mode=_opt_bool(d, "development_mode"),
            role_binding_pins_required=_opt_bool(d, "role_binding_pins_required"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class PlatformPostureReport:
    posture: PlatformPosture | None = None
    tenancy_mode: str | None = None
    enabled_modules: list[str] = _list_field()
    iap_audience_hint: str | None = None
    public_url: str | None = None
    license: str | None = None
    probes: list[SubsystemProbe] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> PlatformPostureReport:
        d = _expect_dict(data, "platform_posture_report")
        return cls(
            posture=PlatformPosture.from_wire(d["posture"]) if d.get("posture") is not None else None,
            tenancy_mode=_opt_str(d, "tenancy_mode"),
            enabled_modules=_str_list(d, "enabled_modules"),
            iap_audience_hint=_opt_str(d, "iap_audience_hint"),
            public_url=_opt_str(d, "public_url"),
            license=_opt_str(d, "license"),
            probes=_opt_list(d, "probes", SubsystemProbe),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ReadinessReport:
    status: str | None = None
    error: str | None = None
    probes: list[SubsystemProbe] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ReadinessReport:
        d = _expect_dict(data, "readiness_report")
        return cls(
            status=_opt_str(d, "status"),
            error=_opt_str(d, "error"),
            probes=_opt_list(d, "probes", SubsystemProbe),
            raw=dict(d),
        )


@dataclass(frozen=True)
class MDMCatalogItem:
    id: str | None = None
    label: str | None = None
    description: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MDMCatalogItem:
        d = _expect_dict(data, "mdm_catalog_item")
        return cls(
            id=_opt_str(d, "id"),
            label=_opt_str(d, "label"),
            description=_opt_str(d, "description"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class MDMCatalog:
    mdm_targets: list[MDMCatalogItem] = _list_field()
    oses: list[MDMCatalogItem] = _list_field()
    clients: list[MDMCatalogItem] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MDMCatalog:
        d = _expect_dict(data, "mdm_catalog")
        return cls(
            mdm_targets=_opt_list(d, "mdm_targets", MDMCatalogItem),
            oses=_opt_list(d, "oses", MDMCatalogItem),
            clients=_opt_list(d, "clients", MDMCatalogItem),
            raw=dict(d),
        )


@dataclass(frozen=True)
class MDMArtifact:
    path: str | None = None
    target_path: str | None = None
    format: str | None = None
    description: str | None = None
    content: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MDMArtifact:
        d = _expect_dict(data, "mdm_artifact")
        return cls(
            path=_opt_str(d, "path"),
            target_path=_opt_str(d, "target_path"),
            format=_opt_str(d, "format"),
            description=_opt_str(d, "description"),
            content=_opt_str(d, "content"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class MDMBundle:
    access_point_id: str | None = None
    mdm_target: str | None = None
    os: str | None = None
    clients: list[str] = _list_field()
    artifacts: list[MDMArtifact] = _list_field()
    warnings: list[str] = _list_field()
    next_steps: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MDMBundle:
        d = _expect_dict(data, "mdm_bundle")
        return cls(
            access_point_id=_opt_str(d, "access_point_id"),
            mdm_target=_opt_str(d, "mdm_target"),
            os=_opt_str(d, "os"),
            clients=_str_list(d, "clients"),
            artifacts=_opt_list(d, "artifacts", MDMArtifact),
            warnings=_str_list(d, "warnings"),
            next_steps=_str_list(d, "next_steps"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class MDMRenderRequest(_WireModel):
    access_point_id: str | None = None
    base_url: str | None = None
    mdm_target: str | None = None
    os: str | None = None
    clients: list[str] = _list_field()
    context_name: str | None = None
    organization: str | None = None
    default_model: str | None = None
    model_discovery: str | None = None
    group: str | None = None
    group_source: str | None = None
    allowed_models: list[str] = _list_field()
    pinned_client_models: list[str] = _list_field()
    token_proxy_addr: str | None = None
    previous_enrollment: dict[str, Any] | None = None
    browser_policy: dict[str, Any] | None = None
    guardrails: dict[str, Any] = _map_field()
    model_tiers: dict[str, Any] | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "previous_enrollment": ("previous_enrollment", "dict"),
        "browser_policy": ("browser_policy", "dict"),
        "access_point_id": ("access_point_id", "str"),
        "base_url": ("base_url", "str"),
        "context_name": ("context_name", "str"),
        "organization": ("organization", "str"),
        "mdm_target": ("mdm_target", "str"),
        "os": ("os", "str"),
        "clients": ("clients", "strs"),
        "default_model": ("default_model", "str"),
        "model_discovery": ("model_discovery", "str"),
        "group": ("group", "str"),
        "group_source": ("group_source", "str"),
        "allowed_models": ("allowed_models", "strs"),
        "pinned_client_models": ("pinned_client_models", "strs"),
        "token_proxy_addr": ("token_proxy_addr", "str"),
        "guardrails": ("guardrails", "dict"),
        "model_tiers": ("model_tiers", "dict"),
    }


@dataclass(frozen=True)
class EnvoyLiteArtifact:
    path: str | None = None
    format: str | None = None
    description: str | None = None
    content: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> EnvoyLiteArtifact:
        d = _expect_dict(data, "envoy_lite_artifact")
        return cls(
            path=_opt_str(d, "path"),
            format=_opt_str(d, "format"),
            description=_opt_str(d, "description"),
            content=_opt_str(d, "content"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class EnvoyLiteRequest(_WireModel):
    name: str | None = None
    mode: str | None = None
    aiplex_upstream: str | None = None
    listen_port: int | None = None
    admin_port: int | None = None
    authz_mode: str | None = None
    authz_upstream: str | None = None
    enable_iap: bool = False
    iap_audience: str | None = None
    enable_otlp: bool = False
    otlp_endpoint: str | None = None
    access_point_id: str | None = None
    namespace: str | None = None
    gateway_class_name: str | None = None
    require_access_point: bool = False
    allow_egress_callout: bool = False
    browser_origins: list[str] = _list_field()
    external_processing: dict[str, Any] | None = None
    egress_proxy: dict[str, Any] | None = None
    limits: dict[str, Any] | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "name": ("name", "str"),
        "mode": ("mode", "str"),
        "listen_port": ("listen_port", "int"),
        "admin_port": ("admin_port", "int"),
        "aiplex_upstream": ("aiplex_upstream", "str"),
        "authz_mode": ("authz_mode", "str"),
        "authz_upstream": ("authz_upstream", "str"),
        "enable_iap": ("enable_iap", "bool"),
        "iap_audience": ("iap_audience", "str"),
        "enable_otlp": ("enable_otlp", "bool"),
        "otlp_endpoint": ("otlp_endpoint", "str"),
        "access_point_id": ("access_point_id", "str"),
        "namespace": ("namespace", "str"),
        "gateway_class_name": ("gateway_class_name", "str"),
        "require_access_point": ("require_access_point", "bool"),
        "allow_egress_callout": ("allow_egress_callout", "bool"),
        "browser_origins": ("browser_origins", "strs"),
        "external_processing": ("external_processing", "dict"),
        "egress_proxy": ("egress_proxy", "dict"),
        "limits": ("limits", "dict"),
    }


@dataclass(frozen=True)
class EnvoyLiteBundle:
    name: str | None = None
    mode: str | None = None
    artifacts: list[EnvoyLiteArtifact] = _list_field()
    notes: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> EnvoyLiteBundle:
        d = _expect_dict(data, "envoy_lite_bundle")
        return cls(
            name=_opt_str(d, "name"),
            mode=_opt_str(d, "mode"),
            artifacts=_opt_list(d, "artifacts", EnvoyLiteArtifact),
            notes=_str_list(d, "notes"),
            raw=dict(d),
        )


# ---------------------------------------------------------------------------
# IdentityPlex: OAuth profiles, Discovery, User & Agent federation
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class LoginDiscovery:
    tenant: str | None = None
    hydra_enabled: bool | None = None
    device_endpoint: str | None = None
    providers: list[dict[str, Any]] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> LoginDiscovery:
        d = _expect_dict(data, "login_discovery")
        return cls(
            tenant=_opt_str(d, "tenant"),
            hydra_enabled=_opt_bool(d, "hydra_enabled"),
            device_endpoint=_opt_str(d, "device_endpoint"),
            providers=_dict_list(d, "providers"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class OIDCDiscoveryRequest(_WireModel):
    issuer: str | None = None
    audience: str | None = None
    project_or_account: str | None = None
    pool_id: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "issuer": ("issuer", "str"),
        "audience": ("audience", "str"),
        "project_or_account": ("project_or_account", "str"),
        "pool_id": ("pool_id", "str"),
    }


@dataclass(frozen=True)
class OIDCDiscoveryResult:
    issuer: str | None = None
    jwks_uri: str | None = None
    authorization_endpoint: str | None = None
    token_endpoint: str | None = None
    introspection_endpoint: str | None = None
    id_token_signing_alg_values_supported: list[str] = _list_field()
    claims_supported: list[str] = _list_field()
    suggested_preset: str | None = None
    suggested_kind: str | None = None
    notes: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> OIDCDiscoveryResult:
        d = _expect_dict(data, "oidc_discovery_result")
        return cls(
            issuer=_opt_str(d, "issuer"),
            jwks_uri=_opt_str(d, "jwks_uri"),
            authorization_endpoint=_opt_str(d, "authorization_endpoint"),
            token_endpoint=_opt_str(d, "token_endpoint"),
            introspection_endpoint=_opt_str(d, "introspection_endpoint"),
            id_token_signing_alg_values_supported=_str_list(d, "id_token_signing_alg_values_supported"),
            claims_supported=_str_list(d, "claims_supported"),
            suggested_preset=_opt_str(d, "suggested_preset"),
            suggested_kind=_opt_str(d, "suggested_kind"),
            notes=_str_list(d, "notes"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class OIDCDiscoveryResponse:
    discovery: OIDCDiscoveryResult | None = None
    iac: list[dict[str, Any]] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> OIDCDiscoveryResponse:
        d = _expect_dict(data, "oidc_discovery_response")
        return cls(
            discovery=OIDCDiscoveryResult.from_wire(d["discovery"]) if d.get("discovery") is not None else None,
            iac=_dict_list(d, "iac"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class OAuthProfile(_WireModel):
    id: str | None = None
    display_name: str | None = None
    preset: str | None = None
    issuer: str | None = None
    authorization_endpoint: str | None = None
    token_endpoint: str | None = None
    revocation_endpoint: str | None = None
    client_id: str | None = None
    client_secret_ref: str | None = None
    scopes: list[str] = _list_field()
    redirect_uris: list[str] = _list_field()
    pkce_required: bool = True
    hosted_domain: str | None = None
    access_type_offline: bool = False
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "display_name": ("display_name", "str"),
        "preset": ("preset", "str"),
        "issuer": ("issuer", "str"),
        "authorization_endpoint": ("authorization_endpoint", "str"),
        "token_endpoint": ("token_endpoint", "str"),
        "revocation_endpoint": ("revocation_endpoint", "str"),
        "client_id": ("client_id", "str"),
        "client_secret_ref": ("client_secret_ref", "str"),
        "scopes": ("scopes", "strs"),
        "redirect_uris": ("redirect_uris", "strs"),
        "pkce_required": ("pkce_required", "bool"),
        "hosted_domain": ("hosted_domain", "str"),
        "access_type_offline": ("access_type_offline", "bool"),
    }


@dataclass(frozen=True)
class OAuthProfileRecord:
    id: str
    revision: int
    tenant_id: str | None = None
    kind: str | None = None
    spec: OAuthProfile | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> OAuthProfileRecord:
        d = _expect_dict(data, "oauth_profile_record")
        return cls(
            id=_req_str(d, "id"),
            revision=_req_int(d, "revision"),
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            spec=OAuthProfile.from_wire(d["spec"]) if d.get("spec") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class OAuthAuthorizationStart:
    authorization_url: str | None = None
    state: str | None = None
    expires_at: str | None = None
    redirect_uri: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> OAuthAuthorizationStart:
        d = _expect_dict(data, "oauth_authorization_start")
        return cls(
            authorization_url=_opt_str(d, "authorization_url"),
            state=_opt_str(d, "state"),
            expires_at=_opt_str(d, "expires_at"),
            redirect_uri=_opt_str(d, "redirect_uri"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class OAuthSessionStatus:
    profile_id: str | None = None
    connected: bool | None = None
    scopes: list[str] = _list_field()
    expires_at: str | None = None
    has_refresh_token: bool | None = None
    reason: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> OAuthSessionStatus:
        d = _expect_dict(data, "oauth_session_status")
        return cls(
            profile_id=_opt_str(d, "profile_id"),
            connected=_opt_bool(d, "connected"),
            scopes=_str_list(d, "scopes"),
            expires_at=_opt_str(d, "expires_at"),
            has_refresh_token=_opt_bool(d, "has_refresh_token"),
            reason=_opt_str(d, "reason"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class IdentityPresetField:
    name: str | None = None
    label: str | None = None
    description: str | None = None
    required: bool | None = None
    example: str | None = None
    enum: list[str] = _list_field()
    default: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> IdentityPresetField:
        d = _expect_dict(data, "identity_preset_field")
        return cls(
            name=_opt_str(d, "name"),
            label=_opt_str(d, "label"),
            description=_opt_str(d, "description"),
            required=_opt_bool(d, "required"),
            example=_opt_str(d, "example"),
            enum=_str_list(d, "enum"),
            default=_opt_str(d, "default"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class UserIdentityPreset:
    id: str | None = None
    display_name: str | None = None
    vendor: str | None = None
    description: str | None = None
    inputs: list[IdentityPresetField] = _list_field()
    issuer_shape: str | None = None
    subject_shape: str | None = None
    tenant_pinning: str | None = None
    group_sources: list[str] = _list_field()
    allows_required_claims: bool | None = None
    algorithms: list[str] = _list_field()
    notes: list[str] = _list_field()
    operator_supplied: list[str] = _list_field()
    client_claim_default: str | None = None
    directory_kinds: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> UserIdentityPreset:
        d = _expect_dict(data, "user_identity_preset")
        return cls(
            id=_opt_str(d, "id"),
            display_name=_opt_str(d, "display_name"),
            vendor=_opt_str(d, "vendor"),
            description=_opt_str(d, "description"),
            inputs=_opt_list(d, "inputs", IdentityPresetField),
            issuer_shape=_opt_str(d, "issuer_shape"),
            subject_shape=_opt_str(d, "subject_shape"),
            tenant_pinning=_opt_str(d, "tenant_pinning"),
            group_sources=_str_list(d, "group_sources"),
            allows_required_claims=_opt_bool(d, "allows_required_claims"),
            algorithms=_str_list(d, "algorithms"),
            notes=_str_list(d, "notes"),
            operator_supplied=_str_list(d, "operator_supplied"),
            client_claim_default=_opt_str(d, "client_claim_default"),
            directory_kinds=_str_list(d, "directory_kinds"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class UserIdentityPresetCatalog:
    presets: list[UserIdentityPreset] = _list_field()
    live_authentication: bool | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> UserIdentityPresetCatalog:
        d = _expect_dict(data, "user_identity_preset_catalog")
        return cls(
            presets=_opt_list(d, "presets", UserIdentityPreset),
            live_authentication=_opt_bool(d, "live_authentication"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class UserProviderRequest(_WireModel):
    preset: str | None = None
    inputs: dict[str, str] = _map_field()
    required_claims: dict[str, str] = _map_field()
    display_name: str | None = None
    disabled: bool = False
    pool_id: str | None = None
    login: dict[str, Any] | None = None
    directory: dict[str, Any] | None = None
    client_claim: str | None = None
    client_ids: list[str] = _list_field()
    acknowledge_overlap: bool = False
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "preset": ("preset", "str"),
        "inputs": ("inputs", "str_map"),
        "required_claims": ("required_claims", "str_map"),
        "display_name": ("display_name", "str"),
        "disabled": ("disabled", "bool"),
        "pool_id": ("pool_id", "str"),
        "login": ("login", "dict"),
        "directory": ("directory", "dict"),
        "client_claim": ("client_claim", "str"),
        "client_ids": ("client_ids", "strs"),
        "acknowledge_overlap": ("acknowledge_overlap", "bool"),
    }


@dataclass(frozen=True)
class UserProviderView:
    id: str
    preset: str | None = None
    inputs: dict[str, str] = _map_field()
    display_name: str | None = None
    disabled: bool | None = None
    pool_id: str | None = None
    login: dict[str, Any] | None = None
    issuer: str | None = None
    jwks_url: str | None = None
    audience: str | None = None
    subject_claim: str | None = None
    required_claims: dict[str, str] = _map_field()
    groups_from: str | None = None
    group_claim: str | None = None
    client_claim: str | None = None
    client_ids: list[str] = _list_field()
    directory: dict[str, Any] | None = None
    extra_claims: dict[str, Any] = _map_field()
    revision: int | None = None
    principal_pool: str | None = None
    shadowed_by: dict[str, Any] | None = None
    warnings: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> UserProviderView:
        d = _expect_dict(data, "user_provider_view")
        return cls(
            id=_req_str(d, "id"),
            preset=_opt_str(d, "preset"),
            inputs=_str_dict(d, "inputs"),
            display_name=_opt_str(d, "display_name"),
            disabled=_opt_bool(d, "disabled"),
            pool_id=_opt_str(d, "pool_id"),
            login=_opt_dict(d, "login"),
            issuer=_opt_str(d, "issuer"),
            jwks_url=_opt_str(d, "jwks_url"),
            audience=_opt_str(d, "audience"),
            subject_claim=_opt_str(d, "subject_claim"),
            required_claims=_str_dict(d, "required_claims"),
            groups_from=_opt_str(d, "groups_from"),
            group_claim=_opt_str(d, "group_claim"),
            client_claim=_opt_str(d, "client_claim"),
            client_ids=_str_list(d, "client_ids"),
            directory=_opt_dict(d, "directory"),
            extra_claims=_opt_dict(d, "extra_claims") or {},
            revision=_opt_int(d, "revision"),
            principal_pool=_opt_str(d, "principal_pool"),
            shadowed_by=_opt_dict(d, "shadowed_by"),
            warnings=_str_list(d, "warnings"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class UserIdentityPlan:
    provider: UserProviderView | None = None
    vendor: str | None = None
    issuer: str | None = None
    audience: str | None = None
    subject_claim: str | None = None
    groups_from: str | None = None
    group_claim: str | None = None
    directory: dict[str, Any] | None = None
    client_claim: str | None = None
    client_ids: list[str] = _list_field()
    principal_pool: str | None = None
    steps: list[dict[str, Any]] = _list_field()
    token_snippet: dict[str, Any] | None = None
    aiplex_steps: list[dict[str, Any]] = _list_field()
    notes: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> UserIdentityPlan:
        d = _expect_dict(data, "user_identity_plan")
        return cls(
            provider=UserProviderView.from_wire(d["provider"]) if d.get("provider") is not None else None,
            vendor=_opt_str(d, "vendor"),
            issuer=_opt_str(d, "issuer"),
            audience=_opt_str(d, "audience"),
            subject_claim=_opt_str(d, "subject_claim"),
            groups_from=_opt_str(d, "groups_from"),
            group_claim=_opt_str(d, "group_claim"),
            directory=_opt_dict(d, "directory"),
            client_claim=_opt_str(d, "client_claim"),
            client_ids=_str_list(d, "client_ids"),
            principal_pool=_opt_str(d, "principal_pool"),
            steps=_dict_list(d, "steps"),
            token_snippet=_opt_dict(d, "token_snippet"),
            aiplex_steps=_dict_list(d, "aiplex_steps"),
            notes=_str_list(d, "notes"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class UserVerifyResponse:
    valid: bool | None = None
    checks: list[dict[str, Any]] = _list_field()
    issuer: str | None = None
    subject: str | None = None
    audience: list[str] = _list_field()
    provider: UserProviderView | None = None
    groups_available: bool | None = None
    groups: list[str] = _list_field()
    groups_note: str | None = None
    groups_source: str | None = None
    client_id: str | None = None
    email: str | None = None
    display_name: str | None = None
    hosted_domain: str | None = None
    principal_id: str | None = None
    principal_pool: str | None = None
    is_workforce: bool | None = None
    live_authentication: bool | None = None
    shadowed_by: dict[str, Any] | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> UserVerifyResponse:
        d = _expect_dict(data, "user_verify_response")
        return cls(
            valid=_opt_bool(d, "valid"),
            checks=_dict_list(d, "checks"),
            issuer=_opt_str(d, "issuer"),
            subject=_opt_str(d, "subject"),
            audience=_str_list(d, "audience"),
            provider=UserProviderView.from_wire(d["provider"]) if d.get("provider") is not None else None,
            groups_available=_opt_bool(d, "groups_available"),
            groups=_str_list(d, "groups"),
            groups_note=_opt_str(d, "groups_note"),
            groups_source=_opt_str(d, "groups_source"),
            client_id=_opt_str(d, "client_id"),
            email=_opt_str(d, "email"),
            display_name=_opt_str(d, "display_name"),
            hosted_domain=_opt_str(d, "hosted_domain"),
            principal_id=_opt_str(d, "principal_id"),
            principal_pool=_opt_str(d, "principal_pool"),
            is_workforce=_opt_bool(d, "is_workforce"),
            live_authentication=_opt_bool(d, "live_authentication"),
            shadowed_by=_opt_dict(d, "shadowed_by"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class InvalidateResponse:
    principal_id: str | None = None
    not_before: str | None = None
    scope: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> InvalidateResponse:
        d = _expect_dict(data, "invalidate_response")
        return cls(
            principal_id=_opt_str(d, "principal_id"),
            not_before=_opt_str(d, "not_before"),
            scope=_opt_str(d, "scope"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class AgentIdentityPreset:
    id: str | None = None
    display_name: str | None = None
    cloud: str | None = None
    description: str | None = None
    inputs: list[IdentityPresetField] = _list_field()
    subject_shape: str | None = None
    issuer_shape: str | None = None
    allows_required_claims: bool | None = None
    algorithms: list[str] = _list_field()
    notes: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AgentIdentityPreset:
        d = _expect_dict(data, "agent_identity_preset")
        return cls(
            id=_opt_str(d, "id"),
            display_name=_opt_str(d, "display_name"),
            cloud=_opt_str(d, "cloud"),
            description=_opt_str(d, "description"),
            inputs=_opt_list(d, "inputs", IdentityPresetField),
            subject_shape=_opt_str(d, "subject_shape"),
            issuer_shape=_opt_str(d, "issuer_shape"),
            allows_required_claims=_opt_bool(d, "allows_required_claims"),
            algorithms=_str_list(d, "algorithms"),
            notes=_str_list(d, "notes"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class AgentIdentityPresetCatalog:
    presets: list[AgentIdentityPreset] = _list_field()
    default_audience: str | None = None
    live_authentication: bool | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AgentIdentityPresetCatalog:
        d = _expect_dict(data, "agent_identity_preset_catalog")
        return cls(
            presets=_opt_list(d, "presets", AgentIdentityPreset),
            default_audience=_opt_str(d, "default_audience"),
            live_authentication=_opt_bool(d, "live_authentication"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class AgentBindingRequest(_WireModel):
    preset: str | None = None
    inputs: dict[str, str] = _map_field()
    required_claims: dict[str, str] = _map_field()
    display_name: str | None = None
    disabled: bool = False
    acknowledge_overlap: bool = False
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "preset": ("preset", "str"),
        "inputs": ("inputs", "str_map"),
        "required_claims": ("required_claims", "str_map"),
        "display_name": ("display_name", "str"),
        "disabled": ("disabled", "bool"),
        "acknowledge_overlap": ("acknowledge_overlap", "bool"),
    }


@dataclass(frozen=True)
class BindingView:
    id: str
    client_id: str | None = None
    preset: str | None = None
    inputs: dict[str, str] = _map_field()
    display_name: str | None = None
    disabled: bool | None = None
    issuer: str | None = None
    jwks_url: str | None = None
    audience: str | None = None
    subject_claim: str | None = None
    subject: str | None = None
    required_claims: dict[str, str] = _map_field()
    extra_claims: dict[str, Any] = _map_field()
    revision: int | None = None
    principal_id: str | None = None
    actor_id: str | None = None
    warnings: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> BindingView:
        d = _expect_dict(data, "binding_view")
        return cls(
            id=_req_str(d, "id"),
            client_id=_opt_str(d, "client_id"),
            preset=_opt_str(d, "preset"),
            inputs=_str_dict(d, "inputs"),
            display_name=_opt_str(d, "display_name"),
            disabled=_opt_bool(d, "disabled"),
            issuer=_opt_str(d, "issuer"),
            jwks_url=_opt_str(d, "jwks_url"),
            audience=_opt_str(d, "audience"),
            subject_claim=_opt_str(d, "subject_claim"),
            subject=_opt_str(d, "subject"),
            required_claims=_str_dict(d, "required_claims"),
            extra_claims=_opt_dict(d, "extra_claims") or {},
            revision=_opt_int(d, "revision"),
            principal_id=_opt_str(d, "principal_id"),
            actor_id=_opt_str(d, "actor_id"),
            warnings=_str_list(d, "warnings"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class AgentIdentityPlan:
    binding: BindingView | None = None
    cloud: str | None = None
    issuer: str | None = None
    audience: str | None = None
    subject: str | None = None
    steps: list[dict[str, Any]] = _list_field()
    token_snippet: dict[str, Any] | None = None
    aiplex_steps: list[dict[str, Any]] = _list_field()
    notes: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AgentIdentityPlan:
        d = _expect_dict(data, "agent_identity_plan")
        return cls(
            binding=BindingView.from_wire(d["binding"]) if d.get("binding") is not None else None,
            cloud=_opt_str(d, "cloud"),
            issuer=_opt_str(d, "issuer"),
            audience=_opt_str(d, "audience"),
            subject=_opt_str(d, "subject"),
            steps=_dict_list(d, "steps"),
            token_snippet=_opt_dict(d, "token_snippet"),
            aiplex_steps=_dict_list(d, "aiplex_steps"),
            notes=_str_list(d, "notes"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class AgentVerifyResponse:
    valid: bool | None = None
    checks: list[dict[str, Any]] = _list_field()
    issuer: str | None = None
    subject: str | None = None
    audience: list[str] = _list_field()
    binding: BindingView | None = None
    actor_subject: str | None = None
    principal_id: str | None = None
    actor_id: str | None = None
    live_authentication: bool | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AgentVerifyResponse:
        d = _expect_dict(data, "agent_verify_response")
        return cls(
            valid=_opt_bool(d, "valid"),
            checks=_dict_list(d, "checks"),
            issuer=_opt_str(d, "issuer"),
            subject=_opt_str(d, "subject"),
            audience=_str_list(d, "audience"),
            binding=BindingView.from_wire(d["binding"]) if d.get("binding") is not None else None,
            actor_subject=_opt_str(d, "actor_subject"),
            principal_id=_opt_str(d, "principal_id"),
            actor_id=_opt_str(d, "actor_id"),
            live_authentication=_opt_bool(d, "live_authentication"),
            raw=dict(d),
        )


# ---------------------------------------------------------------------------
# MCP Tool Authorization & Rules Testing
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class ToolAuthField:
    name: str | None = None
    type: str | None = None
    required: bool | None = None
    secret_reference: bool | None = None
    enum: list[str] = _list_field()
    description: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ToolAuthField:
        d = _expect_dict(data, "tool_auth_field")
        return cls(
            name=_opt_str(d, "name"),
            type=_opt_str(d, "type"),
            required=_opt_bool(d, "required"),
            secret_reference=_opt_bool(d, "secret_reference"),
            enum=_str_list(d, "enum"),
            description=_opt_str(d, "description"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ToolAuthType:
    type: str | None = None
    title: str | None = None
    description: str | None = None
    execution_credential_mode: str | None = None
    fields: list[ToolAuthField] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ToolAuthType:
        d = _expect_dict(data, "tool_auth_type")
        return cls(
            type=_opt_str(d, "type"),
            title=_opt_str(d, "title"),
            description=_opt_str(d, "description"),
            execution_credential_mode=_opt_str(d, "execution_credential_mode"),
            fields=_opt_list(d, "fields", ToolAuthField),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ToolSecretReferences:
    pattern: str | None = None
    namespace: str | None = None
    note: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ToolSecretReferences:
        d = _expect_dict(data, "tool_secret_references")
        return cls(
            pattern=_opt_str(d, "pattern"),
            namespace=_opt_str(d, "namespace"),
            note=_opt_str(d, "note"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ToolAuthCatalog:
    types: list[ToolAuthType] = _list_field()
    default_type: str | None = None
    default_behaviour: str | None = None
    secret_references: ToolSecretReferences | None = None
    tools_policy: list[ToolAuthField] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ToolAuthCatalog:
        d = _expect_dict(data, "tool_auth_catalog")
        return cls(
            types=_opt_list(d, "types", ToolAuthType),
            default_type=_opt_str(d, "default_type"),
            default_behaviour=_opt_str(d, "default_behaviour"),
            secret_references=ToolSecretReferences.from_wire(d["secret_references"])
            if d.get("secret_references") is not None
            else None,
            tools_policy=_opt_list(d, "tools_policy", ToolAuthField),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ConnectionTool:
    name: str
    title: str | None = None
    description: str | None = None
    read_only_hint: bool | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ConnectionTool:
        d = _expect_dict(data, "connection_tool")
        ann = _opt_dict(d, "annotations")
        return cls(
            name=_req_str(d, "name"),
            title=_opt_str(d, "title"),
            description=_opt_str(d, "description"),
            read_only_hint=_opt_bool(ann, "readOnlyHint") if ann is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class ToolAuthorizationChallenge:
    flow_id: str | None = None
    authorization_url: str | None = None
    expires_at: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ToolAuthorizationChallenge:
        d = _expect_dict(data, "tool_authorization_challenge")
        return cls(
            flow_id=_opt_str(d, "flow_id"),
            authorization_url=_opt_str(d, "authorization_url"),
            expires_at=_opt_str(d, "expires_at"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ToolAuthorizationResponse(_WireModel):
    flow_id: str | None = None
    state: str | None = None
    code: str | None = None
    iss: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "flow_id": ("flow_id", "str"),
        "state": ("state", "str"),
        "code": ("code", "str"),
        "iss": ("iss", "str"),
    }


@dataclass(frozen=True)
class ToolAuthorizationSessionInfo:
    binding: dict[str, Any] | None = None
    grant_id: str | None = None
    status: str | None = None
    scopes: list[str] = _list_field()
    created_at: str | None = None
    expires_at: str | None = None
    access_expires_at: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ToolAuthorizationSessionInfo:
        d = _expect_dict(data, "tool_authorization_session_info")
        return cls(
            binding=_opt_dict(d, "binding"),
            grant_id=_opt_str(d, "grant_id"),
            status=_opt_str(d, "status"),
            scopes=_str_list(d, "scopes"),
            created_at=_opt_str(d, "created_at"),
            expires_at=_opt_str(d, "expires_at"),
            access_expires_at=_opt_str(d, "access_expires_at"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ToolCallResult:
    content: list[dict[str, Any]] = _list_field()
    is_error: bool | None = None
    request_id: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any, *, request_id: str | None = None) -> ToolCallResult:
        d = _expect_dict(data, "tool_call_result")
        return cls(
            content=_dict_list(d, "content"),
            is_error=_opt_bool(d, "isError"),
            request_id=request_id,
            raw=dict(d),
        )


@dataclass(frozen=True)
class ToolRulesTestRequest(_WireModel):
    tool: str | None = None
    args: Any = None
    subject: dict[str, Any] | None = None
    access_point: str | None = None
    annotations: dict[str, Any] | None = None
    rules: list[dict[str, Any]] = _list_field()
    time: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "tool": ("tool", "str"),
        "args": ("args", "dict"),
        "subject": ("subject", "dict"),
        "access_point": ("access_point", "str"),
        "annotations": ("annotations", "dict"),
        "rules": ("rules", "dicts"),
        "time": ("time", "optional_timestamp"),
    }


@dataclass(frozen=True)
class ToolRuleTraceEntry:
    set: str | None = None
    id: str | None = None
    effect: str | None = None
    result: str | None = None
    error: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ToolRuleTraceEntry:
        d = _expect_dict(data, "tool_rule_trace_entry")
        return cls(
            set=_opt_str(d, "set"),
            id=_opt_str(d, "id"),
            effect=_opt_str(d, "effect"),
            result=_opt_str(d, "result"),
            error=_opt_str(d, "error"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ToolRulesTestResult:
    connection: str | None = None
    tool: str | None = None
    decision: str | None = None
    error_class: str | None = None
    reason: str | None = None
    rule: str | None = None
    message: str | None = None
    trace: list[ToolRuleTraceEntry] = _list_field()
    list_hidden: bool | None = None
    note: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ToolRulesTestResult:
        d = _expect_dict(data, "tool_rules_test_result")
        return cls(
            connection=_opt_str(d, "connection"),
            tool=_opt_str(d, "tool"),
            decision=_opt_str(d, "decision"),
            error_class=_opt_str(d, "error_class"),
            reason=_opt_str(d, "reason"),
            rule=_opt_str(d, "rule"),
            message=_opt_str(d, "message"),
            trace=_opt_list(d, "trace", ToolRuleTraceEntry),
            list_hidden=_opt_bool(d, "list_hidden"),
            note=_opt_str(d, "note"),
            raw=dict(d),
        )


# ---------------------------------------------------------------------------
# Fleet management
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class FleetGate(_WireModel):
    min_verified_percent: int | None = None
    min_verified_devices: int | None = None
    max_failed_devices: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "min_verified_percent": ("min_verified_percent", "int"),
        "min_verified_devices": ("min_verified_devices", "int"),
        "max_failed_devices": ("max_failed_devices", "int"),
    }


@dataclass(frozen=True)
class FleetRing(_WireModel):
    id: str | None = None
    display_name: str | None = None
    description: str | None = None
    gate: FleetGate | None = None
    retired: bool = False
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "display_name": ("display_name", "str"),
        "description": ("description", "str"),
        "gate": ("gate", FleetGate),
        "retired": ("retired", "bool"),
    }


@dataclass(frozen=True)
class FleetRingRecord:
    id: str
    revision: int
    tenant_id: str | None = None
    kind: str | None = None
    spec: FleetRing | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> FleetRingRecord:
        d = _expect_dict(data, "fleet_ring_record")
        return cls(
            id=_req_str(d, "id"),
            revision=_req_int(d, "revision"),
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            spec=FleetRing.from_wire(d["spec"]) if d.get("spec") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class FleetBundle(_WireModel):
    os: str | None = None
    digest: str | None = None
    previous_digest: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "os": ("os", "str"),
        "digest": ("digest", "str"),
        "previous_digest": ("previous_digest", "str"),
    }


@dataclass(frozen=True)
class FleetFreshness(_WireModel):
    stale_after_seconds: int | None = None
    offline_after_seconds: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "stale_after_seconds": ("stale_after_seconds", "int"),
        "offline_after_seconds": ("offline_after_seconds", "int"),
    }


@dataclass(frozen=True)
class FleetContentPolicy(_WireModel):
    hook: str | None = None
    policy_revision: int | None = None
    phase: str | None = None
    rule: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "hook": ("hook", "str"),
        "policy_revision": ("policy_revision", "int"),
        "phase": ("phase", "str"),
        "rule": ("rule", "str"),
    }


@dataclass(frozen=True)
class FleetRollout(_WireModel):
    id: str | None = None
    display_name: str | None = None
    access_point: str | None = None
    bundles: list[FleetBundle] = _list_field()
    rings: list[str] = _list_field()
    required_evidence: list[str] = _list_field()
    freshness: FleetFreshness | None = None
    content_policy: FleetContentPolicy | None = None
    status: dict[str, Any] | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "display_name": ("display_name", "str"),
        "access_point": ("access_point", "str"),
        "bundles": ("bundles", [FleetBundle]),
        "rings": ("rings", "strs"),
        "required_evidence": ("required_evidence", "strs"),
        "freshness": ("freshness", FleetFreshness),
        "content_policy": ("content_policy", FleetContentPolicy),
        "status": ("status", "dict"),
    }


@dataclass(frozen=True)
class FleetRolloutRecord:
    id: str
    revision: int
    tenant_id: str | None = None
    kind: str | None = None
    spec: FleetRollout | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> FleetRolloutRecord:
        d = _expect_dict(data, "fleet_rollout_record")
        return cls(
            id=_req_str(d, "id"),
            revision=_req_int(d, "revision"),
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            spec=FleetRollout.from_wire(d["spec"]) if d.get("spec") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class FleetRolloutReport:
    rollout_id: str | None = None
    revision: int | None = None
    state: str | None = None
    stage: int | None = None
    access_point: str | None = None
    generated_at: str | None = None
    rings: list[dict[str, Any]] = _list_field()
    devices: list[dict[str, Any]] = _list_field()
    truncated: bool | None = None
    notices: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> FleetRolloutReport:
        d = _expect_dict(data, "fleet_rollout_report")
        return cls(
            rollout_id=_opt_str(d, "rollout_id"),
            revision=_opt_int(d, "revision"),
            state=_opt_str(d, "state"),
            stage=_opt_int(d, "stage"),
            access_point=_opt_str(d, "access_point"),
            generated_at=_opt_str(d, "generated_at"),
            rings=_dict_list(d, "rings"),
            devices=_dict_list(d, "devices"),
            truncated=_opt_bool(d, "truncated"),
            notices=_str_list(d, "notices"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class FleetDecisionRequest(_WireModel):
    action: str | None = None
    reason: str | None = None
    override_gate: bool = False
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "action": ("action", "str"),
        "reason": ("reason", "str"),
        "override_gate": ("override_gate", "bool"),
    }


@dataclass(frozen=True)
class FleetDecisionResult:
    decision: dict[str, Any] | None = None
    revision: int | None = None
    rollout: FleetRolloutRecord | None = None
    notices: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> FleetDecisionResult:
        d = _expect_dict(data, "fleet_decision_result")
        return cls(
            decision=_opt_dict(d, "decision"),
            revision=_opt_int(d, "revision"),
            rollout=FleetRolloutRecord.from_wire(d["rollout"]) if d.get("rollout") is not None else None,
            notices=_str_list(d, "notices"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class FleetDevice(_WireModel):
    id: str | None = None
    principal_id: str | None = None
    agent: str | None = None
    binding: str | None = None
    enrollment_id: str | None = None
    ring: str | None = None
    os: str | None = None
    enrolled_at: str | None = None
    enrolled_by: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "principal_id": ("principal_id", "str"),
        "agent": ("agent", "str"),
        "binding": ("binding", "str"),
        "enrollment_id": ("enrollment_id", "str"),
        "ring": ("ring", "str"),
        "os": ("os", "str"),
        "enrolled_at": ("enrolled_at", "optional_timestamp"),
        "enrolled_by": ("enrolled_by", "str"),
    }


@dataclass(frozen=True)
class FleetDeviceRecord:
    id: str
    revision: int
    tenant_id: str | None = None
    kind: str | None = None
    spec: FleetDevice | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> FleetDeviceRecord:
        d = _expect_dict(data, "fleet_device_record")
        return cls(
            id=_req_str(d, "id"),
            revision=_req_int(d, "revision"),
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            spec=FleetDevice.from_wire(d["spec"]) if d.get("spec") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class FleetDeviceDetail:
    device: FleetDeviceRecord | None = None
    rollout_id: str | None = None
    report: dict[str, Any] | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> FleetDeviceDetail:
        d = _expect_dict(data, "fleet_device_detail")
        return cls(
            device=FleetDeviceRecord.from_wire(d["device"]) if d.get("device") is not None else None,
            rollout_id=_opt_str(d, "rollout_id"),
            report=_opt_dict(d, "report"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class FleetEnrollRequest(_WireModel):
    agent: str | None = None
    binding: str | None = None
    ring: str | None = None
    os: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "agent": ("agent", "str"),
        "binding": ("binding", "str"),
        "ring": ("ring", "str"),
        "os": ("os", "str"),
    }


@dataclass(frozen=True)
class FleetDeviceUpdate(_WireModel):
    ring: str | None = None
    os: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"ring": ("ring", "str"), "os": ("os", "str")}


@dataclass(frozen=True)
class FleetReceipt(_WireModel):
    receipt_id: str | None = None
    kind: str | None = None
    observed_at: str | None = None
    device_id: str | None = None
    presence_code: str | None = None
    files: dict[str, Any] | None = None
    sign_in: dict[str, Any] | None = None
    inference: dict[str, Any] | None = None
    content_policy: dict[str, Any] | None = None
    network: dict[str, Any] | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "receipt_id": ("receipt_id", "str"),
        "kind": ("kind", "str"),
        "observed_at": ("observed_at", "optional_timestamp"),
        "device_id": ("device_id", "str"),
        "presence_code": ("presence_code", "str"),
        "files": ("files", "dict"),
        "sign_in": ("sign_in", "dict"),
        "inference": ("inference", "dict"),
        "content_policy": ("content_policy", "dict"),
        "network": ("network", "dict"),
    }


@dataclass(frozen=True)
class FleetReceiptResult:
    device_id: str | None = None
    kind: str | None = None
    applied: bool | None = None
    replayed: bool | None = None
    outcome: str | None = None
    reason: str | None = None
    claim: str | None = None
    hook: str | None = None
    presence_code: str | None = None
    presence_expires_at: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> FleetReceiptResult:
        d = _expect_dict(data, "fleet_receipt_result")
        return cls(
            device_id=_opt_str(d, "device_id"),
            kind=_opt_str(d, "kind"),
            applied=_opt_bool(d, "applied"),
            replayed=_opt_bool(d, "replayed"),
            outcome=_opt_str(d, "outcome"),
            reason=_opt_str(d, "reason"),
            claim=_opt_str(d, "claim"),
            hook=_opt_str(d, "hook"),
            presence_code=_opt_str(d, "presence_code"),
            presence_expires_at=_opt_str(d, "presence_expires_at"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class CreateSharedSkillInput:
    id: str
    files: list[SkillFile | dict[str, Any]] = _list_field()
    name: str | None = None
    description: str | None = None
    tags: dict[str, str] | None = None
    version: str | None = None
    notes: str | None = None
    owner: ResourceOwner | dict[str, Any] | None = None
    visibility: str | None = None
    grants: list[ResourceGrant | dict[str, Any]] = _list_field()
    access_point: str | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "id": self.id,
            "files": [_serialize_wire_value(f) for f in self.files],
        }
        if self.name is not None:
            out["name"] = self.name
        if self.description is not None:
            out["description"] = self.description
        if self.tags is not None:
            out["tags"] = dict(self.tags)
        if self.version is not None:
            out["version"] = self.version
        if self.notes is not None:
            out["notes"] = self.notes
        if self.owner is not None:
            out["owner"] = _serialize_wire_value(self.owner)
        if self.visibility is not None:
            out["visibility"] = self.visibility
        if self.grants:
            out["grants"] = [_serialize_wire_value(g) for g in self.grants]
        return out


@dataclass(frozen=True)
class PublishSharedSkillVersionInput:
    files: list[SkillFile | dict[str, Any]] = _list_field()
    version: str | None = None
    notes: str | None = None
    description: str | None = None
    access_point: str | None = None
    expected_revision: int | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {"files": [_serialize_wire_value(f) for f in self.files]}
        if self.version is not None:
            out["version"] = self.version
        if self.notes is not None:
            out["notes"] = self.notes
        if self.description is not None:
            out["description"] = self.description
        if self.expected_revision is not None:
            out["expected_revision"] = self.expected_revision
        return out


@dataclass(frozen=True)
class CreateSharedAgentInput:
    id: str
    spec: SharedAgentSpec | dict[str, Any]
    version: str | None = None
    notes: str | None = None
    owner: ResourceOwner | dict[str, Any] | None = None
    visibility: str | None = None
    grants: list[ResourceGrant | dict[str, Any]] = _list_field()
    access_point: str | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "id": self.id,
            "spec": _serialize_wire_value(self.spec),
        }
        if self.version is not None:
            out["version"] = self.version
        if self.notes is not None:
            out["notes"] = self.notes
        if self.owner is not None:
            out["owner"] = _serialize_wire_value(self.owner)
        if self.visibility is not None:
            out["visibility"] = self.visibility
        if self.grants:
            out["grants"] = [_serialize_wire_value(g) for g in self.grants]
        return out


@dataclass(frozen=True)
class PublishSharedAgentVersionInput:
    spec: SharedAgentSpec | dict[str, Any]
    version: str | None = None
    notes: str | None = None
    access_point: str | None = None
    expected_revision: int | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {"spec": _serialize_wire_value(self.spec)}
        if self.version is not None:
            out["version"] = self.version
        if self.notes is not None:
            out["notes"] = self.notes
        if self.expected_revision is not None:
            out["expected_revision"] = self.expected_revision
        return out


@dataclass(frozen=True)
class FleetRingPage:
    records: list[FleetRingRecord] = _list_field()
    next_cursor: str | None = None
    scanned: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> FleetRingPage:
        d = _expect_dict(data, "fleet_ring_page")
        return cls(
            records=_opt_list(d, "records", FleetRingRecord),
            next_cursor=_clean_cursor(d),
            scanned=_opt_int(d, "scanned"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class FleetRolloutPage:
    records: list[FleetRolloutRecord] = _list_field()
    next_cursor: str | None = None
    scanned: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> FleetRolloutPage:
        d = _expect_dict(data, "fleet_rollout_page")
        return cls(
            records=_opt_list(d, "records", FleetRolloutRecord),
            next_cursor=_clean_cursor(d),
            scanned=_opt_int(d, "scanned"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class FleetDevicePage:
    records: list[FleetDeviceRecord] = _list_field()
    next_cursor: str | None = None
    scanned: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> FleetDevicePage:
        d = _expect_dict(data, "fleet_device_page")
        return cls(
            records=_opt_list(d, "records", FleetDeviceRecord),
            next_cursor=_clean_cursor(d),
            scanned=_opt_int(d, "scanned"),
            raw=dict(d),
        )
