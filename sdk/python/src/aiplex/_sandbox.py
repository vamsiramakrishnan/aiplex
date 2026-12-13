"""Sandbox allocation contracts. Missing meter readings stay unknown."""

from __future__ import annotations

from dataclasses import asdict, dataclass
from typing import Any

from ._codec import _expect_dict, _expect_list, _opt_int, _opt_str, _req_int, _req_str, _str_list


@dataclass(frozen=True)
class SandboxPolicy:
    max_concurrent: int
    max_cpu_millis: int
    max_memory_mib: int
    max_lifetime_seconds: int
    providers: list[str]
    max_per_actor: int | None = None
    image_digests: list[str] | None = None
    egress_digests: list[str] | None = None
    revision: int | None = None
    max_storage_mib: int | None = None

    def to_wire(self) -> dict[str, Any]:
        return {k: v for k, v in asdict(self).items() if v is not None}

    @classmethod
    def from_wire(cls, data: Any) -> SandboxPolicy:
        obj = _expect_dict(data, "sandbox policy")
        return cls(
            max_concurrent=_req_int(obj, "max_concurrent"),
            max_cpu_millis=_req_int(obj, "max_cpu_millis"),
            max_memory_mib=_req_int(obj, "max_memory_mib"),
            max_storage_mib=_opt_int(obj, "max_storage_mib"),
            max_lifetime_seconds=_req_int(obj, "max_lifetime_seconds"),
            providers=_str_list(obj, "providers"),
            max_per_actor=_opt_int(obj, "max_per_actor"),
            image_digests=_str_list(obj, "image_digests"),
            egress_digests=_str_list(obj, "egress_digests"),
            revision=_req_int(obj, "revision"),
        )


@dataclass(frozen=True)
class SandboxReceipt:
    id: str
    outcome: str
    runtime_id: str | None = None
    cpu_millis_seconds: int | None = None
    storage_bytes_seconds: int | None = None

    def to_wire(self) -> dict[str, Any]:
        return {k: v for k, v in asdict(self).items() if v is not None}

    @classmethod
    def from_wire(cls, data: Any) -> SandboxReceipt:
        obj = _expect_dict(data, "sandbox receipt")
        return cls(
            id=_req_str(obj, "id"),
            outcome=_req_str(obj, "outcome"),
            runtime_id=_opt_str(obj, "runtime_id"),
            cpu_millis_seconds=_opt_int(obj, "cpu_millis_seconds"),
            storage_bytes_seconds=_opt_int(obj, "storage_bytes_seconds"),
        )


@dataclass(frozen=True)
class SandboxRequest:
    attempt_id: str | None = None
    parent_id: str | None = None
    provider: str | None = None
    image_digest: str | None = None
    egress_digest: str | None = None
    cpu_millis: int | None = None
    memory_mib: int | None = None
    lifetime_seconds: int | None = None
    id: str | None = None
    generation: int | None = None
    runtime_id: str | None = None
    receipt: SandboxReceipt | None = None
    storage_mib: int | None = None
    parent_generation: int | None = None

    def to_wire(self) -> dict[str, Any]:
        out = {k: v for k, v in asdict(self).items() if v is not None}
        if self.receipt is not None:
            out["receipt"] = self.receipt.to_wire()
        return out


@dataclass(frozen=True)
class SandboxLease:
    actor: str
    state: str
    policy_revision: int
    reserved_at: str
    expires_at: str
    attempt_id: str | None = None
    parent_id: str | None = None
    provider: str | None = None
    image_digest: str | None = None
    egress_digest: str | None = None
    cpu_millis: int | None = None
    memory_mib: int | None = None
    lifetime_seconds: int | None = None
    id: str | None = None
    generation: int | None = None
    runtime_id: str | None = None
    receipt: SandboxReceipt | None = None
    activated_at: str | None = None
    settled_at: str | None = None
    wall_seconds: int | None = None
    unknown_receipt: SandboxReceipt | None = None
    storage_mib: int | None = None
    parent_generation: int | None = None

    @classmethod
    def from_wire(cls, data: Any) -> SandboxLease:
        obj = _expect_dict(data, "sandbox lease")
        receipt, unknown = obj.get("receipt"), obj.get("unknown_receipt")
        return cls(
            actor=_req_str(obj, "actor"),
            state=_req_str(obj, "state"),
            policy_revision=_req_int(obj, "policy_revision"),
            reserved_at=_req_str(obj, "reserved_at"),
            expires_at=_req_str(obj, "expires_at"),
            attempt_id=_opt_str(obj, "attempt_id"),
            parent_id=_opt_str(obj, "parent_id"),
            parent_generation=_opt_int(obj, "parent_generation"),
            provider=_opt_str(obj, "provider"),
            image_digest=_opt_str(obj, "image_digest"),
            egress_digest=_opt_str(obj, "egress_digest"),
            cpu_millis=_opt_int(obj, "cpu_millis"),
            memory_mib=_opt_int(obj, "memory_mib"),
            storage_mib=_opt_int(obj, "storage_mib"),
            lifetime_seconds=_opt_int(obj, "lifetime_seconds"),
            id=_opt_str(obj, "id"),
            generation=_opt_int(obj, "generation"),
            runtime_id=_opt_str(obj, "runtime_id"),
            receipt=SandboxReceipt.from_wire(receipt) if receipt is not None else None,
            activated_at=_opt_str(obj, "activated_at"),
            settled_at=_opt_str(obj, "settled_at"),
            wall_seconds=_opt_int(obj, "wall_seconds"),
            unknown_receipt=SandboxReceipt.from_wire(unknown) if unknown is not None else None,
        )


def _sandbox_leases(data: Any) -> list[SandboxLease]:
    obj = _expect_dict(data, "sandbox leases")
    return [SandboxLease.from_wire(item) for item in _expect_list(obj.get("leases"), "leases")]
