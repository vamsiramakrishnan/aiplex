"""Typed dataclasses for AIPlex audit checkpoints, JIT approvals, MemPlex, and attestations."""

from __future__ import annotations

import copy
import math
from dataclasses import dataclass, field
from typing import Any

from ._codec import (
    _decode_err,
    _dict_list,
    _expect_dict,
    _expect_list,
    _list_field,
    _map_field,
    _opt_bool,
    _opt_dict,
    _opt_float,
    _opt_int,
    _opt_str,
    _raw_field,
    _req_str,
    _serialize_wire_value,
    _str_list,
    _str_map,
)
from ._models_wave4 import ResourceGrant, ResourceOwner, ResourceProvenance


def _opt_float_list(obj: dict[str, Any], key: str) -> list[float] | None:
    val = obj.get(key)
    if val is None:
        return None
    if not isinstance(val, list):
        raise _decode_err(f"field '{key}' must be a list")
    out: list[float] = []
    for item in val:
        if isinstance(item, bool) or not isinstance(item, (int, float)):
            raise _decode_err(f"elements of '{key}' must be numbers")
        f = float(item)
        if not math.isfinite(f):
            raise _decode_err(f"elements of '{key}' must be finite numbers")
        out.append(f)
    return out


# ---------------------------------------------------------------------------
# Verifiable Audit Checkpoints
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class AuditCheckpoint:
    tenant_id: str
    key_id: str = ""
    algorithm: str = ""
    chain_seq: int = 0
    head_hash: str = ""
    public_key_pem: str = ""
    event_count: int = 0
    generated_at: str = ""
    signature: str = ""
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> AuditCheckpoint:
        d = _expect_dict(data, "audit_checkpoint")
        return cls(
            tenant_id=_req_str(d, "tenant_id"),
            key_id=_opt_str(d, "key_id") or "",
            algorithm=_opt_str(d, "algorithm") or "",
            chain_seq=_opt_int(d, "chain_seq") or 0,
            head_hash=_opt_str(d, "head_hash") or "",
            public_key_pem=_opt_str(d, "public_key_pem") or "",
            event_count=_opt_int(d, "event_count") or 0,
            generated_at=_opt_str(d, "generated_at") or "",
            signature=_opt_str(d, "signature") or "",
            raw=dict(d),
        )


# ---------------------------------------------------------------------------
# Just-in-Time Step-Up Approvals
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class ApproverRequirement:
    policy_id: str | None = None
    rule_id: str | None = None
    approver_roles: list[str] = _list_field()
    approver_groups: list[str] = _list_field()

    @classmethod
    def from_wire(cls, data: Any) -> ApproverRequirement:
        d = _expect_dict(data, "approver_requirement")
        return cls(
            policy_id=_opt_str(d, "policy_id"),
            rule_id=_opt_str(d, "rule_id"),
            approver_roles=_str_list(d, "approver_roles"),
            approver_groups=_str_list(d, "approver_groups"),
        )


@dataclass(frozen=True)
class ApprovalRequest:
    id: str
    tenant_id: str
    canonical_uri: str = ""
    plane: str = ""
    resource_id: str | None = None
    action: str | None = None
    args_digest: str | None = None
    principal_id: str | None = None
    actor_id: str | None = None
    access_point_id: str | None = None
    policy_id: str | None = None
    rule_id: str | None = None
    policy_context_hash: str | None = None
    approver_roles: list[str] = _list_field()
    approver_groups: list[str] = _list_field()
    approver_requirements: list[ApproverRequirement] = _list_field()
    require_justification: bool = False
    justification: str | None = None
    status: str = ""
    created_at: str | None = None
    expires_at: str | None = None
    grant_ttl_seconds: int = 0
    grant_expires_at: str | None = None
    max_uses: int = 0
    use_count: int = 0
    decided_by: str | None = None
    decided_at: str | None = None
    decision_reason: str | None = None
    request_id: str | None = None
    revision: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> ApprovalRequest:
        d = _expect_dict(data, "approval_request")
        return cls(
            id=_req_str(d, "id"),
            tenant_id=_req_str(d, "tenant_id"),
            canonical_uri=_opt_str(d, "canonical_uri") or "",
            plane=_opt_str(d, "plane") or "",
            resource_id=_opt_str(d, "resource_id"),
            action=_opt_str(d, "action"),
            args_digest=_opt_str(d, "args_digest"),
            principal_id=_opt_str(d, "principal_id"),
            actor_id=_opt_str(d, "actor_id"),
            access_point_id=_opt_str(d, "access_point_id"),
            policy_id=_opt_str(d, "policy_id"),
            rule_id=_opt_str(d, "rule_id"),
            policy_context_hash=_opt_str(d, "policy_context_hash"),
            approver_roles=_str_list(d, "approver_roles"),
            approver_groups=_str_list(d, "approver_groups"),
            approver_requirements=[
                ApproverRequirement.from_wire(x) for x in _dict_list(d, "approver_requirements")
            ],
            require_justification=_opt_bool(d, "require_justification") or False,
            justification=_opt_str(d, "justification"),
            status=_req_str(d, "status"),
            created_at=_opt_str(d, "created_at"),
            expires_at=_opt_str(d, "expires_at"),
            grant_ttl_seconds=_opt_int(d, "grant_ttl_seconds") or 0,
            grant_expires_at=_opt_str(d, "grant_expires_at"),
            max_uses=_opt_int(d, "max_uses") or 0,
            use_count=_opt_int(d, "use_count") or 0,
            decided_by=_opt_str(d, "decided_by"),
            decided_at=_opt_str(d, "decided_at"),
            decision_reason=_opt_str(d, "decision_reason"),
            request_id=_opt_str(d, "request_id"),
            revision=_opt_int(d, "revision"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ApprovalDecisionRequest:
    reason: str | None = None

    def to_wire(self) -> dict[str, Any]:
        if self.reason is None or self.reason == "":
            return {}
        return {"reason": self.reason}


# ---------------------------------------------------------------------------
# MemPlex Namespaces & Entries
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class MemoryNamespace:
    id: str
    tenant_id: str | None = None
    display_name: str | None = None
    description: str | None = None
    visibility: str = "private"
    owner: ResourceOwner | None = None
    grants: list[ResourceGrant] = _list_field()
    provenance: ResourceProvenance | None = None
    max_entries: int = 0
    max_value_bytes: int = 0
    default_ttl_seconds: int | None = None
    max_ttl_seconds: int = 0
    tags: dict[str, str] = _map_field()
    enable_hooks: bool | None = None
    revision: int = 0
    created_at: str | None = None
    updated_at: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MemoryNamespace:
        d = _expect_dict(data, "memory_namespace")
        owner_raw = _opt_dict(d, "owner")
        prov_raw = _opt_dict(d, "provenance")
        return cls(
            id=_req_str(d, "id"),
            tenant_id=_opt_str(d, "tenant_id"),
            display_name=_opt_str(d, "display_name"),
            description=_opt_str(d, "description"),
            visibility=_req_str(d, "visibility"),
            owner=ResourceOwner.from_wire(owner_raw) if owner_raw is not None else None,
            grants=[ResourceGrant.from_wire(x) for x in _dict_list(d, "grants")],
            provenance=ResourceProvenance.from_wire(prov_raw) if prov_raw is not None else None,
            max_entries=_opt_int(d, "max_entries") or 0,
            max_value_bytes=_opt_int(d, "max_value_bytes") or 0,
            default_ttl_seconds=_opt_int(d, "default_ttl_seconds"),
            max_ttl_seconds=_opt_int(d, "max_ttl_seconds") or 0,
            tags=_str_map(d, "tags"),
            enable_hooks=_opt_bool(d, "enable_hooks"),
            revision=_opt_int(d, "revision") or 0,
            created_at=_opt_str(d, "created_at"),
            updated_at=_opt_str(d, "updated_at"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class CreateMemoryNamespaceRequest:
    id: str
    display_name: str | None = None
    description: str | None = None
    visibility: str | None = None
    owner: ResourceOwner | dict[str, Any] | None = None
    grants: list[ResourceGrant | dict[str, Any]] = _list_field()
    max_entries: int | None = None
    max_value_bytes: int | None = None
    default_ttl_seconds: int | None = None
    max_ttl_seconds: int | None = None
    tags: dict[str, str] = _map_field()
    enable_hooks: bool | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {"id": self.id}
        for key in (
            "display_name",
            "description",
            "visibility",
            "max_entries",
            "max_value_bytes",
            "default_ttl_seconds",
            "max_ttl_seconds",
            "enable_hooks",
        ):
            val = getattr(self, key)
            if val is not None:
                out[key] = val
        if self.owner is not None:
            out["owner"] = _serialize_wire_value(self.owner)
        if self.grants:
            out["grants"] = [_serialize_wire_value(g) for g in self.grants]
        if self.tags:
            out["tags"] = dict(self.tags)
        return out


@dataclass(frozen=True)
class UpdateMemoryNamespaceRequest:
    display_name: str | None = None
    description: str | None = None
    max_entries: int | None = None
    max_value_bytes: int | None = None
    default_ttl_seconds: int | None = None
    max_ttl_seconds: int | None = None
    tags: dict[str, str] | None = None
    clear_tags: bool = False
    enable_hooks: bool | None = None
    expected_revision: int | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        for key in (
            "display_name",
            "description",
            "max_entries",
            "max_value_bytes",
            "default_ttl_seconds",
            "max_ttl_seconds",
            "enable_hooks",
            "expected_revision",
        ):
            val = getattr(self, key)
            if val is not None:
                out[key] = val
        if self.tags is not None:
            out["tags"] = dict(self.tags)
        if self.clear_tags:
            out["clear_tags"] = True
        return out


@dataclass(frozen=True)
class UpdateMemorySharesRequest:
    visibility: str
    grants: list[ResourceGrant | dict[str, Any]] = _list_field()
    owner: ResourceOwner | dict[str, Any] | None = None
    expected_revision: int | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {"visibility": self.visibility}
        if self.grants:
            out["grants"] = [_serialize_wire_value(g) for g in self.grants]
        if self.owner is not None:
            out["owner"] = _serialize_wire_value(self.owner)
        if self.expected_revision is not None:
            out["expected_revision"] = self.expected_revision
        return out


@dataclass(frozen=True)
class MemoryEntry:
    key: str
    tenant_id: str | None = None
    namespace: str = ""
    value: Any = None
    text: str | None = None
    tags: dict[str, str] = _map_field()
    embedding: list[float] | None = None
    content_digest: str | None = None
    written_by_principal: str | None = None
    written_by_actor: str | None = None
    written_by_kind: str | None = None
    source_request_id: str | None = None
    created_at: str | None = None
    updated_at: str | None = None
    expires_at: str | None = None
    revision: int = 0
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MemoryEntry:
        d = _expect_dict(data, "memory_entry")
        return cls(
            key=_req_str(d, "key"),
            tenant_id=_opt_str(d, "tenant_id"),
            namespace=_opt_str(d, "namespace") or "",
            value=copy.deepcopy(d.get("value")),
            text=_opt_str(d, "text"),
            tags=_str_map(d, "tags"),
            embedding=_opt_float_list(d, "embedding"),
            content_digest=_opt_str(d, "content_digest"),
            written_by_principal=_opt_str(d, "written_by_principal"),
            written_by_actor=_opt_str(d, "written_by_actor"),
            written_by_kind=_opt_str(d, "written_by_kind"),
            source_request_id=_opt_str(d, "source_request_id"),
            created_at=_opt_str(d, "created_at"),
            updated_at=_opt_str(d, "updated_at"),
            expires_at=_opt_str(d, "expires_at"),
            revision=_opt_int(d, "revision") or 0,
            raw=dict(d),
        )


@dataclass(frozen=True)
class MemoryEntriesPage:
    entries: list[MemoryEntry] = _list_field()
    next_cursor: str | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MemoryEntriesPage:
        d = _expect_dict(data, "memory_entries_page")
        raw_entries = d.get("entries")
        entries = (
            [MemoryEntry.from_wire(x) for x in _expect_list(raw_entries, "entries")]
            if raw_entries is not None
            else []
        )
        cur = _opt_str(d, "next_cursor")
        return cls(entries=entries, next_cursor=cur or None, raw=dict(d))


@dataclass(frozen=True)
class PutMemoryEntryRequest:
    value: Any = None
    text: str | None = None
    tags: dict[str, str] | None = None
    embedding: list[float] | None = None
    ttl_seconds: int | None = None
    expires_at: str | None = None
    expected_revision: int | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.value is not None:
            out["value"] = copy.deepcopy(self.value)
        if self.text is not None:
            out["text"] = self.text
        if self.tags is not None:
            out["tags"] = dict(self.tags)
        if self.embedding is not None:
            out["embedding"] = list(self.embedding)
        if self.ttl_seconds is not None:
            out["ttl_seconds"] = self.ttl_seconds
        if self.expires_at is not None:
            out["expires_at"] = self.expires_at
        if self.expected_revision is not None:
            out["expected_revision"] = self.expected_revision
        return out


@dataclass(frozen=True)
class SearchMemoryRequest:
    query: str | None = None
    query_embedding: list[float] | None = None
    prefix: str | None = None
    tag: str | None = None
    tags: dict[str, str] | None = None
    limit: int | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.query is not None:
            out["query"] = self.query
        if self.query_embedding is not None:
            out["query_embedding"] = list(self.query_embedding)
        if self.prefix is not None:
            out["prefix"] = self.prefix
        if self.tag is not None:
            out["tag"] = self.tag
        if self.tags is not None:
            out["tags"] = dict(self.tags)
        if self.limit is not None:
            out["limit"] = self.limit
        return out


@dataclass(frozen=True)
class MemorySearchResult:
    score: float
    entry: MemoryEntry
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> MemorySearchResult:
        d = _expect_dict(data, "memory_search_result")
        score = _opt_float(d, "score")
        if score is None:
            raise _decode_err("missing required numeric field 'score'")
        entry_raw = _opt_dict(d, "entry")
        if entry_raw is None:
            raise _decode_err("missing required object field 'entry'")
        return cls(score=score, entry=MemoryEntry.from_wire(entry_raw), raw=dict(d))


# ---------------------------------------------------------------------------
# Workspace Snapshot & Sandbox Attestations
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class WorkspaceSnapshot:
    before_tree_hash: str | None = None
    after_tree_hash: str | None = None
    diff_digest: str | None = None
    snapshot_id: str | None = None
    parent_snapshot_id: str | None = None
    changed_files: int | None = None
    added_files: int | None = None
    modified_files: int | None = None
    deleted_files: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> WorkspaceSnapshot:
        d = _expect_dict(data, "workspace_snapshot")
        return cls(
            before_tree_hash=_opt_str(d, "before_tree_hash"),
            after_tree_hash=_opt_str(d, "after_tree_hash"),
            diff_digest=_opt_str(d, "diff_digest"),
            snapshot_id=_opt_str(d, "snapshot_id"),
            parent_snapshot_id=_opt_str(d, "parent_snapshot_id"),
            changed_files=_opt_int(d, "changed_files"),
            added_files=_opt_int(d, "added_files"),
            modified_files=_opt_int(d, "modified_files"),
            deleted_files=_opt_int(d, "deleted_files"),
            raw=dict(d),
        )

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        for key in (
            "before_tree_hash",
            "after_tree_hash",
            "diff_digest",
            "snapshot_id",
            "parent_snapshot_id",
            "changed_files",
            "added_files",
            "modified_files",
            "deleted_files",
        ):
            val = getattr(self, key)
            if val is not None:
                out[key] = val
        return out


@dataclass(frozen=True)
class SandboxPosture:
    runtime: str = "unknown"
    isolation_level: str = "unknown"
    network_policy: str = "unknown"
    seccomp_enforced: bool | None = None
    read_only_base: bool | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> SandboxPosture:
        d = _expect_dict(data, "sandbox_posture")
        return cls(
            runtime=_opt_str(d, "runtime") or "unknown",
            isolation_level=_opt_str(d, "isolation_level") or "unknown",
            network_policy=_opt_str(d, "network_policy") or "unknown",
            seccomp_enforced=_opt_bool(d, "seccomp_enforced"),
            read_only_base=_opt_bool(d, "read_only_base"),
            raw=dict(d),
        )

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        for key in ("runtime", "isolation_level", "network_policy", "seccomp_enforced", "read_only_base"):
            val = getattr(self, key)
            if val is not None:
                out[key] = val
        return out


@dataclass(frozen=True)
class WorkspaceAttestation:
    id: str
    tenant_id: str
    run_id: str | None = None
    request_id: str | None = None
    access_point_id: str | None = None
    canonical_uri: str | None = None
    principal_id: str | None = None
    actor_id: str | None = None
    workspace: WorkspaceSnapshot = field(default_factory=WorkspaceSnapshot)
    sandbox: SandboxPosture = field(default_factory=SandboxPosture)
    runner_key_id: str | None = None
    runner_public_key_pem: str | None = None
    runner_signature: str | None = None
    signature_status: str = ""
    attestation_hash: str | None = None
    created_at: str | None = None
    revision: int | None = None
    raw: dict[str, Any] = _raw_field()

    @classmethod
    def from_wire(cls, data: Any) -> WorkspaceAttestation:
        d = _expect_dict(data, "workspace_attestation")
        ws_raw = _opt_dict(d, "workspace")
        sb_raw = _opt_dict(d, "sandbox")
        return cls(
            id=_req_str(d, "id"),
            tenant_id=_req_str(d, "tenant_id"),
            run_id=_opt_str(d, "run_id"),
            request_id=_opt_str(d, "request_id"),
            access_point_id=_opt_str(d, "access_point_id"),
            canonical_uri=_opt_str(d, "canonical_uri"),
            principal_id=_opt_str(d, "principal_id"),
            actor_id=_opt_str(d, "actor_id"),
            workspace=WorkspaceSnapshot.from_wire(ws_raw) if ws_raw is not None else WorkspaceSnapshot(),
            sandbox=SandboxPosture.from_wire(sb_raw) if sb_raw is not None else SandboxPosture(),
            runner_key_id=_opt_str(d, "runner_key_id"),
            runner_public_key_pem=_opt_str(d, "runner_public_key_pem"),
            runner_signature=_opt_str(d, "runner_signature"),
            signature_status=_req_str(d, "signature_status"),
            attestation_hash=_opt_str(d, "attestation_hash"),
            created_at=_opt_str(d, "created_at"),
            revision=_opt_int(d, "revision"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class CreateAttestationRequest:
    workspace: WorkspaceSnapshot | dict[str, Any] = field(default_factory=WorkspaceSnapshot)
    sandbox: SandboxPosture | dict[str, Any] = field(default_factory=SandboxPosture)
    id: str | None = None
    run_id: str | None = None
    request_id: str | None = None
    access_point_id: str | None = None
    canonical_uri: str | None = None
    runner_key_id: str | None = None
    runner_public_key_pem: str | None = None
    runner_signature: str | None = None

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "workspace": _serialize_wire_value(self.workspace),
            "sandbox": _serialize_wire_value(self.sandbox),
        }
        for key in (
            "id",
            "run_id",
            "request_id",
            "access_point_id",
            "canonical_uri",
            "runner_key_id",
            "runner_public_key_pem",
            "runner_signature",
        ):
            val = getattr(self, key)
            if val is not None:
                out[key] = val
        return out
