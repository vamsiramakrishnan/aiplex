"""Typed models and wire parsers for the AIPlex HTTP API."""

from __future__ import annotations

import copy
from dataclasses import dataclass, field
from datetime import datetime, timezone
from decimal import Decimal, InvalidOperation
from typing import Any, Callable, ClassVar, Generic, TypeVar

from ._codec import (
    Cost,
    CostTotal,
    _WireModel,
    _assert_canonical_spec,
    _check_wire_keys,
    _cost_total_list,
    _decode_err,
    _dict_list,
    _dict_str_list,
    _expect_dict,
    _expect_list,
    _int_list,
    _int_map,
    _list_field,
    _map_field,
    _opt_bool,
    _opt_dict,
    _opt_float,
    _opt_int,
    _opt_str,
    _opt_str_or_empty,
    _opt_timestamp,
    _parse_cost_fields,
    _raw_field,
    _req_int,
    _req_str,
    _serialize_timestamp,
    _serialize_wire_value,
    _str_dict,
    _str_list,
    _str_map,
    _wire_list,
    _wire_object,
)
from .errors import AiplexError
from ._wire_shapes import SHAPES


@dataclass(frozen=True)
class UsageFilter:
    """Filter parameters for querying usage records and summaries."""

    plane: str | None = None
    provider: str | None = None
    model_id: str | None = None
    tool_name: str | None = None
    actor_id: str | None = None
    principal_id: str | None = None
    client_id: str | None = None
    access_point_id: str | None = None
    caller_kind: str | None = None
    #: Records that drew from this tenant budget.
    budget_id: str | None = None
    status: str | None = None
    source: str | None = None
    error_class: str | None = None
    usage_bound: str | None = None
    batch: bool | None = None
    #: Reported records from one harness (claude-code, codex, gemini-cli).
    harness: str | None = None
    #: allow, deny, transform, error, skipped, or none.
    hook_decision: str | None = None
    #: settled, estimated, reported, cached or unknown.
    cost_basis: str | None = None
    #: included_pool, paygo, or unknown.
    billing_tier: str | None = None
    #: The record of one call, by exact match: AIPlex's request id (the
    #: X-Aiplex-Request-Id response header), the caller's X-Client-Request-Id
    #: and the W3C trace id (32 lower-case hexadecimal characters).
    request_id: str | None = None
    client_request_id: str | None = None
    trace_id: str | None = None
    #: Records carrying every tag pair, sent as tag.<key>=<value>.
    tags: dict[str, str] | None = None
    since: str | None = None
    until: str | None = None
    resource_id: str | None = None
    operation: str | None = None
    skill_name: str | None = None
    resource_digest: str | None = None
    parent_request_id: str | None = None
    policy_id: str | None = None
    policy_rule: str | None = None
    billing_tier: str | None = None
    workflow_loop: str | None = None
    actor_origin: str | None = None

    def to_query(self) -> dict[str, str]:
        """Convert filter fields to query string parameters."""
        params: dict[str, str] = {}
        str_fields = (
            ("plane", self.plane),
            ("provider", self.provider),
            ("model_id", self.model_id),
            ("tool_name", self.tool_name),
            ("resource_id", self.resource_id),
            ("operation", self.operation),
            ("skill", self.skill_name),
            ("resource_digest", self.resource_digest),
            ("parent_request_id", self.parent_request_id),
            ("actor_id", self.actor_id),
            ("principal_id", self.principal_id),
            ("client_id", self.client_id),
            ("access_point_id", self.access_point_id),
            ("caller_kind", self.caller_kind),
            ("budget_id", self.budget_id),
            ("status", self.status),
            ("source", self.source),
            ("error_class", self.error_class),
            ("usage_bound", self.usage_bound),
            ("harness", self.harness),
            ("hook_decision", self.hook_decision),
            ("cost_basis", self.cost_basis),
            ("billing_tier", self.billing_tier),
            ("workflow_loop", self.workflow_loop),
            ("actor_origin", self.actor_origin),
            ("request_id", self.request_id),
            ("client_request_id", self.client_request_id),
            ("trace_id", self.trace_id),
            ("since", self.since),
            ("until", self.until),
            ("policy_id", self.policy_id),
            ("policy_rule", self.policy_rule),
        )
        for name in ("request_id", "client_request_id", "trace_id", "parent_request_id"):
            val = getattr(self, name)
            if val is not None and (not isinstance(val, str) or val.strip() == ""):
                # An empty id would read as "no filter" and match every record.
                raise ValueError(f"{name} must not be empty; leave it as None to not filter")
        for name, value in str_fields:
            if value is not None:
                cleaned = value.strip() if isinstance(value, str) else value
                if cleaned != "":
                    params[name] = cleaned
        if self.batch is not None:
            params["batch"] = "true" if self.batch else "false"
        for key, value in (self.tags or {}).items():
            params["tag." + key] = value
        return params


@dataclass(frozen=True)
class Identity:
    """Authenticated caller identity returned by whoami.

    ``principal_id`` is the canonical identifier; ``email``, ``display_name``
    and ``subject`` are labels of it. In a delegated call ``principal_id`` is
    the subject on whose behalf the call is made and ``actor_id`` /
    ``actor_subject`` name the delegated actor doing the calling; both are
    ``None`` when the call is not delegated. ``authorized_party`` is the OAuth
    client the token was issued to (its ``azp`` claim), ``None`` when the token
    names none. ``raw`` keeps every field the server sent.
    """

    principal_id: str | None = None
    subject: str | None = None
    email: str | None = None
    display_name: str | None = None
    groups: list[str] = field(default_factory=list)
    groups_known: bool | None = None
    domain: str | None = None
    provider: str | None = None
    pool_id: str | None = None
    is_workforce: bool | None = None
    trusted_tags: dict[str, str] = field(default_factory=dict)
    access_levels: list[str] = field(default_factory=list)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)
    actor_id: str | None = None
    actor_subject: str | None = None
    authorized_party: str | None = None

    @classmethod
    def from_wire(cls, data: Any) -> Identity:
        d = _expect_dict(data, "identity")
        return cls(
            principal_id=_opt_str(d, "principal_id"),
            subject=_opt_str(d, "subject"),
            email=_opt_str(d, "email"),
            display_name=_opt_str(d, "display_name"),
            groups=_str_list(d, "groups"),
            groups_known=_opt_bool(d, "groups_known"),
            domain=_opt_str(d, "domain"),
            provider=_opt_str(d, "provider"),
            pool_id=_opt_str(d, "pool_id"),
            is_workforce=_opt_bool(d, "is_workforce"),
            trusted_tags=_str_dict(d, "trusted_tags"),
            access_levels=_str_list(d, "access_levels"),
            raw=dict(d),
            actor_id=_opt_str(d, "actor_id"),
            actor_subject=_opt_str(d, "actor_subject"),
            authorized_party=_opt_str(d, "authorized_party"),
        )


@dataclass(frozen=True)
class Whoami:
    """Caller identity, roles, scopes and the tenant the request resolved to.

    ``tenant_id`` is ``None`` when the server did not report a tenant for the
    request (it could not resolve one, or it predates the field): unknown, not
    "no tenant". ``home_tenant`` is the deployment's home tenant and
    ``tenancy_mode`` is ``"single"`` or ``"multi"``, or ``None`` when the API
    could not establish the mode (unknown, not single-tenant).
    ``deployment_scoped`` is ``None`` when the server did not report it.
    ``raw`` keeps every field the server sent.
    """

    configuration_revision: int | None = None
    identity: Identity | None = None
    roles: list[str] = field(default_factory=list)
    scopes: list[str] = field(default_factory=list)
    group_scopes: list[str] = field(default_factory=list)
    matched_bindings: list[str] = field(default_factory=list)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)
    manual_scopes: list[str] = field(default_factory=list)
    tenant_id: str | None = None
    tenant_unresolved_reason: str | None = None
    home_tenant: str | None = None
    token_expires_at: str | None = None
    tenancy_mode: str | None = None
    deployment_scoped: bool | None = None
    platform: dict[str, Any] | None = None

    @classmethod
    def from_wire(cls, data: Any) -> Whoami:
        d = _expect_dict(data, "whoami")
        ident_raw = d.get("identity")
        ident = Identity.from_wire(ident_raw) if ident_raw is not None else None
        return cls(
            configuration_revision=_opt_int(d, "configuration_revision"),
            identity=ident,
            roles=_str_list(d, "roles"),
            scopes=_str_list(d, "scopes"),
            group_scopes=_str_list(d, "group_scopes"),
            matched_bindings=_str_list(d, "matched_bindings"),
            raw=dict(d),
            manual_scopes=_str_list(d, "manual_scopes"),
            tenant_id=_opt_str(d, "tenant_id"),
            tenant_unresolved_reason=_opt_str(d, "tenant_unresolved_reason"),
            home_tenant=_opt_str(d, "home_tenant"),
            token_expires_at=_opt_str(d, "token_expires_at"),
            tenancy_mode=_opt_str(d, "tenancy_mode"),
            deployment_scoped=_opt_bool(d, "deployment_scoped"),
            platform=_opt_dict(d, "platform"),
        )


@dataclass(frozen=True)
class RoutingBackend:
    """One backend of a routed access-point model."""

    surface_ref: str | None = None
    native_model: str | None = None
    bridge: str | None = None
    weight: int | None = None
    priority: int | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)
    _keys: ClassVar[frozenset[str]] = frozenset({"surface_ref", "native_model", "bridge", "weight", "priority"})

    @classmethod
    def from_wire(cls, data: Any) -> RoutingBackend:
        d = _expect_dict(data, "backend")
        _check_wire_keys(d, cls._keys)
        return cls(surface_ref=_opt_str(d, "surface_ref"), native_model=_opt_str(d, "native_model"),
                   bridge=_opt_str(d, "bridge"), weight=_opt_int(d, "weight"), priority=_opt_int(d, "priority"),
                   raw=copy.deepcopy(d))

    def to_wire(self) -> dict[str, Any]:
        return _wire_object(self.raw, self._keys, {key: getattr(self, key) for key in self._keys})


@dataclass(frozen=True)
class ResponseCacheConfig:
    """Exact-match response cache (off unless present)."""

    ttl: str | None = None
    scope: str | None = None
    max_entry_bytes: int | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)
    _keys: ClassVar[frozenset[str]] = frozenset({"ttl", "scope", "max_entry_bytes"})

    @classmethod
    def from_wire(cls, data: Any) -> ResponseCacheConfig:
        d = _expect_dict(data, "cache")
        _check_wire_keys(d, cls._keys)
        return cls(ttl=_opt_str(d, "ttl"), scope=_opt_str(d, "scope"), max_entry_bytes=_opt_int(d, "max_entry_bytes"), raw=copy.deepcopy(d))

    def to_wire(self) -> dict[str, Any]:
        return _wire_object(self.raw, self._keys, {key: getattr(self, key) for key in self._keys})


@dataclass(frozen=True)
class AccessPointModelCapabilities:
    """Optional capability metadata advertised on an access-point model."""

    input_token_limit: int | None = None
    output_token_limit: int | None = None
    thinking_supported: bool | None = None
    default_tier: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)
    _keys: ClassVar[frozenset[str]] = frozenset({
        "input_token_limit",
        "output_token_limit",
        "thinking_supported",
        "default_tier",
    })

    @classmethod
    def from_wire(cls, data: Any) -> AccessPointModelCapabilities:
        d = _expect_dict(data, "access_point.model.capabilities")
        _check_wire_keys(d, cls._keys)
        return cls(
            input_token_limit=_opt_int(d, "input_token_limit"),
            output_token_limit=_opt_int(d, "output_token_limit"),
            thinking_supported=_opt_bool(d, "thinking_supported"),
            default_tier=_opt_str(d, "default_tier"),
            raw=copy.deepcopy(d),
        )

    def to_wire(self) -> dict[str, Any]:
        return _wire_object(
            self.raw,
            self._keys,
            {
                "input_token_limit": self.input_token_limit,
                "output_token_limit": self.output_token_limit,
                "thinking_supported": self.thinking_supported,
                "default_tier": self.default_tier,
            },
        )


@dataclass(frozen=True)
class AccessPointModel:
    """A named single-backend or routed model, including opaque extensions."""

    name: str | None = None
    surface_ref: str | None = None
    native_model: str | None = None
    bridge: str | None = None
    backends: list[RoutingBackend] = field(default_factory=list)
    routing: dict[str, Any] | None = None
    cache: ResponseCacheConfig | None = None
    capabilities: AccessPointModelCapabilities | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)
    _keys: ClassVar[frozenset[str]] = frozenset({
        "name",
        "surface_ref",
        "native_model",
        "bridge",
        "backends",
        "routing",
        "cache",
        "capabilities",
    })

    @classmethod
    def from_wire(cls, data: Any) -> AccessPointModel:
        d = _expect_dict(data, "access_point.model")
        _check_wire_keys(d, cls._keys)
        return cls(
            name=_opt_str(d, "name"),
            surface_ref=_opt_str(d, "surface_ref"),
            native_model=_opt_str(d, "native_model"),
            bridge=_opt_str(d, "bridge"),
            backends=[RoutingBackend.from_wire(b) for b in _dict_list(d, "backends")],
            routing=copy.deepcopy(_opt_dict(d, "routing")),
            cache=ResponseCacheConfig.from_wire(d["cache"]) if d.get("cache") is not None else None,
            capabilities=(
                AccessPointModelCapabilities.from_wire(d["capabilities"])
                if d.get("capabilities") is not None
                else None
            ),
            raw=copy.deepcopy(d),
        )

    def to_wire(self) -> dict[str, Any]:
        caps = (
            self.capabilities.to_wire()
            if hasattr(self.capabilities, "to_wire")
            else copy.deepcopy(self.capabilities)
            if self.capabilities is not None
            else None
        )
        return _wire_object(
            self.raw,
            self._keys,
            {
                "name": self.name,
                "surface_ref": self.surface_ref,
                "native_model": self.native_model,
                "bridge": self.bridge,
                "backends": _wire_list(self.raw, "backends", [b.to_wire() for b in self.backends]),
                "routing": self.routing,
                "cache": self.cache.to_wire() if self.cache is not None else None,
                "capabilities": caps,
            },
        )


@dataclass(frozen=True)
class AccessPointTool:
    """A tool connection and its additional access-point restrictions."""

    connection_ref: str
    expose: list[str] = field(default_factory=list)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)
    rules: list[dict[str, Any]] = field(default_factory=list)
    _keys: ClassVar[frozenset[str]] = frozenset({"connection_ref", "expose", "rules"})

    @classmethod
    def from_wire(cls, data: Any) -> AccessPointTool:
        d = _expect_dict(data, "access_point.tool")
        _check_wire_keys(d, cls._keys)
        return cls(connection_ref=_req_str(d, "connection_ref"), expose=_str_list(d, "expose"),
                   rules=copy.deepcopy(_dict_list(d, "rules")), raw=copy.deepcopy(d))

    def to_wire(self) -> dict[str, Any]:
        return _wire_object(self.raw, self._keys, {"connection_ref": self.connection_ref,
            "expose": _wire_list(self.raw, "expose", self.expose), "rules": _wire_list(self.raw, "rules", self.rules)})


@dataclass(frozen=True)
class AccessPointSkill:
    """Skill server entry inside an access point specification."""

    instance_ref: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)
    _keys: ClassVar[frozenset[str]] = frozenset({"instance_ref"})

    @classmethod
    def from_wire(cls, data: Any) -> AccessPointSkill:
        d = _expect_dict(data, "access_point.skill")
        _check_wire_keys(d, cls._keys)
        return cls(instance_ref=_opt_str(d, "instance_ref"), raw=copy.deepcopy(d))

    def to_wire(self) -> dict[str, Any]:
        return _wire_object(self.raw, self._keys, {"instance_ref": self.instance_ref})


@dataclass(frozen=True)
class AccessPointAgent:
    """Saved native agent connection exposed under a client-facing name."""

    name: str
    connection_ref: str
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)
    _keys: ClassVar[frozenset[str]] = frozenset({"name", "connection_ref"})

    @classmethod
    def from_wire(cls, data: Any) -> AccessPointAgent:
        d = _expect_dict(data, "access_point.agent")
        _check_wire_keys(d, cls._keys)
        return cls(name=_req_str(d, "name"), connection_ref=_req_str(d, "connection_ref"), raw=copy.deepcopy(d))

    def to_wire(self) -> dict[str, Any]:
        return _wire_object(self.raw, self._keys, {"name": self.name, "connection_ref": self.connection_ref})


@dataclass(frozen=True)
class AccessPointSpec:
    """Full replaceable access-point specification, including unknown extensions.

    Mutate with dataclasses.replace; raw cannot override explicit typed fields.
    Empty telemetry_ack_verbs, like null or omission, uses server defaults.
    """

    id: str
    display_name: str | None = None
    caller_kinds: list[str] = field(default_factory=list)
    subjects: dict[str, Any] | None = None
    models: list[AccessPointModel] = field(default_factory=list)
    tools: list[AccessPointTool] = field(default_factory=list)
    skills: list[AccessPointSkill] = field(default_factory=list)
    qos: dict[str, Any] | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)
    agents: list[AccessPointAgent] = field(default_factory=list)
    memory_namespaces: list[str] = field(default_factory=list)
    min_skill_trust_tier: str | None = None
    min_agent_trust_tier: str | None = None
    skill_rules: list[dict[str, Any]] = field(default_factory=list)
    agent_rules: list[dict[str, Any]] = field(default_factory=list)
    project: str | None = None
    labels: dict[str, str] | None = None
    telemetry_ack_verbs: list[str] | None = None
    max_telemetry_body_bytes: int | None = None
    browser_policy: dict[str, Any] | None = None
    _keys: ClassVar[frozenset[str]] = frozenset({
        "id", "display_name", "caller_kinds", "subjects", "models", "tools", "skills", "agents", "memory_namespaces", "qos",
        "min_skill_trust_tier", "min_agent_trust_tier", "skill_rules", "agent_rules", "project", "labels",
        "telemetry_ack_verbs", "max_telemetry_body_bytes", "browser_policy",
    })

    @classmethod
    def from_wire(cls, data: Any, fallback_id: str | None = None) -> AccessPointSpec:
        d = _expect_dict(data, "access_point.spec")
        _assert_canonical_spec("AccessPoint", d)
        _check_wire_keys(d, cls._keys)
        ap_id = _opt_str(d, "id") or fallback_id
        if ap_id is None:
            raise _decode_err("missing required string field 'id' in access point spec")
        return cls(
            id=ap_id, display_name=_opt_str(d, "display_name"), caller_kinds=_str_list(d, "caller_kinds"),
            subjects=copy.deepcopy(_opt_dict(d, "subjects")),
            models=[AccessPointModel.from_wire(x) for x in _dict_list(d, "models")],
            tools=[AccessPointTool.from_wire(x) for x in _dict_list(d, "tools")],
            skills=[AccessPointSkill.from_wire(x) for x in _dict_list(d, "skills")],
            agents=[AccessPointAgent.from_wire(x) for x in _dict_list(d, "agents")],
            memory_namespaces=_str_list(d, "memory_namespaces"),
            min_skill_trust_tier=_opt_str(d, "min_skill_trust_tier"), min_agent_trust_tier=_opt_str(d, "min_agent_trust_tier"),
            skill_rules=copy.deepcopy(_dict_list(d, "skill_rules")), agent_rules=copy.deepcopy(_dict_list(d, "agent_rules")),
            qos=copy.deepcopy(_opt_dict(d, "qos")), project=_opt_str(d, "project"),
            labels=_str_map(d, "labels") if d.get("labels") is not None else None,
            telemetry_ack_verbs=_str_list(d, "telemetry_ack_verbs") if d.get("telemetry_ack_verbs") is not None else None,
            max_telemetry_body_bytes=_opt_int(d, "max_telemetry_body_bytes"),
            browser_policy=copy.deepcopy(_opt_dict(d, "browser_policy")),
            raw=copy.deepcopy(d),
        )

    def to_wire(self) -> dict[str, Any]:
        """Serialize a full replacement without allowing raw to restore old policy."""
        values = {key: getattr(self, key) for key in self._keys}
        for key in ("models", "tools", "skills", "agents"):
            values[key] = _wire_list(self.raw, key, [x.to_wire() if hasattr(x, "to_wire") else dict(x) for x in getattr(self, key)])
        for key in ("memory_namespaces", "skill_rules", "agent_rules"):
            values[key] = _wire_list(self.raw, key, getattr(self, key))
        result = _wire_object(self.raw, self._keys, values)
        _assert_canonical_spec("AccessPoint", result)
        return result


@dataclass(frozen=True)
class AccessPointRecord:
    """Stored access point record with optimistic concurrency revision."""

    tenant_id: str | None
    kind: str | None
    id: str
    revision: int
    spec: AccessPointSpec
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> AccessPointRecord:
        d = _expect_dict(data, "access_point_record")
        rec_id = _req_str(d, "id")
        rev = _req_int(d, "revision")
        spec_raw = d.get("spec")
        spec = AccessPointSpec.from_wire(spec_raw, fallback_id=rec_id)
        return cls(
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            id=rec_id,
            revision=rev,
            spec=spec,
            raw=dict(d),
        )


@dataclass(frozen=True)
class ConnectModel:
    """Model entry in a connect configuration plan."""

    name: str | None = None
    protocols: list[str] = field(default_factory=list)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> ConnectModel:
        d = _expect_dict(data, "connect.model")
        return cls(
            name=_opt_str(d, "name"),
            protocols=_str_list(d, "protocols"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ConnectSnippet:
    """Configuration or command snippet in a connect plan."""

    title: str | None = None
    language: str | None = None
    content: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> ConnectSnippet:
        d = _expect_dict(data, "connect.snippet")
        return cls(
            title=_opt_str(d, "title"),
            language=_opt_str(d, "language"),
            content=_opt_str(d, "content"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ConnectConfig:
    """Client connection configuration for an access point."""

    access_point_id: str | None = None
    client: str | None = None
    base_urls: dict[str, str] = field(default_factory=dict)
    endpoints: list[dict[str, Any]] = field(default_factory=list)
    models: list[ConnectModel] = field(default_factory=list)
    mcp_url: str | None = None
    mcp_catalog_url: str | None = None
    skills_url: str | None = None
    auth: dict[str, Any] = field(default_factory=dict)
    snippets: list[ConnectSnippet] = field(default_factory=list)
    notes: list[str] = field(default_factory=list)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)
    join_url: str | None = None  # the link for people who should use the access point

    @classmethod
    def from_wire(cls, data: Any) -> ConnectConfig:
        d = _expect_dict(data, "connect_config")
        models_raw = d.get("models")
        models: list[ConnectModel] = []
        if models_raw is not None:
            for item in _expect_list(models_raw, "models"):
                models.append(ConnectModel.from_wire(item))
        snippets_raw = d.get("snippets")
        snippets: list[ConnectSnippet] = []
        if snippets_raw is not None:
            for item in _expect_list(snippets_raw, "snippets"):
                snippets.append(ConnectSnippet.from_wire(item))
        auth_val = _opt_dict(d, "auth")
        return cls(
            access_point_id=_opt_str(d, "access_point_id"),
            client=_opt_str(d, "client"),
            base_urls=_str_dict(d, "base_urls"),
            endpoints=_dict_list(d, "endpoints"),
            models=models,
            mcp_url=_opt_str(d, "mcp_url"),
            mcp_catalog_url=_opt_str(d, "mcp_catalog_url"),
            join_url=_opt_str(d, "join_url"),
            skills_url=_opt_str(d, "skills_url"),
            auth=auth_val if auth_val is not None else {},
            snippets=snippets,
            notes=_str_list(d, "notes"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class UsageCounters:
    """Nullable token usage counters for a single usage record."""

    input_tokens: int | None = None
    output_tokens: int | None = None
    cache_read_tokens: int | None = None
    cache_write_tokens: int | None = None
    reasoning_tokens: int | None = None
    total_tokens: int | None = None
    #: Multimodal modality counters; None when absent or unknown.
    input_text_tokens: int | None = None
    input_audio_tokens: int | None = None
    input_image_tokens: int | None = None
    input_video_tokens: int | None = None
    output_text_tokens: int | None = None
    output_audio_tokens: int | None = None
    output_image_tokens: int | None = None
    audio_input_milliseconds: int | None = None
    voice_session_milliseconds: int | None = None
    video_output_milliseconds: int | None = None
    generated_images: int | None = None
    #: Parts of cache_write_tokens written with each TTL (subsets, never added
    #: to it): 5m and 1h for Anthropic and Bedrock, 30m and 12h for OpenAI.
    cache_write_5m_tokens: int | None = None
    cache_write_1h_tokens: int | None = None
    cache_write_30m_tokens: int | None = None
    cache_write_12h_tokens: int | None = None
    #: Gemini tool-use prompt tokens; not part of input_tokens.
    tool_use_prompt_tokens: int | None = None
    #: A managed tool call's response body size in bytes and its gateway-measured
    #: duration in milliseconds; known only for a complete response.
    tool_response_bytes: int | None = None
    tool_duration_milliseconds: int | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> UsageCounters:
        d = _expect_dict(data, "usage_counters")
        return cls(
            input_tokens=_opt_int(d, "input_tokens"),
            output_tokens=_opt_int(d, "output_tokens"),
            cache_read_tokens=_opt_int(d, "cache_read_tokens"),
            cache_write_tokens=_opt_int(d, "cache_write_tokens"),
            reasoning_tokens=_opt_int(d, "reasoning_tokens"),
            total_tokens=_opt_int(d, "total_tokens"),
            input_text_tokens=_opt_int(d, "input_text_tokens"),
            input_audio_tokens=_opt_int(d, "input_audio_tokens"),
            input_image_tokens=_opt_int(d, "input_image_tokens"),
            input_video_tokens=_opt_int(d, "input_video_tokens"),
            output_text_tokens=_opt_int(d, "output_text_tokens"),
            output_audio_tokens=_opt_int(d, "output_audio_tokens"),
            output_image_tokens=_opt_int(d, "output_image_tokens"),
            audio_input_milliseconds=_opt_int(d, "audio_input_milliseconds"),
            voice_session_milliseconds=_opt_int(d, "voice_session_milliseconds"),
            video_output_milliseconds=_opt_int(d, "video_output_milliseconds"),
            generated_images=_opt_int(d, "generated_images"),
            cache_write_5m_tokens=_opt_int(d, "cache_write_5m_tokens"),
            cache_write_1h_tokens=_opt_int(d, "cache_write_1h_tokens"),
            cache_write_30m_tokens=_opt_int(d, "cache_write_30m_tokens"),
            cache_write_12h_tokens=_opt_int(d, "cache_write_12h_tokens"),
            tool_use_prompt_tokens=_opt_int(d, "tool_use_prompt_tokens"),
            tool_response_bytes=_opt_int(d, "tool_response_bytes"),
            tool_duration_milliseconds=_opt_int(d, "tool_duration_milliseconds"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class Feedback:
    """One feedback entry on a usage record. Append-only; the newest is current."""

    id: str | None = None
    record_id: str | None = None
    by: str | None = None
    created_at: str | None = None
    #: From -1 to 1. None means the field was absent, never "neutral".
    score: float | None = None
    label: str | None = None
    comment: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> Feedback:
        d = _expect_dict(data, "feedback")
        return cls(
            id=_opt_str(d, "id"),
            record_id=_opt_str(d, "record_id"),
            by=_opt_str(d, "by"),
            created_at=_opt_str(d, "created_at"),
            score=_opt_float(d, "score"),
            label=_opt_str(d, "label"),
            comment=_opt_str(d, "comment"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class FeedbackTotals:
    """Latest-feedback totals of a summary group.

    ``average_score`` is None when no record has feedback; records without
    feedback are counted in ``without_feedback`` and are not a neutral score.
    """

    records: int | None = None
    without_feedback: int | None = None
    positive: int | None = None
    negative: int | None = None
    neutral: int | None = None
    average_score: float | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> FeedbackTotals:
        d = _expect_dict(data, "feedback_totals")
        return cls(
            records=_opt_int(d, "records"),
            without_feedback=_opt_int(d, "without_feedback"),
            positive=_opt_int(d, "positive"),
            negative=_opt_int(d, "negative"),
            neutral=_opt_int(d, "neutral"),
            average_score=_opt_float(d, "average_score"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ProductivityMetrics:
    """Productivity telemetry attached to a single usage record."""

    tool_calls_accepted: int | None = None
    tool_calls_modified: int | None = None
    tool_calls_rejected: int | None = None
    pr_correlation_id: str | None = None
    pr_state: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> ProductivityMetrics:
        d = _expect_dict(data, "productivity_metrics")
        return cls(
            tool_calls_accepted=_opt_int(d, "tool_calls_accepted"),
            tool_calls_modified=_opt_int(d, "tool_calls_modified"),
            tool_calls_rejected=_opt_int(d, "tool_calls_rejected"),
            pr_correlation_id=_opt_str(d, "pr_correlation_id"),
            pr_state=_opt_str(d, "pr_state"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class UsageRecord:
    """Single usage ledger record."""

    id: str | None = None
    tenant_id: str | None = None
    started_at: str | None = None
    finished_at: str | None = None
    latency_ms: int | None = None
    plane: str | None = None
    provider: str | None = None
    resource_id: str | None = None
    operation: str | None = None
    model_id: str | None = None
    model_version: str | None = None
    principal_id: str | None = None
    principal_display: str | None = None
    access_point_id: str | None = None
    caller_kind: str | None = None
    request_id: str | None = None
    trace_id: str | None = None
    span_id: str | None = None
    status: str | None = None
    source: str | None = None
    #: Processing tier the provider reported (default, standard, flex, priority, mixed).
    service_tier: str | None = None
    #: Provider-side tool requests by kind; empty when none were reported.
    server_tools: dict[str, int] = field(default_factory=dict)
    streaming: bool | None = None
    http_status: int | None = None
    requests: int | None = None
    usage: UsageCounters | None = None
    cost: Cost | None = None
    #: Reported records: the harness (claude-code, codex, gemini-cli), its
    #: version and its own session id. Labels the sender chose, never identity.
    harness: str | None = None
    harness_version: str | None = None
    session_id: str | None = None
    client_request_id: str | None = None
    caller_span_id: str | None = None
    reported_attributes: dict[str, str] = field(default_factory=dict)
    #: Experiment labels from access point labels and allowlisted headers.
    tags: dict[str, str] = field(default_factory=dict)
    #: Tenant budgets the exchange drew from (own and ancestors).
    budget_ids: list[str] = field(default_factory=list)
    #: Request-hook summary (decision, results); None when no hook ran.
    hooks: dict[str, Any] | None = None
    #: Latest feedback, present on a record fetched with get_usage_record.
    feedback: Feedback | None = None
    #: Routed access-point exchanges: every attempt in order, the backend
    #: that served and the strategy.
    attempts: list[RouteAttempt] = field(default_factory=list)
    backend: RoutingBackend | None = None
    routing_strategy: str | None = None
    #: Response-cache outcome, when the model has a cache.
    cache: CacheInfo | None = None
    #: On a cache hit, the original exchange's usage; not provider usage of
    #: this record (whose usage is zero and cost basis "cached").
    cached_response_usage: UsageCounters | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)
    latency_known: bool | None = None
    resource_version: str | None = None
    resource_digest: str | None = None
    tool_name: str | None = None
    skill_name: str | None = None
    actor_id: str | None = None
    actor_display: str | None = None
    client_id: str | None = None
    caller_groups: list[str] | None = None
    parent_request_id: str | None = None
    quota_attempt_id: str | None = None
    session: bool | None = None
    error_class: str | None = None
    usage_bound: str | None = None
    batch: bool | None = None
    image_size: str | None = None
    image_quality: str | None = None
    provider_limits: dict[str, Any] | None = None
    tool_policy_rule: str | None = None
    root_request_id: str | None = None
    delegation_run_id: str | None = None

    provider_status: int | None = None
    not_sent: bool | None = None
    policy_id: str | None = None
    policy_rule: str | None = None
    audit_policy_rules: list[str] = field(default_factory=list)
    approval_id: str | None = None
    billing_tier: str | None = None
    workflow_loop: str | None = None
    actor_origin: str | None = None
    gross_cost_usd: str | None = None
    net_cost_usd: str | None = None
    discount_id: str | None = None
    discount_pct: str | None = None
    productivity: ProductivityMetrics | None = None

    @classmethod
    def from_wire(cls, data: Any) -> UsageRecord:
        d = _expect_dict(data, "usage_record")
        usage_raw = d.get("usage")
        usage = UsageCounters.from_wire(usage_raw) if usage_raw is not None else None
        cost_raw = d.get("cost")
        cost = Cost.from_wire(cost_raw) if cost_raw is not None else None
        return cls(
            latency_known=_opt_bool(d, "latency_known"),
            resource_version=_opt_str(d, "resource_version"),
            resource_digest=_opt_str(d, "resource_digest"),
            tool_name=_opt_str(d, "tool_name"),
            skill_name=_opt_str(d, "skill_name"),
            actor_id=_opt_str(d, "actor_id"),
            actor_display=_opt_str(d, "actor_display"),
            client_id=_opt_str(d, "client_id"),
            caller_groups=_str_list(d, "caller_groups") if d.get("caller_groups") is not None else None,
            parent_request_id=_opt_str(d, "parent_request_id"),
            root_request_id=_opt_str(d, "root_request_id"),
            delegation_run_id=_opt_str(d, "delegation_run_id"),
            quota_attempt_id=_opt_str(d, "quota_attempt_id"),
            session=_opt_bool(d, "session"),
            error_class=_opt_str(d, "error_class"),
            usage_bound=_opt_str(d, "usage_bound"),
            batch=_opt_bool(d, "batch"),
            not_sent=_opt_bool(d, "not_sent"),
            image_size=_opt_str(d, "image_size"),
            image_quality=_opt_str(d, "image_quality"),
            provider_limits=copy.deepcopy(_opt_dict(d, "provider_limits")),
            tool_policy_rule=_opt_str(d, "tool_policy_rule"),
            policy_id=_opt_str(d, "policy_id"),
            policy_rule=_opt_str(d, "policy_rule"),
            audit_policy_rules=_str_list(d, "audit_policy_rules"),
            approval_id=_opt_str(d, "approval_id"),
            billing_tier=_opt_str(d, "billing_tier"),
            workflow_loop=_opt_str(d, "workflow_loop"),
            actor_origin=_opt_str(d, "actor_origin"),
            gross_cost_usd=_opt_str(d, "gross_cost_usd"),
            net_cost_usd=_opt_str(d, "net_cost_usd"),
            discount_id=_opt_str(d, "discount_id"),
            discount_pct=_opt_str(d, "discount_pct"),
            productivity=ProductivityMetrics.from_wire(d["productivity"]) if d.get("productivity") is not None else None,
            id=_opt_str(d, "id"),
            tenant_id=_opt_str(d, "tenant_id"),
            started_at=_opt_str(d, "started_at"),
            finished_at=_opt_str(d, "finished_at"),
            latency_ms=_opt_int(d, "latency_ms"),
            plane=_opt_str(d, "plane"),
            provider=_opt_str(d, "provider"),
            resource_id=_opt_str(d, "resource_id"),
            operation=_opt_str(d, "operation"),
            model_id=_opt_str(d, "model_id"),
            model_version=_opt_str(d, "model_version"),
            principal_id=_opt_str(d, "principal_id"),
            principal_display=_opt_str(d, "principal_display"),
            access_point_id=_opt_str(d, "access_point_id"),
            caller_kind=_opt_str(d, "caller_kind"),
            request_id=_opt_str(d, "request_id"),
            trace_id=_opt_str(d, "trace_id"),
            span_id=_opt_str(d, "span_id"),
            status=_opt_str(d, "status"),
            source=_opt_str(d, "source"),
            service_tier=_opt_str(d, "service_tier"),
            server_tools=_int_map(d, "server_tools"),
            streaming=_opt_bool(d, "streaming"),
            http_status=_opt_int(d, "http_status"),
            provider_status=_opt_int(d, "provider_status"),
            requests=_opt_int(d, "requests"),
            usage=usage,
            cost=cost,
            harness=_opt_str(d, "harness"),
            harness_version=_opt_str(d, "harness_version"),
            session_id=_opt_str(d, "session_id"),
            client_request_id=_opt_str(d, "client_request_id"),
            caller_span_id=_opt_str(d, "caller_span_id"),
            reported_attributes=_str_map(d, "reported_attributes"),
            tags=_str_map(d, "tags"),
            budget_ids=_str_list(d, "budget_ids"),
            hooks=_opt_dict(d, "hooks"),
            feedback=Feedback.from_wire(d["feedback"]) if d.get("feedback") is not None else None,
            attempts=[RouteAttempt.from_wire(a) for a in _expect_list(d["attempts"], "attempts")] if d.get("attempts") is not None else [],
            backend=RoutingBackend.from_wire(d["backend"]) if d.get("backend") is not None else None,
            routing_strategy=_opt_str(d, "routing_strategy"),
            cache=CacheInfo.from_wire(d["cache"]) if d.get("cache") is not None else None,
            cached_response_usage=UsageCounters.from_wire(d["cached_response_usage"]) if d.get("cached_response_usage") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class RouteAttempt:
    """One attempt of a routed exchange (no content)."""

    surface_ref: str | None = None
    native_model: str | None = None
    outcome: str | None = None
    upstream_status: int | None = None
    retry_after_ms: int | None = None
    duration_ms: int | None = None
    breaker_state: str | None = None
    reason: str | None = None

    @classmethod
    def from_wire(cls, data: Any) -> RouteAttempt:
        d = _expect_dict(data, "attempt")
        return cls(
            surface_ref=_opt_str(d, "surface_ref"),
            native_model=_opt_str(d, "native_model"),
            outcome=_opt_str(d, "outcome"),
            upstream_status=_opt_int(d, "upstream_status"),
            retry_after_ms=_opt_int(d, "retry_after_ms"),
            duration_ms=_opt_int(d, "duration_ms"),
            breaker_state=_opt_str(d, "breaker_state"),
            reason=_opt_str(d, "reason"),
        )


@dataclass(frozen=True)
class CacheInfo:
    """Response-cache outcome of an exchange: hit, miss or bypass."""

    status: str | None = None
    reason: str | None = None
    scope: str | None = None

    @classmethod
    def from_wire(cls, data: Any) -> CacheInfo:
        d = _expect_dict(data, "cache")
        return cls(status=_opt_str(d, "status"), reason=_opt_str(d, "reason"), scope=_opt_str(d, "scope"))


@dataclass(frozen=True)
class UsageRecordPage:
    """Page of usage records with optional pagination cursor."""

    records: list[UsageRecord] = field(default_factory=list)
    next_cursor: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)
    scanned: int | None = None

    @classmethod
    def from_wire(cls, data: Any) -> UsageRecordPage:
        d = _expect_dict(data, "usage_record_page")
        recs_raw = d.get("records")
        records: list[UsageRecord] = []
        if recs_raw is not None:
            for item in _expect_list(recs_raw, "records"):
                records.append(UsageRecord.from_wire(item))
        next_cursor = _opt_str(d, "next_cursor")
        if next_cursor == "":
            next_cursor = None
        return cls(
            records=records,
            scanned=_opt_int(d, "scanned"),
            next_cursor=next_cursor,
            raw=dict(d),
        )


@dataclass(frozen=True)
class ProductivityTotals:
    """Aggregated productivity totals for a usage summary group."""

    tool_calls_accepted: int | None = None
    tool_calls_modified: int | None = None
    tool_calls_rejected: int | None = None
    pr_correlated_events: int | None = None
    tool_acceptance_rate: float | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> ProductivityTotals:
        d = _expect_dict(data, "productivity_totals")
        return cls(
            tool_calls_accepted=_opt_int(d, "tool_calls_accepted"),
            tool_calls_modified=_opt_int(d, "tool_calls_modified"),
            tool_calls_rejected=_opt_int(d, "tool_calls_rejected"),
            pr_correlated_events=_opt_int(d, "pr_correlated_events"),
            tool_acceptance_rate=_opt_float(d, "tool_acceptance_rate"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class UsageSummaryGroup:
    """Single grouped bucket in a usage summary response."""

    key: dict[str, str | None] = field(default_factory=dict)
    labels: dict[str, str] = field(default_factory=dict)
    bucket_start: str | None = None
    records: int | None = None
    requests: int | None = None
    errors: int | None = None
    denied: int | None = None
    unknown_status: int | None = None
    distinct_principals: int | None = None
    distinct_workforce_users: int | None = None
    distinct_actors: int | None = None
    distinct_groups: int | None = None
    success_rate: float | None = None
    p50_latency_ms: int | None = None
    p95_latency_ms: int | None = None
    unknown_usage_records: int | None = None
    bounded_usage_records: int | None = None
    lower_bound_records: int | None = None
    ambiguous_usage_records: int | None = None
    partial_usage_records: int | None = None
    unknown_cost_records: int | None = None
    tokens: dict[str, int] = field(default_factory=dict)
    tokens_unknown: dict[str, int] = field(default_factory=dict)
    modality_tokens: dict[str, Any] = field(default_factory=dict)
    units: dict[str, Any] = field(default_factory=dict)
    unit_records: dict[str, Any] = field(default_factory=dict)
    cost: list[CostTotal] = field(default_factory=list)
    #: Present when the summary asked for feedback.
    feedback: FeedbackTotals | None = None
    batch_records: int | None = None
    #: Answers served from the response cache (cost basis "cached"); not
    #: provider usage and not unknown cost.
    cached_response_records: int | None = None
    cache_hit_ratio: float | None = None
    uncached_input_tokens: int | None = None
    gross_cost_usd: str | None = None
    net_cost_usd: str | None = None
    unknown_gross_cost_records: int | None = None
    unknown_net_cost_records: int | None = None
    productivity: ProductivityTotals | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> UsageSummaryGroup:
        d = _expect_dict(data, "usage_summary_group")
        key_raw = d.get("key")
        key_map: dict[str, str | None] = {}
        if key_raw is not None:
            kd = _expect_dict(key_raw, "key")
            for k, v in kd.items():
                if not isinstance(k, str):
                    raise _decode_err("group key names must be strings")
                if v is None:
                    key_map[k] = None
                elif isinstance(v, str):
                    key_map[k] = v
                elif isinstance(v, bool):
                    key_map[k] = "true" if v else "false"
                else:
                    raise _decode_err(f"group key '{k}' must be string or null")
        return cls(
            key=key_map,
            labels=_str_dict(d, "labels"),
            bucket_start=_opt_str(d, "bucket_start"),
            records=_opt_int(d, "records"),
            requests=_opt_int(d, "requests"),
            errors=_opt_int(d, "errors"),
            denied=_opt_int(d, "denied"),
            unknown_status=_opt_int(d, "unknown_status"),
            distinct_principals=_opt_int(d, "distinct_principals"),
            distinct_workforce_users=_opt_int(d, "distinct_workforce_users"),
            distinct_actors=_opt_int(d, "distinct_actors"),
            distinct_groups=_opt_int(d, "distinct_groups"),
            success_rate=_opt_float(d, "success_rate"),
            p50_latency_ms=_opt_int(d, "p50_latency_ms"),
            p95_latency_ms=_opt_int(d, "p95_latency_ms"),
            unknown_usage_records=_opt_int(d, "unknown_usage_records"),
            bounded_usage_records=_opt_int(d, "bounded_usage_records"),
            lower_bound_records=_opt_int(d, "lower_bound_records"),
            ambiguous_usage_records=_opt_int(d, "ambiguous_usage_records"),
            partial_usage_records=_opt_int(d, "partial_usage_records"),
            unknown_cost_records=_opt_int(d, "unknown_cost_records"),
            tokens=_int_map(d, "tokens"),
            tokens_unknown=_int_map(d, "tokens_unknown"),
            modality_tokens=_opt_dict(d, "modality_tokens") or {},
            units=_opt_dict(d, "units") or {},
            unit_records=_opt_dict(d, "unit_records") or {},
            cost=_cost_total_list(d, "cost"),
            feedback=FeedbackTotals.from_wire(d["feedback"]) if d.get("feedback") is not None else None,
            batch_records=_opt_int(d, "batch_records"),
            cached_response_records=_opt_int(d, "cached_response_records"),
            cache_hit_ratio=_opt_float(d, "cache_hit_ratio"),
            uncached_input_tokens=_opt_int(d, "uncached_input_tokens"),
            gross_cost_usd=_opt_str(d, "gross_cost_usd"),
            net_cost_usd=_opt_str(d, "net_cost_usd"),
            unknown_gross_cost_records=_opt_int(d, "unknown_gross_cost_records"),
            unknown_net_cost_records=_opt_int(d, "unknown_net_cost_records"),
            productivity=ProductivityTotals.from_wire(d["productivity"]) if d.get("productivity") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class UsageSummary:
    """Aggregated usage summary across matching ledger records."""

    group_by: list[str] = field(default_factory=list)
    bucket: str | None = None
    groups: list[UsageSummaryGroup] = field(default_factory=list)
    records_scanned: int | None = None
    truncated: bool | None = None
    completeness: dict[str, Any] | None = None
    #: True when managed and reported records are separate groups.
    source_split: bool | None = None
    #: Reported records left out because they describe a request that has a
    #: managed record. None when the server did not report it (zero is omitted).
    excluded_correlated_reported: int | None = None
    #: How sources were treated, in plain words.
    notes: list[str] = field(default_factory=list)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)
    records_examined: int | None = None
    pages_read: int | None = None
    scan_limit_reason: str | None = None
    licensed_roster_id: str | None = None
    licensed_seats_total: int | None = None
    zero_usage_seats_count: int | None = None

    @classmethod
    def from_wire(cls, data: Any) -> UsageSummary:
        d = _expect_dict(data, "usage_summary")
        groups_raw = d.get("groups")
        groups: list[UsageSummaryGroup] = []
        if groups_raw is not None:
            for item in _expect_list(groups_raw, "groups"):
                groups.append(UsageSummaryGroup.from_wire(item))
        return cls(
            group_by=_str_list(d, "group_by"),
            bucket=_opt_str(d, "bucket"),
            groups=groups,
            records_scanned=_opt_int(d, "records_scanned"),
            records_examined=_opt_int(d, "records_examined"),
            pages_read=_opt_int(d, "pages_read"),
            scan_limit_reason=_opt_str(d, "scan_limit_reason"),
            truncated=_opt_bool(d, "truncated"),
            completeness=_opt_dict(d, "completeness"),
            source_split=_opt_bool(d, "source_split"),
            excluded_correlated_reported=_opt_int(d, "excluded_correlated_reported"),
            notes=_str_list(d, "notes"),
            licensed_roster_id=_opt_str(d, "licensed_roster_id"),
            licensed_seats_total=_opt_int(d, "licensed_seats_total"),
            zero_usage_seats_count=_opt_int(d, "zero_usage_seats_count"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class UsageTotals:
    """Usage rollup totals embedded in overview responses."""

    requests: int | None = None
    records: int | None = None
    errors: int | None = None
    denied: int | None = None
    tokens: dict[str, int] = field(default_factory=dict)
    tokens_unknown: dict[str, int] = field(default_factory=dict)
    cost: list[CostTotal] = field(default_factory=list)
    unknown_cost_records: int | None = None
    bounded_usage_records: int | None = None
    lower_bound_records: int | None = None
    ambiguous_usage_records: int | None = None
    partial_usage_records: int | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> UsageTotals:
        d = _expect_dict(data, "usage_totals")
        return cls(
            requests=_opt_int(d, "requests"),
            records=_opt_int(d, "records"),
            errors=_opt_int(d, "errors"),
            denied=_opt_int(d, "denied"),
            tokens=_int_map(d, "tokens"),
            tokens_unknown=_int_map(d, "tokens_unknown"),
            cost=_cost_total_list(d, "cost"),
            unknown_cost_records=_opt_int(d, "unknown_cost_records"),
            bounded_usage_records=_opt_int(d, "bounded_usage_records"),
            lower_bound_records=_opt_int(d, "lower_bound_records"),
            ambiguous_usage_records=_opt_int(d, "ambiguous_usage_records"),
            partial_usage_records=_opt_int(d, "partial_usage_records"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class ModelPriceRate:
    """Rational price rate (numerator / denominator) for a single usage meter."""

    numerator: int | None = None
    denominator: int | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> ModelPriceRate:
        d = _expect_dict(data, "model_price_rate")
        return cls(
            numerator=_opt_int(d, "numerator"),
            denominator=_opt_int(d, "denominator"),
            raw=dict(d),
        )

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.numerator is not None:
            out["numerator"] = self.numerator
        if self.denominator is not None:
            out["denominator"] = self.denominator
        return out


@dataclass(frozen=True)
class ModelPriceTier:
    """Long-context override: above this total input the whole request uses these meters."""

    above_input_tokens: int | None = None
    meters: dict[str, ModelPriceRate] = field(default_factory=dict)

    @classmethod
    def from_wire(cls, data: Any) -> ModelPriceTier:
        d = _expect_dict(data, "model_price_tier")
        meters: dict[str, ModelPriceRate] = {}
        for k, v in (_opt_dict(d, "meters") or {}).items():
            if v is not None:
                meters[k] = ModelPriceRate.from_wire(v)
        return cls(above_input_tokens=_opt_int(d, "above_input_tokens"), meters=meters)

    def to_wire(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.above_input_tokens is not None:
            out["above_input_tokens"] = self.above_input_tokens
        out["meters"] = {k: r.to_wire() for k, r in self.meters.items()}
        return out


_MODEL_PRICE_KEYS = frozenset({"id", "model_id", "currency", "scale", "meters", "service_tier", "tiers"})


@dataclass(frozen=True)
class ModelPrice:
    """Specification of a model price table entry."""

    id: str
    model_id: str | None = None
    currency: str | None = None
    scale: int | None = None
    meters: dict[str, ModelPriceRate] = field(default_factory=dict)
    #: Matches records served on this tier; without it a price covers standard-tier exchanges.
    service_tier: str | None = None
    #: Long-context overrides, ascending by threshold.
    tiers: list[ModelPriceTier] = field(default_factory=list)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any, fallback_id: str | None = None) -> ModelPrice:
        d = _expect_dict(data, "model_price")
        price_id = _opt_str(d, "id") or fallback_id
        if price_id is None:
            raise _decode_err("missing required string field 'id' in model price")
        meters_raw = d.get("meters")
        meters: dict[str, ModelPriceRate] = {}
        if meters_raw is not None:
            md = _expect_dict(meters_raw, "meters")
            for k, v in md.items():
                if not isinstance(k, str):
                    raise _decode_err("meter names must be strings")
                if v is not None:
                    meters[k] = ModelPriceRate.from_wire(v)
        return cls(
            id=price_id,
            model_id=_opt_str(d, "model_id"),
            currency=_opt_str(d, "currency"),
            scale=_opt_int(d, "scale"),
            meters=meters,
            service_tier=_opt_str(d, "service_tier"),
            tiers=[ModelPriceTier.from_wire(t) for t in _dict_list(d, "tiers")],
            raw=dict(d),
        )

    def to_wire(self) -> dict[str, Any]:
        """Serialize the model price specification to a wire dictionary.

        Fields this class does not model (provider, effective_from and
        effective_until, batch, image_size, image_quality, source and any
        newer field) are written back from ``raw`` unchanged: a price edited
        through the SDK keeps its selectors and effective window.
        """
        out: dict[str, Any] = {"id": self.id}
        for key, value in self.raw.items():
            if key.casefold() not in _MODEL_PRICE_KEYS:
                out[key] = copy.deepcopy(value)
        if self.model_id is not None:
            out["model_id"] = self.model_id
        if self.currency is not None:
            out["currency"] = self.currency
        if self.scale is not None:
            out["scale"] = self.scale
        meters_out: dict[str, Any] = {}
        for k, rate in self.meters.items():
            if rate is not None:
                meters_out[k] = rate.to_wire()
        out["meters"] = meters_out
        if self.service_tier is not None:
            out["service_tier"] = self.service_tier
        if self.tiers:
            out["tiers"] = [t.to_wire() for t in self.tiers]
        return out


@dataclass(frozen=True)
class ModelPriceRecord:
    """Stored model price record with revision."""

    id: str
    revision: int
    tenant_id: str | None
    kind: str | None
    price: ModelPrice
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> ModelPriceRecord:
        d = _expect_dict(data, "model_price_record")
        rec_id = _req_str(d, "id")
        rev = _req_int(d, "revision")
        spec_raw = d.get("spec")
        price = ModelPrice.from_wire(spec_raw if spec_raw is not None else d, fallback_id=rec_id)
        return cls(
            id=rec_id,
            revision=rev,
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            price=price,
            raw=dict(d),
        )


@dataclass(frozen=True)
class ModelSurface:
    """Stored LLM model surface record."""

    id: str
    revision: int
    tenant_id: str | None = None
    kind: str | None = None
    protocol: str | None = None
    provider_id: str | None = None
    models: list[str] = field(default_factory=list)
    #: The full typed specification; None when the record carries no spec.
    spec: ModelSurfaceSpec | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> ModelSurface:
        d = _expect_dict(data, "model_surface")
        rec_id = _req_str(d, "id")
        rev = _req_int(d, "revision")
        spec = _opt_dict(d, "spec") or {}
        surface = _opt_dict(spec, "surface") or {}
        provider = _opt_dict(surface, "provider") or {}
        return cls(
            id=rec_id,
            revision=rev,
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            protocol=_opt_str(surface, "protocol"),
            provider_id=_opt_str(provider, "id"),
            models=_str_list(surface, "models"),
            spec=ModelSurfaceSpec.from_wire(spec) if d.get("spec") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class ToolConnection:
    """Stored MCP tool connection record."""

    id: str
    revision: int
    tenant_id: str | None = None
    kind: str | None = None
    resource_url: str | None = None
    issuer: str | None = None
    client_registration_ref: str | None = None
    client: ToolClientProfile | None = None
    network_profile_ref: str | None = None
    schema_pin: ToolSchemaPinPolicy | None = None
    auth_type: str | None = None
    allowed_tools: list[str] = field(default_factory=list)
    #: The full typed specification; None when the record carries no spec.
    spec: ToolConnectionSpec | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> ToolConnection:
        d = _expect_dict(data, "tool_connection")
        rec_id = _req_str(d, "id")
        rev = _req_int(d, "revision")
        spec = _opt_dict(d, "spec") or {}
        auth = _opt_dict(spec, "auth") or _opt_dict(d, "auth") or {}
        execution = _opt_dict(spec, "execution") or _opt_dict(d, "execution") or {}
        client_raw = d.get("client") if d.get("client") is not None else spec.get("client")
        schema_pin_raw = d.get("schema_pin") if d.get("schema_pin") is not None else spec.get("schema_pin")
        return cls(
            id=rec_id,
            revision=rev,
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            resource_url=_opt_str(d, "resource_url") or _opt_str(spec, "resource_url"),
            issuer=_opt_str(d, "issuer") or _opt_str(spec, "issuer"),
            client_registration_ref=_opt_str(d, "client_registration_ref") or _opt_str(spec, "client_registration_ref"),
            client=ToolClientProfile.from_wire(client_raw) if client_raw is not None else None,
            network_profile_ref=_opt_str(d, "network_profile_ref") or _opt_str(spec, "network_profile_ref"),
            schema_pin=ToolSchemaPinPolicy.from_wire(schema_pin_raw) if schema_pin_raw is not None else None,
            auth_type=_opt_str(auth, "type"),
            allowed_tools=_str_list(execution, "allowed_tools"),
            spec=ToolConnectionSpec.from_wire(spec) if d.get("spec") is not None else None,
            raw=dict(d),
        )


@dataclass(frozen=True)
class OverviewAccessPointSummary:
    """Summary entry for an access point in the overview list."""

    id: str
    display_name: str | None = None
    caller_kinds: list[str] = field(default_factory=list)
    qos_class: str | None = None
    counts: dict[str, int] = field(default_factory=dict)
    quota_coverage_state: str | None = None
    quota_coverage_detail: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> OverviewAccessPointSummary:
        d = _expect_dict(data, "overview_access_point_summary")
        qc = _opt_dict(d, "quota_coverage") or {}
        return cls(
            id=_req_str(d, "id"),
            display_name=_opt_str(d, "display_name"),
            caller_kinds=_str_list(d, "caller_kinds"),
            qos_class=_opt_str(d, "qos_class"),
            counts=_int_map(d, "counts"),
            quota_coverage_state=_opt_str(qc, "state"),
            quota_coverage_detail=_opt_str(qc, "detail"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class OverviewAccessPointPage:
    """Paginated list of access point overview summaries."""

    access_points: list[OverviewAccessPointSummary] = field(default_factory=list)
    next_cursor: str | None = None
    skipped_invalid: int | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> OverviewAccessPointPage:
        d = _expect_dict(data, "overview_access_point_page")
        ap_raw = d.get("access_points")
        aps: list[OverviewAccessPointSummary] = []
        if ap_raw is not None:
            for item in _expect_list(ap_raw, "access_points"):
                aps.append(OverviewAccessPointSummary.from_wire(item))
        next_cursor = _opt_str(d, "next_cursor")
        if next_cursor == "":
            next_cursor = None
        return cls(
            access_points=aps,
            next_cursor=next_cursor,
            skipped_invalid=_opt_int(d, "skipped_invalid"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class OverviewAccessPointDetail:
    """Detailed overview of a single access point."""

    id: str | None = None
    display_name: str | None = None
    revision: int | None = None
    since: str | None = None
    callers: dict[str, Any] | None = None
    resources: dict[str, Any] | None = None
    qos: dict[str, Any] | None = None
    quota: dict[str, Any] | None = None
    balance: dict[str, Any] | None = None
    budgets: dict[str, Any] | None = None
    usage_available: bool | None = None
    usage_truncated: bool | None = None
    usage: UsageTotals | None = None
    notes: list[str] = field(default_factory=list)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> OverviewAccessPointDetail:
        d = _expect_dict(data, "overview_access_point_detail")
        ap = _opt_dict(d, "access_point") or {}
        ap_id = _opt_str(ap, "id") or _opt_str(d, "id")
        display_name = _opt_str(ap, "display_name") or _opt_str(d, "display_name")
        usage_block = _opt_dict(d, "usage")
        usage_available: bool | None = None
        usage_truncated: bool | None = None
        usage_totals: UsageTotals | None = None
        if usage_block is not None:
            usage_available = _opt_bool(usage_block, "available")
            usage_truncated = _opt_bool(usage_block, "truncated")
            total_raw = usage_block.get("total")
            if total_raw is not None:
                usage_totals = UsageTotals.from_wire(total_raw)
        return cls(
            id=ap_id,
            display_name=display_name,
            revision=_opt_int(d, "revision"),
            since=_opt_str(d, "since"),
            callers=_opt_dict(d, "callers"),
            resources=_opt_dict(d, "resources"),
            qos=_opt_dict(d, "qos"),
            quota=_opt_dict(d, "quota"),
            balance=_opt_dict(d, "balance"),
            budgets=_opt_dict(d, "budgets"),
            usage_available=usage_available,
            usage_truncated=usage_truncated,
            usage=usage_totals,
            notes=_str_list(d, "notes"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class OverviewSubject:
    """Subject entry in an overview subjects list."""

    kind: str | None = None
    id: str | None = None
    display_name: str | None = None
    identity: dict[str, Any] | None = None
    access_points: list[str] = field(default_factory=list)
    last_seen: str | None = None
    last_seen_state: str | None = None
    known_from: list[str] = field(default_factory=list)
    usage: UsageTotals | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> OverviewSubject:
        d = _expect_dict(data, "overview_subject")
        usage_raw = d.get("usage")
        usage = UsageTotals.from_wire(usage_raw) if usage_raw is not None else None
        return cls(
            kind=_opt_str(d, "kind"),
            id=_opt_str(d, "id"),
            display_name=_opt_str(d, "display_name"),
            identity=_opt_dict(d, "identity"),
            access_points=_str_list(d, "access_points"),
            last_seen=_opt_str(d, "last_seen"),
            last_seen_state=_opt_str(d, "last_seen_state"),
            known_from=_str_list(d, "known_from"),
            usage=usage,
            raw=dict(d),
        )


@dataclass(frozen=True)
class OverviewSubjectPage:
    """Paginated list of overview subjects for a caller kind."""

    kind: str | None = None
    since: str | None = None
    subjects: list[OverviewSubject] = field(default_factory=list)
    usage_available: bool | None = None
    usage_truncated: bool | None = None
    derived_from: list[str] = field(default_factory=list)
    limitations: list[str] = field(default_factory=list)
    next_cursor: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> OverviewSubjectPage:
        d = _expect_dict(data, "overview_subject_page")
        subj_raw = d.get("subjects")
        subjects: list[OverviewSubject] = []
        if subj_raw is not None:
            for item in _expect_list(subj_raw, "subjects"):
                subjects.append(OverviewSubject.from_wire(item))
        next_cursor = _opt_str(d, "next_cursor")
        if next_cursor == "":
            next_cursor = None
        return cls(
            kind=_opt_str(d, "kind"),
            since=_opt_str(d, "since"),
            subjects=subjects,
            usage_available=_opt_bool(d, "usage_available"),
            usage_truncated=_opt_bool(d, "usage_truncated"),
            derived_from=_str_list(d, "derived_from"),
            limitations=_str_list(d, "limitations"),
            next_cursor=next_cursor,
            raw=dict(d),
        )


@dataclass(frozen=True)
class OverviewSubjectDetail:
    """Detailed overview of a single caller subject."""

    kind: str | None = None
    id: str | None = None
    display_name: str | None = None
    identity: dict[str, Any] | None = None
    aliases: list[str] = field(default_factory=list)
    identity_bindings: list[dict[str, Any]] = field(default_factory=list)
    user_identity_providers: list[dict[str, Any]] = field(default_factory=list)
    access_points: list[dict[str, Any]] = field(default_factory=list)
    access: dict[str, Any] | None = None
    quota: dict[str, Any] | None = None
    budgets: dict[str, Any] | None = None
    since: str | None = None
    last_seen: str | None = None
    last_seen_state: str | None = None
    usage: UsageTotals | None = None
    usage_by_model: list[dict[str, Any]] = field(default_factory=list)
    usage_by_tool: list[dict[str, Any]] = field(default_factory=list)
    notes: list[str] = field(default_factory=list)
    known_from: list[str] = field(default_factory=list)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> OverviewSubjectDetail:
        d = _expect_dict(data, "overview_subject_detail")
        usage_raw = d.get("usage")
        usage = UsageTotals.from_wire(usage_raw) if usage_raw is not None else None
        return cls(
            kind=_opt_str(d, "kind"),
            id=_opt_str(d, "id"),
            display_name=_opt_str(d, "display_name"),
            identity=_opt_dict(d, "identity"),
            aliases=_str_list(d, "aliases"),
            identity_bindings=_dict_list(d, "identity_bindings"),
            user_identity_providers=_dict_list(d, "user_identity_providers"),
            access_points=_dict_list(d, "access_points"),
            access=_opt_dict(d, "access"),
            quota=_opt_dict(d, "quota"),
            budgets=_opt_dict(d, "budgets"),
            since=_opt_str(d, "since"),
            last_seen=_opt_str(d, "last_seen"),
            last_seen_state=_opt_str(d, "last_seen_state"),
            usage=usage,
            usage_by_model=_dict_list(d, "usage_by_model"),
            usage_by_tool=_dict_list(d, "usage_by_tool"),
            notes=_str_list(d, "notes"),
            known_from=_str_list(d, "known_from"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class BudgetStatus:
    """A budget's counters in its current window. Amounts are exact decimal strings."""

    id: str
    unit: str
    limit: str | None = None
    spent: str | None = None
    reserved: str | None = None
    remaining: str | None = None
    display_name: str | None = None
    parent: str | None = None
    currency: str | None = None
    over_limit: bool = False
    window_start: str | None = None
    window_end: str | None = None
    windows: list[dict[str, Any]] = field(default_factory=list)
    partition: str | None = None
    scope_key: str | None = None
    include_tool_calls: bool | None = None
    include_agent_calls: bool | None = None
    include_skill_calls: bool | None = None
    override_group: str | None = None
    precedence: int | None = None
    #: Operator-only; None for a member. Never zero when not reported.
    unknown_cost_requests: int | None = None
    on_unknown_cost: str | None = None
    #: Operator-only. Requests in ``spent`` that were settled with an estimate.
    estimated_requests: int | None = None
    thresholds: list[int] = field(default_factory=list)
    threshold_events: list[dict[str, Any]] = field(default_factory=list)
    children: list[dict[str, Any]] = field(default_factory=list)
    #: Empty when nobody has spent. When they are not known, ``raw`` has no
    #: ``top_spenders`` and a note says why.
    top_spenders: list[dict[str, Any]] = field(default_factory=list)
    licensed_roster_id: str | None = None
    licensed_seats_total: int | None = None
    zero_usage_seats_total: int | None = None
    zero_usage_seats_truncated: bool = False
    zero_usage_seats: list[dict[str, Any]] = field(default_factory=list)
    notes: list[str] = field(default_factory=list)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> BudgetStatus:
        d = _expect_dict(data, "budget_status")
        window = _opt_dict(d, "window") or {}

        def req(key: str) -> str:
            value = d.get(key)
            if not isinstance(value, str):
                raise AiplexError(
                    f"budget_status.{key} must be a string", code="decode_error", status_code=None
                )
            return value

        def dicts(key: str) -> list[dict[str, Any]]:
            value = d.get(key)
            return [dict(x) for x in value if isinstance(x, dict)] if isinstance(value, list) else []

        return cls(
            id=req("id"),
            unit=req("unit"),
            limit=_opt_str(d, "limit"),
            spent=_opt_str(d, "spent"),
            reserved=_opt_str(d, "reserved"),
            remaining=_opt_str(d, "remaining"),
            display_name=_opt_str(d, "display_name"),
            parent=_opt_str(d, "parent"),
            currency=_opt_str(d, "currency"),
            over_limit=bool(_opt_bool(d, "over_limit")),
            window_start=_opt_str(window, "start"),
            window_end=_opt_str(window, "end"),
            windows=dicts("windows"),
            partition=_opt_str(d, "partition"),
            scope_key=_opt_str(d, "scope_key"),
            include_tool_calls=_opt_bool(d, "include_tool_calls"),
            include_agent_calls=_opt_bool(d, "include_agent_calls"),
            include_skill_calls=_opt_bool(d, "include_skill_calls"),
            override_group=_opt_str(d, "override_group"),
            precedence=_opt_int(d, "precedence"),
            unknown_cost_requests=_opt_int(d, "unknown_cost_requests"),
            on_unknown_cost=_opt_str(d, "on_unknown_cost"),
            estimated_requests=_opt_int(d, "estimated_requests"),
            thresholds=_int_list(d, "thresholds"),
            threshold_events=dicts("threshold_events"),
            children=dicts("children"),
            top_spenders=dicts("top_spenders"),
            licensed_roster_id=_opt_str(d, "licensed_roster_id"),
            licensed_seats_total=_opt_int(d, "licensed_seats_total"),
            zero_usage_seats_total=_opt_int(d, "zero_usage_seats_total"),
            zero_usage_seats_truncated=bool(_opt_bool(d, "zero_usage_seats_truncated")),
            zero_usage_seats=dicts("zero_usage_seats"),
            notes=_str_list(d, "notes"),
            raw=dict(d),
        )


# ---------------------------------------------------------------------------
# Administration models: budgets, model surfaces, tool connections, hook
# policies and usage configuration.
#
# These specification types are declared as a field table. ``from_wire`` keeps
# the full JSON in ``raw`` and ``to_wire`` writes it back with the typed fields
# applied on top, so a read-modify-write never drops a field this SDK version
# does not model. A member the server did not send is None (or an empty list),
# never zero or false.
# ---------------------------------------------------------------------------


# ---- budgets ----


@dataclass(frozen=True)
class GroupRef(_WireModel):
    """A source-qualified group from a verified token."""

    source: str | None = None
    id: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"source": ("source", "str"), "id": ("id", "str")}


@dataclass(frozen=True)
class BudgetLimit(_WireModel):
    """What a budget caps. ``amount`` is an exact decimal string."""

    unit: str | None = None
    currency: str | None = None
    amount: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"unit": ("unit", "str"), "currency": ("currency", "str"), "amount": ("amount", "str")}


@dataclass(frozen=True)
class BudgetWindow(_WireModel):
    """Calendar, tumbling or rolling period, including custom reset fields."""

    kind: str | None = None
    unit: str | None = None
    time_zone: str | None = None
    hours: int | None = None
    raw: dict[str, Any] = _raw_field()
    minutes: int | None = None
    day_of_month: int | None = None
    weekday: str | None = None
    reset_hour: int | None = None
    anchor: str | None = None
    _PRESERVE_WIRE_EMPTY = True
    _FIELDS = {
        "minutes": ("minutes", "int"),
        "anchor": ("anchor", "str"),
        "day_of_month": ("day_of_month", "int"),
        "weekday": ("weekday", "str"),
        "reset_hour": ("reset_hour", "int"),
        "kind": ("kind", "str"),
        "unit": ("unit", "str"),
        "time_zone": ("time_zone", "str"),
        "hours": ("hours", "int"),
    }


@dataclass(frozen=True)
class BudgetMembers(_WireModel):
    """Selectors for who draws from a budget; a request draws when any matches."""

    groups: list[GroupRef] | None = field(default_factory=list)
    principals: list[str] | None = field(default_factory=list)
    agents: list[str] | None = field(default_factory=list)
    client_registrations: list[str] | None = field(default_factory=list)
    access_points: list[str] | None = field(default_factory=list)
    projects: list[str] | None = field(default_factory=list)
    raw: dict[str, Any] = _raw_field()
    providers: list[str] | None = field(default_factory=list)
    models: list[str] | None = field(default_factory=list)
    surfaces: list[str] | None = field(default_factory=list)
    model_prefixes: list[str] | None = field(default_factory=list)
    _PRESERVE_WIRE_EMPTY = True
    _FIELDS = {
        "providers": ("providers", "strs"),
        "surfaces": ("surfaces", "strs"),
        "models": ("models", "strs"),
        "model_prefixes": ("model_prefixes", "strs"),
        "groups": ("groups", [GroupRef]),
        "principals": ("principals", "strs"),
        "agents": ("agents", "strs"),
        "client_registrations": ("client_registrations", "strs"),
        "access_points": ("access_points", "strs"),
        "projects": ("projects", "strs"),
    }


@dataclass(frozen=True)
class BudgetWindowSpec(_WireModel):
    """One named limit and period in a multi-window budget."""
    id: str | None = None
    limit: BudgetLimit | None = None
    window: BudgetWindow | None = None
    raw: dict[str, Any] = _raw_field()
    _PRESERVE_WIRE_EMPTY = True
    _FIELDS = {"id": ("id", "str"), "limit": ("limit", BudgetLimit), "window": ("window", BudgetWindow)}


@dataclass(frozen=True)
class Budget(_WireModel):
    """Saved specification of a tenant budget (create it with ``put_budget``)."""

    id: str | None = None
    display_name: str | None = None
    parent: str | None = None
    limit: BudgetLimit | None = None
    window: BudgetWindow | None = None
    members: BudgetMembers | None = None
    #: ``deny`` (server default) or ``allow_and_flag``.
    on_unknown_cost: str | None = None
    thresholds: list[int] | None = field(default_factory=list)
    #: Cost budgets only: also count priced managed tool calls. ``None`` when
    #: the server did not send it (the server default is not to count them).
    include_tool_calls: bool | None = None
    raw: dict[str, Any] = _raw_field()
    windows: list[BudgetWindowSpec] | None = field(default_factory=list)
    partition: str | None = None
    override_group: str | None = None
    counter_scope: str | None = None
    precedence: int | None = None
    include_agent_calls: bool | None = None
    include_skill_calls: bool | None = None
    metering_basis: str | None = None
    self_service_topup: bool | None = None
    refusal_message: str | None = None
    _PRESERVE_WIRE_EMPTY = True
    _FIELDS = {
        "windows": ("windows", [BudgetWindowSpec]),
        "partition": ("partition", "str"),
        "override_group": ("override_group", "str"),
        "counter_scope": ("counter_scope", "str"),
        "precedence": ("precedence", "int"),
        "include_agent_calls": ("include_agent_calls", "bool"),
        "include_skill_calls": ("include_skill_calls", "bool"),
        "metering_basis": ("metering_basis", "str"),
        "self_service_topup": ("self_service_topup", "bool"),
        "refusal_message": ("refusal_message", "str"),
        "id": ("id", "str"),
        "display_name": ("display_name", "str"),
        "parent": ("parent", "str"),
        "limit": ("limit", BudgetLimit),
        "window": ("window", BudgetWindow),
        "members": ("members", BudgetMembers),
        "on_unknown_cost": ("on_unknown_cost", "str"),
        "thresholds": ("thresholds", "ints"),
        "include_tool_calls": ("include_tool_calls", "bool"),
    }


@dataclass(frozen=True)
class BudgetRecord:
    """A stored budget with its revision (the ``If-Match`` token for replace and delete)."""

    id: str
    revision: int
    spec: Budget
    tenant_id: str | None = None
    kind: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)

    @classmethod
    def from_wire(cls, data: Any) -> BudgetRecord:
        d = _expect_dict(data, "budget_record")
        rec_id = _req_str(d, "id")
        spec_raw = d.get("spec")
        if spec_raw is None:
            raise _decode_err("missing required object field 'spec'")
        return cls(
            id=rec_id,
            revision=_req_int(d, "revision"),
            spec=Budget.from_wire(spec_raw),
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            raw=dict(d),
        )


@dataclass(frozen=True)
class BudgetPreviewSubject(_WireModel):
    """A hypothetical caller. Nothing in it is verified."""

    principal: str | None = None
    groups: list[GroupRef] = field(default_factory=list)
    actor_groups: list[GroupRef] = field(default_factory=list)
    agent: str | None = None
    client: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "principal": ("principal", "str"),
        "groups": ("groups", [GroupRef]),
        "actor_groups": ("actor_groups", [GroupRef]),
        "agent": ("agent", "str"),
        "client": ("client", "str"),
    }


@dataclass(frozen=True)
class BudgetPreviewRequest(_WireModel):
    """Asks which budgets a hypothetical request would draw from."""

    subject: BudgetPreviewSubject = field(default_factory=BudgetPreviewSubject)
    access_point: str | None = None
    plane: str | None = None
    provider: str | None = None
    model: str | None = None
    #: A specification validated as if saved and included in the answer; never stored.
    draft: Budget | None = None
    raw: dict[str, Any] = _raw_field()
    surface: str | None = None
    _FIELDS = {
        "subject": ("subject", BudgetPreviewSubject),
        "access_point": ("access_point", "str"),
        "plane": ("plane", "str"),
        "provider": ("provider", "str"),
        "surface": ("surface", "str"),
        "model": ("model", "str"),
        "draft": ("draft", Budget),
    }


@dataclass(frozen=True)
class BudgetPreviewResolvedWindow(_WireModel):
    """One concrete resolved window interval for a matched budget at preview evaluation time."""

    window_id: str | None = None
    window_start: str | None = None
    window_end: str | None = None
    unit: str | None = None
    currency: str | None = None
    limit: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "window_id": ("window_id", "str"),
        "window_start": ("window_start", "optional_timestamp"),
        "window_end": ("window_end", "optional_timestamp"),
        "unit": ("unit", "str"),
        "currency": ("currency", "str"),
        "limit": ("limit", "str"),
    }


@dataclass(frozen=True)
class BudgetPreviewDraw(_WireModel):
    """One budget the hypothetical request would draw from."""

    id: str | None = None
    display_name: str | None = None
    parent: str | None = None
    direct: bool | None = None
    reasons: list[str] = field(default_factory=list)
    via_child: str | None = None
    unit: str | None = None
    currency: str | None = None
    limit: str | None = None
    window: BudgetWindow | None = None
    windows: list[BudgetWindowSpec] = field(default_factory=list)
    partition: str | None = None
    override_group: str | None = None
    precedence: int | None = None
    include_tool_calls: bool | None = None
    include_agent_calls: bool | None = None
    include_skill_calls: bool | None = None
    draft: bool | None = None
    raw: dict[str, Any] = _raw_field()
    counter_scope: str | None = None
    window_start: str | None = None
    window_end: str | None = None
    resolved_windows: list[BudgetPreviewResolvedWindow] = _list_field()
    _FIELDS = {
        "id": ("id", "str"),
        "display_name": ("display_name", "str"),
        "parent": ("parent", "str"),
        "direct": ("direct", "bool"),
        "reasons": ("reasons", "strs"),
        "via_child": ("via_child", "str"),
        "unit": ("unit", "str"),
        "currency": ("currency", "str"),
        "limit": ("limit", "str"),
        "window": ("window", BudgetWindow),
        "windows": ("windows", [BudgetWindowSpec]),
        "window_start": ("window_start", "optional_timestamp"),
        "window_end": ("window_end", "optional_timestamp"),
        "resolved_windows": ("resolved_windows", [BudgetPreviewResolvedWindow]),
        "partition": ("partition", "str"),
        "override_group": ("override_group", "str"),
        "counter_scope": ("counter_scope", "str"),
        "precedence": ("precedence", "int"),
        "include_tool_calls": ("include_tool_calls", "bool"),
        "include_agent_calls": ("include_agent_calls", "bool"),
        "include_skill_calls": ("include_skill_calls", "bool"),
        "draft": ("draft", "bool"),
    }


@dataclass(frozen=True)
class BudgetPreviewSkipped(_WireModel):
    """A matched budget that does not count this plane."""

    id: str | None = None
    reason: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"id": ("id", "str"), "reason": ("reason", "str")}


@dataclass(frozen=True)
class BudgetPreviewDraft(_WireModel):
    """Validation result of the draft specification."""

    valid: bool | None = None
    #: The specification field the error is about.
    field: str | None = None
    error: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"valid": ("valid", "bool"), "field": ("field", "str"), "error": ("error", "str")}


@dataclass(frozen=True)
class BudgetPreviewSuperseded(_WireModel):
    """A matched budget overridden by a higher-precedence member of the same override_group."""

    id: str | None = None
    display_name: str | None = None
    override_group: str | None = None
    precedence: int | None = None
    winner_id: str | None = None
    winner_precedence: int | None = None
    reasons: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "display_name": ("display_name", "str"),
        "override_group": ("override_group", "str"),
        "precedence": ("precedence", "int"),
        "winner_id": ("winner_id", "str"),
        "winner_precedence": ("winner_precedence", "int"),
        "reasons": ("reasons", "strs"),
    }


@dataclass(frozen=True)
class BudgetPreviewConflict(_WireModel):
    """An equal-precedence tie inside an override_group."""

    override_group: str | None = None
    precedence: int | None = None
    budget_ids: list[str] = _list_field()
    message: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "override_group": ("override_group", "str"),
        "precedence": ("precedence", "int"),
        "budget_ids": ("budget_ids", "strs"),
        "message": ("message", "str"),
    }


@dataclass(frozen=True)
class BudgetPreviewOverrideGroup(_WireModel):
    """Precedence resolution summary for one matched override_group."""

    override_group: str | None = None
    winner_id: str | None = None
    winner_precedence: int | None = None
    superseded: list[BudgetPreviewSuperseded] = _list_field()
    conflict: BudgetPreviewConflict | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "override_group": ("override_group", "str"),
        "winner_id": ("winner_id", "str"),
        "winner_precedence": ("winner_precedence", "int"),
        "superseded": ("superseded", [BudgetPreviewSuperseded]),
        "conflict": ("conflict", BudgetPreviewConflict),
    }


@dataclass(frozen=True)
class BudgetPreview(_WireModel):
    """The dry-run answer of ``preview_budget``."""

    hypothetical: bool | None = None
    plane: str | None = None
    access_point: str | None = None
    project: str | None = None
    draws: list[BudgetPreviewDraw] = _list_field()
    skipped: list[BudgetPreviewSkipped] = _list_field()
    draft: BudgetPreviewDraft | None = None
    notes: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()
    surface: str | None = None
    superseded: list[BudgetPreviewSuperseded] = _list_field()
    override_groups: list[BudgetPreviewOverrideGroup] = _list_field()
    conflicts: list[BudgetPreviewConflict] = _list_field()
    _FIELDS = {
        "hypothetical": ("hypothetical", "bool"),
        "plane": ("plane", "str"),
        "access_point": ("access_point", "str"),
        "project": ("project", "str"),
        "surface": ("surface", "str"),
        "draws": ("draws", [BudgetPreviewDraw]),
        "skipped": ("skipped", [BudgetPreviewSkipped]),
        "superseded": ("superseded", [BudgetPreviewSuperseded]),
        "override_groups": ("override_groups", [BudgetPreviewOverrideGroup]),
        "conflicts": ("conflicts", [BudgetPreviewConflict]),
        "draft": ("draft", BudgetPreviewDraft),
        "notes": ("notes", "strs"),
    }


# ---- model surfaces ----


@dataclass(frozen=True)
class ModelProvider(_WireModel):
    """The pinned provider block of a non-Google model surface."""

    id: str | None = None
    base_path: str | None = None
    api_version: str | None = None
    region: str | None = None
    organization: str | None = None
    project: str | None = None
    anthropic_version: str | None = None
    anthropic_betas: list[str] = _list_field()
    stream_usage: str | None = None
    limit_header_passthrough: bool | None = None
    usage_semantics: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "base_path": ("base_path", "str"),
        "api_version": ("api_version", "str"),
        "region": ("region", "str"),
        "organization": ("organization", "str"),
        "project": ("project", "str"),
        "anthropic_version": ("anthropic_version", "str"),
        "anthropic_betas": ("anthropic_betas", "strs"),
        "stream_usage": ("stream_usage", "str"),
        "limit_header_passthrough": ("limit_header_passthrough", "bool"),
        "usage_semantics": ("usage_semantics", "str"),
    }


@dataclass(frozen=True)
class ModelWebSocket(_WireModel):
    """WebSocket session settings. A member left None means the server default."""

    metering: str | None = None
    max_session_seconds: int | None = None
    token_allowance: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "metering": ("metering", "str"),
        "max_session_seconds": ("max_session_seconds", "int"),
        "token_allowance": ("token_allowance", "int"),
    }


@dataclass(frozen=True)
class ModelCapacityPolicy(_WireModel):
    """Advisory enforcement of provider limit signals (per surface and replica)."""

    cooldown_enabled: bool | None = None
    max_cooldown_seconds: int | None = None
    headroom_fraction: float | None = None
    min_weight: int | None = None
    default_weight: int | None = None
    signal_max_age_seconds: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "cooldown_enabled": ("cooldown_enabled", "bool"),
        "max_cooldown_seconds": ("max_cooldown_seconds", "int"),
        "headroom_fraction": ("headroom_fraction", "float"),
        "min_weight": ("min_weight", "int"),
        "default_weight": ("default_weight", "int"),
        "signal_max_age_seconds": ("signal_max_age_seconds", "int"),
    }


@dataclass(frozen=True)
class ModelSurfaceAuth(_WireModel):
    """A credential reference. ``secret_ref`` names a tenant secret, never its value."""

    type: str | None = None
    #: The wire name is ``in`` (a Python keyword).
    in_: str | None = None
    name: str | None = None
    prefix: str | None = None
    secret_ref: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "type": ("type", "str"),
        "in_": ("in", "str"),
        "name": ("name", "str"),
        "prefix": ("prefix", "str"),
        "secret_ref": ("secret_ref", "str"),
    }


@dataclass(frozen=True)
class ModelSurfaceBlock(_WireModel):
    """The ``surface`` block of a model surface specification."""

    id: str | None = None
    protocol: str | None = None
    origin: str | None = None
    models: list[str] = _list_field()
    #: Catalog operations exactly as the provider descriptor returns them.
    operations: list[dict[str, Any]] = _list_field()
    #: Selects a non-Google provider; None is a Google Cloud surface.
    provider: ModelProvider | None = None
    websocket: ModelWebSocket | None = None
    api_version: str | None = None
    project: str | None = None
    location: str | None = None
    publisher: str | None = None
    data_prefixes: list[str] = _list_field()
    agents: list[str] = _list_field()
    endpoint: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "protocol": ("protocol", "str"),
        "origin": ("origin", "str"),
        "models": ("models", "strs"),
        "operations": ("operations", "dicts"),
        "provider": ("provider", ModelProvider),
        "websocket": ("websocket", ModelWebSocket),
        "api_version": ("api_version", "str"),
        "project": ("project", "str"),
        "location": ("location", "str"),
        "publisher": ("publisher", "str"),
        "data_prefixes": ("data_prefixes", "strs"),
        "agents": ("agents", "strs"),
        "endpoint": ("endpoint", "str"),
    }


@dataclass(frozen=True)
class ModelSurfaceSpec(_WireModel):
    """Specification of a model surface. A provider surface has exactly one of
    ``auth`` and ``identity_ref``; the server performs all validation."""

    surface: ModelSurfaceBlock | None = None
    identity_ref: str | None = None
    network_profile_ref: str | None = None
    billing_project: str | None = None
    auth: ModelSurfaceAuth | None = None
    capacity_policy: ModelCapacityPolicy | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "surface": ("surface", ModelSurfaceBlock),
        "identity_ref": ("identity_ref", "str"),
        "network_profile_ref": ("network_profile_ref", "str"),
        "billing_project": ("billing_project", "str"),
        "auth": ("auth", ModelSurfaceAuth),
        "capacity_policy": ("capacity_policy", ModelCapacityPolicy),
    }


@dataclass(frozen=True)
class ProviderLimitWindow(_WireModel):
    """One provider limit window. Unknown members are None, never zero."""

    limit: int | None = None
    remaining: int | None = None
    reset_at: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"limit": ("limit", "int"), "remaining": ("remaining", "int"), "reset_at": ("reset_at", "str")}


@dataclass(frozen=True)
class ModelProviderLimits(_WireModel):
    """The last normalized provider rate-limit observation."""

    provider: str | None = None
    observed_at: str | None = None
    http_status: int | None = None
    classification: str | None = None
    retry_after_ms: int | None = None
    requests: ProviderLimitWindow | None = None
    tokens: ProviderLimitWindow | None = None
    input_tokens: ProviderLimitWindow | None = None
    output_tokens: ProviderLimitWindow | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "provider": ("provider", "str"),
        "observed_at": ("observed_at", "str"),
        "http_status": ("http_status", "int"),
        "classification": ("classification", "str"),
        "retry_after_ms": ("retry_after_ms", "int"),
        "requests": ("requests", ProviderLimitWindow),
        "tokens": ("tokens", ProviderLimitWindow),
        "input_tokens": ("input_tokens", ProviderLimitWindow),
        "output_tokens": ("output_tokens", ProviderLimitWindow),
    }


@dataclass(frozen=True)
class ModelCooldownState(_WireModel):
    """The capacity gate's cooldown phase for a surface."""

    phase: str | None = None
    until: str | None = None
    retry_after_ms: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"phase": ("phase", "str"), "until": ("until", "str"), "retry_after_ms": ("retry_after_ms", "int")}


@dataclass(frozen=True)
class SurfaceCapacityPolicyState(_WireModel):
    """The policy a surface enforces (defaults applied) and its cooldown.
    ``policy`` and ``cooldown`` are None while the policy is off."""

    enabled: bool | None = None
    policy: ModelCapacityPolicy | None = None
    cooldown: ModelCooldownState | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "enabled": ("enabled", "bool"),
        "policy": ("policy", ModelCapacityPolicy),
        "cooldown": ("cooldown", ModelCooldownState),
    }


@dataclass(frozen=True)
class SurfaceCapacity(_WireModel):
    """A surface's last provider limit observation (on the replica that answered)
    and its capacity policy state. Advisory."""

    surface_id: str | None = None
    observed: bool | None = None
    scope: str | None = None
    limits: ModelProviderLimits | None = None
    capacity_policy: SurfaceCapacityPolicyState = field(default_factory=SurfaceCapacityPolicyState)
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "surface_id": ("surface_id", "str"),
        "observed": ("observed", "bool"),
        "scope": ("scope", "str"),
        "limits": ("limits", ModelProviderLimits),
        "capacity_policy": ("capacity_policy", SurfaceCapacityPolicyState),
    }

    @classmethod
    def from_wire(cls, data: Any) -> SurfaceCapacity:
        d = _expect_dict(data, "surface_capacity")
        if d.get("capacity_policy") is None:
            raise _decode_err("missing required object field 'capacity_policy'")
        return super().from_wire(d)  # type: ignore[no-any-return]


# ---- tool connections ----


@dataclass(frozen=True)
class ToolAuth(_WireModel):
    """The auth block of a tool connection. Secrets are references (names in the
    tenant secret namespace), never values."""

    type: str | None = None
    #: The wire name is ``in`` (a Python keyword).
    in_: str | None = None
    name: str | None = None
    prefix: str | None = None
    secret_ref: str | None = None
    username: str | None = None
    token_endpoint: str | None = None
    client_id: str | None = None
    client_secret_ref: str | None = None
    client_auth_method: str | None = None
    scopes: list[str] = _list_field()
    resource: str | None = None
    audience: str | None = None
    subject_token_type: str | None = None
    requested_token_type: str | None = None
    identity_ref: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "type": ("type", "str"),
        "in_": ("in", "str"),
        "name": ("name", "str"),
        "prefix": ("prefix", "str"),
        "secret_ref": ("secret_ref", "str"),
        "username": ("username", "str"),
        "token_endpoint": ("token_endpoint", "str"),
        "client_id": ("client_id", "str"),
        "client_secret_ref": ("client_secret_ref", "str"),
        "client_auth_method": ("client_auth_method", "str"),
        "scopes": ("scopes", "strs"),
        "resource": ("resource", "str"),
        "audience": ("audience", "str"),
        "subject_token_type": ("subject_token_type", "str"),
        "requested_token_type": ("requested_token_type", "str"),
        "identity_ref": ("identity_ref", "str"),
    }


@dataclass(frozen=True)
class ToolRule(_WireModel):
    """A policy rule on tool calls. ``when`` is a CEL boolean expression;
    ``effect`` is ``deny`` or ``allow``; ``message`` is shown to the caller."""

    id: str | None = None
    description: str | None = None
    when: str | None = None
    effect: str | None = None
    message: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "description": ("description", "str"),
        "when": ("when", "str"),
        "effect": ("effect", "str"),
        "message": ("message", "str"),
    }


@dataclass(frozen=True)
class ToolPolicy(_WireModel):
    """Connection-level tool authorization. Patterns are exact names or prefixes
    ending in ``*``; deny wins over allow."""

    allow: list[str] = _list_field()
    deny: list[str] = _list_field()
    read_only: bool | None = None
    rules: list[ToolRule] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "allow": ("allow", "strs"),
        "deny": ("deny", "strs"),
        "read_only": ("read_only", "bool"),
        "rules": ("rules", [ToolRule]),
    }


@dataclass(frozen=True)
class ToolExecution(_WireModel):
    """The managed execution block of a tool connection."""

    #: Execution id; equals the connection id.
    id: str | None = None
    endpoint: str | None = None
    identity_ref: str | None = None
    credential_mode: str | None = None
    allowed_tools: list[str] = _list_field()
    #: ``stateless-json``, ``stateless-streamable-http`` or ``isolated-session``.
    mode: str | None = None
    #: A date such as ``2025-06-18``.
    protocol_version: str | None = None
    #: Bound on a tool response body in bytes; the response-size meter needs it.
    max_response_bytes: int | None = None
    #: Bound on a tool call's duration in seconds; the duration meter needs it.
    max_duration_seconds: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "endpoint": ("endpoint", "str"),
        "identity_ref": ("identity_ref", "str"),
        "credential_mode": ("credential_mode", "str"),
        "allowed_tools": ("allowed_tools", "strs"),
        "mode": ("mode", "str"),
        "protocol_version": ("protocol_version", "str"),
        "max_response_bytes": ("max_response_bytes", "int"),
        "max_duration_seconds": ("max_duration_seconds", "int"),
    }


@dataclass(frozen=True)
class ToolProvenance(_WireModel):
    """The MCP Registry entry a connection was imported from (informational)."""

    registry: str | None = None
    name: str | None = None
    version: str | None = None
    retrieved_at: str | None = None
    sha256: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "registry": ("registry", "str"),
        "name": ("name", "str"),
        "version": ("version", "str"),
        "retrieved_at": ("retrieved_at", "str"),
        "sha256": ("sha256", "str"),
    }


@dataclass(frozen=True)
class ToolClientProfile(_WireModel):
    """OAuth/OIDC client registration profile for an MCP tool connection."""

    id: str | None = None
    name: str | None = None
    redirect_uris: list[str] = _list_field()
    application_type: str | None = None
    metadata_url: str | None = None
    scopes: list[str] = _list_field()
    refresh_tokens: bool | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "name": ("name", "str"),
        "redirect_uris": ("redirect_uris", "strs"),
        "application_type": ("application_type", "str"),
        "metadata_url": ("metadata_url", "str"),
        "scopes": ("scopes", "strs"),
        "refresh_tokens": ("refresh_tokens", "bool"),
    }


@dataclass(frozen=True)
class ToolSchemaPinPolicy(_WireModel):
    """Schema pinning policy on a tool connection (advisory or enforce)."""

    mode: str | None = None
    pins: dict[str, Any] | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"mode": ("mode", "str"), "pins": ("pins", "dict")}


@dataclass(frozen=True)
class ToolConnectionSpec(_WireModel):
    """Specification of a tool connection. Fields this SDK does not model are
    kept from a read and written back unchanged."""

    id: str | None = None
    resource_url: str | None = None
    issuer: str | None = None
    client_registration_ref: str | None = None
    client: ToolClientProfile | None = None
    network_profile_ref: str | None = None
    execution: ToolExecution | None = None
    auth: ToolAuth | None = None
    tools: ToolPolicy | None = None
    schema_pin: ToolSchemaPinPolicy | None = None
    provenance: ToolProvenance | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "resource_url": ("resource_url", "str"),
        "issuer": ("issuer", "str"),
        "client_registration_ref": ("client_registration_ref", "str"),
        "client": ("client", ToolClientProfile),
        "network_profile_ref": ("network_profile_ref", "str"),
        "execution": ("execution", ToolExecution),
        "auth": ("auth", ToolAuth),
        "tools": ("tools", ToolPolicy),
        "schema_pin": ("schema_pin", ToolSchemaPinPolicy),
        "provenance": ("provenance", ToolProvenance),
    }


@dataclass(frozen=True)
class ToolConnectionChange:
    """Partial change descriptor for ``Client.update_tool_connection``."""

    auth: ToolAuth | dict[str, Any] | None = None
    clear_auth: bool = False
    tools: ToolPolicy | dict[str, Any] | None = None
    clear_tools: bool = False
    schema_pin: ToolSchemaPinPolicy | dict[str, Any] | None = None
    clear_schema_pin: bool = False


# ---- request-hook policies ----


@dataclass(frozen=True)
class HookScope(_WireModel):
    """Where a policy applies: ``tenant`` (no id), ``access_point``,
    ``model_surface`` or ``tool_connection``."""

    kind: str | None = None
    id: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"kind": ("kind", "str"), "id": ("id", "str")}


@dataclass(frozen=True)
class RedactRule(_WireModel):
    """A built-in or RE2 pattern and the action (``mask`` or ``deny``) on a match."""

    id: str | None = None
    builtin: str | None = None
    pattern: str | None = None
    action: str | None = None
    placeholder: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "builtin": ("builtin", "str"),
        "pattern": ("pattern", "str"),
        "action": ("action", "str"),
        "placeholder": ("placeholder", "str"),
    }


@dataclass(frozen=True)
class RedactConfig(_WireModel):
    """Configuration of a ``redact`` hook."""

    rules: list[RedactRule] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"rules": ("rules", [RedactRule])}
    _ALWAYS = frozenset({"rules"})


@dataclass(frozen=True)
class SizeLimitConfig(_WireModel):
    """Configuration of a ``size_limit`` hook."""

    max_chars: int | None = None
    max_parts: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"max_chars": ("max_chars", "int"), "max_parts": ("max_parts", "int")}


@dataclass(frozen=True)
class HookHTTPConfig(_WireModel):
    """Configuration of an ``http`` sidecar hook. ``auth_secret_ref`` names a
    secret; only the reference is stored. ``presidio`` and ``llm_guard`` are the
    adapter blocks as sent on the wire."""

    endpoint: str | None = None
    format: str | None = None
    auth_secret_ref: str | None = None
    fail_open: bool | None = None
    presidio: dict[str, Any] | None = None
    llm_guard: dict[str, Any] | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "endpoint": ("endpoint", "str"),
        "format": ("format", "str"),
        "auth_secret_ref": ("auth_secret_ref", "str"),
        "fail_open": ("fail_open", "bool"),
        "presidio": ("presidio", "dict"),
        "llm_guard": ("llm_guard", "dict"),
    }


@dataclass(frozen=True)
class HookModelArmorConfig(_WireModel):
    """Block-only inspection using a regional template and dedicated identity reference."""

    template: str | None = None
    identity_ref: str | None = None
    action: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "template": ("template", "str"),
        "identity_ref": ("identity_ref", "str"),
        "action": ("action", "str"),
    }


@dataclass(frozen=True)
class Hook(_WireModel):
    """One configured hook; set the block that matches ``type``."""

    id: str | None = None
    #: ``redact``, ``size_limit``, ``http`` or ``model_armor``.
    type: str | None = None
    phases: list[str] = _list_field()
    timeout_ms: int | None = None
    on_uninspectable: str | None = None
    message: str | None = None
    redact: RedactConfig | None = None
    size_limit: SizeLimitConfig | None = None
    http: HookHTTPConfig | None = None
    raw: dict[str, Any] = _raw_field()
    model_armor: HookModelArmorConfig | None = None
    _FIELDS = {
        "id": ("id", "str"),
        "type": ("type", "str"),
        "phases": ("phases", "strs"),
        "timeout_ms": ("timeout_ms", "int"),
        "on_uninspectable": ("on_uninspectable", "str"),
        "message": ("message", "str"),
        "redact": ("redact", RedactConfig),
        "size_limit": ("size_limit", SizeLimitConfig),
        "http": ("http", HookHTTPConfig),
        "model_armor": ("model_armor", HookModelArmorConfig),
    }
    _ALWAYS = frozenset({"phases"})


@dataclass(frozen=True)
class HookPolicy(_WireModel):
    """Binds an ordered list of hooks to a scope. The server validates it."""

    id: str | None = None
    description: str | None = None
    scope: HookScope | None = None
    planes: list[str] = _list_field()
    streaming: str | None = None
    non_text: str | None = None
    hooks: list[Hook] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "description": ("description", "str"),
        "scope": ("scope", HookScope),
        "planes": ("planes", "strs"),
        "streaming": ("streaming", "str"),
        "non_text": ("non_text", "str"),
        "hooks": ("hooks", [Hook]),
    }
    _ALWAYS = frozenset({"hooks"})


@dataclass(frozen=True)
class HookPolicyRecord:
    """A stored hook policy with its revision."""

    id: str
    revision: int
    policy: HookPolicy
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)

    @classmethod
    def from_wire(cls, data: Any) -> HookPolicyRecord:
        d = _expect_dict(data, "hook_policy_record")
        spec_raw = d.get("spec")
        if spec_raw is None:
            raise _decode_err("missing required object field 'spec'")
        return cls(
            id=_req_str(d, "id"),
            revision=_req_int(d, "revision"),
            policy=HookPolicy.from_wire(spec_raw),
            raw=dict(d),
        )


@dataclass(frozen=True)
class HookPolicyTest(_WireModel):
    """A dry-run sample. The server never stores it."""

    texts: list[str] = _list_field()
    #: ``request`` (default) or ``response``.
    phase: str | None = None
    #: ``llmplex`` (default) or ``mcplex``.
    plane: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"texts": ("texts", "strs"), "phase": ("phase", "str"), "plane": ("plane", "str")}
    _ALWAYS = frozenset({"texts"})


@dataclass(frozen=True)
class HookRuleCount(_WireModel):
    """A rule identifier and how many times it matched."""

    id: str | None = None
    count: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"id": ("id", "str"), "count": ("count", "int")}


@dataclass(frozen=True)
class HookResult(_WireModel):
    """What one hook decided."""

    id: str | None = None
    type: str | None = None
    phase: str | None = None
    decision: str | None = None
    rules: list[HookRuleCount] = _list_field()
    duration_ms: int | None = None
    fail_open_used: bool | None = None
    raw: dict[str, Any] = _raw_field()
    policy_revision: int | None = None
    _FIELDS = {
        "policy_revision": ("policy_revision", "int"),
        "id": ("id", "str"),
        "type": ("type", "str"),
        "phase": ("phase", "str"),
        "decision": ("decision", "str"),
        "rules": ("rules", [HookRuleCount]),
        "duration_ms": ("duration_ms", "int"),
        "fail_open_used": ("fail_open_used", "bool"),
    }


@dataclass(frozen=True)
class HookPolicyTestResult(_WireModel):
    """What a policy decided on a sample. ``texts`` is the output after
    transforms and is empty when the sample was refused."""

    policy: str | None = None
    phase: str | None = None
    decision: str | None = None
    code: str | None = None
    message: str | None = None
    texts: list[str] = _list_field()
    results: list[HookResult] = _list_field()
    uninspected_parts: int | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "policy": ("policy", "str"),
        "phase": ("phase", "str"),
        "decision": ("decision", "str"),
        "code": ("code", "str"),
        "message": ("message", "str"),
        "texts": ("texts", "strs"),
        "results": ("results", [HookResult]),
        "uninspected_parts": ("uninspected_parts", "int"),
    }


# ---- usage configuration ----


@dataclass(frozen=True)
class UsageConfig(_WireModel):
    """The deployment's usage settings. It carries no secret."""

    #: Link template for a trace viewer; empty when not configured.
    trace_url_template: str | None = None
    feedback: bool | None = None
    feedback_comments: bool | None = None
    #: Tag keys a caller may set with ``X-AIPlex-Tags``.
    tag_keys_allowed: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "trace_url_template": ("trace_url_template", "str"),
        "feedback": ("feedback", "bool"),
        "feedback_comments": ("feedback_comments", "bool"),
        "tag_keys_allowed": ("tag_keys_allowed", "strs"),
    }


@dataclass(frozen=True)
class CapabilityAvailability:
    """Explanatory deployment readiness, never an authorization grant."""
    id: str
    module: str
    enabled: bool
    configured: bool
    ready: bool
    simulated: bool
    state: str
    reason_code: str | None = None
    reason: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> CapabilityAvailability:
        d = _expect_dict(data, "capability")
        flags = {}
        for key in ("enabled", "configured", "ready", "simulated"):
            value = _opt_bool(d, key)
            if value is None:
                raise _decode_err(f"capability.{key} must be a boolean")
            flags[key] = value
        expected = "disabled" if not flags["enabled"] else "simulated" if flags["simulated"] else "ready" if flags["configured"] and flags["ready"] else "unavailable"
        if not _req_str(d, "id") or not _req_str(d, "module"):
            raise _decode_err("capability id and module must not be empty")
        if d.get("state") != expected or (flags["simulated"] and not flags["enabled"]) or (flags["ready"] and (not flags["enabled"] or not flags["configured"] or flags["simulated"])):
            raise _decode_err("contradictory capability availability")
        return cls(id=_req_str(d, "id"), module=_req_str(d, "module"), **flags, state=expected,
                   reason_code=_opt_str(d, "reason_code"), reason=_opt_str(d, "reason"), raw=copy.deepcopy(d))


@dataclass(frozen=True)
class CapabilityList:
    capabilities: list[CapabilityAvailability]

    @classmethod
    def from_wire(cls, data: Any) -> CapabilityList:
        d = _expect_dict(data, "capabilities")
        return cls([CapabilityAvailability.from_wire(x) for x in _expect_list(d.get("capabilities"), "capabilities")])


_RecordT = TypeVar("_RecordT")

@dataclass(frozen=True)
class ResourcePage(Generic[_RecordT]):
    """Explicitly paged resource response. Continue on a nonempty cursor, even without records."""
    records: list[_RecordT]
    next_cursor: str | None = None
    scanned: int | None = None

    @classmethod
    def from_wire(cls, data: Any, parse_record: Callable[[Any], _RecordT]) -> ResourcePage[_RecordT]:
        d = _expect_dict(data, "resource_page")
        recs_raw = d.get("records")
        records = [] if recs_raw is None else _expect_list(recs_raw, "records")
        return cls(records=[parse_record(x) for x in records], next_cursor=_opt_str(d, "next_cursor") or None, scanned=_opt_int(d, "scanned"))


@dataclass(frozen=True)
class AccessPointCallerView:
    """Reduced caller-facing discovery, without saved access-point policy."""
    id: str
    display_name: str | None = None
    endpoints: list[dict[str, Any]] = field(default_factory=list)

    @classmethod
    def from_wire(cls, data: Any) -> AccessPointCallerView:
        d = _expect_dict(data, "access_point_view")
        spec = _opt_dict(d, "spec")
        if spec is None and d.get("endpoints") is not None:
            _expect_list(d.get("endpoints"), "endpoints")
        endpoints = _dict_list(d, "endpoints")
        for endpoint in endpoints:
            _req_str(endpoint, "kind")
            _req_str(endpoint, "url")
        return cls(id=_req_str(d, "id"), display_name=_opt_str(d, "display_name") or (_opt_str(spec, "display_name") if spec else None), endpoints=copy.deepcopy(endpoints))


# ---- access policies ----


AccessPolicyGroupRef = GroupRef


@dataclass(frozen=True)
class AccessPolicyScope(_WireModel):
    """Where an access policy applies: ``tenant``, ``access_point``, ``model_surface``, or ``tool_connection``."""

    kind: str = ""
    id: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {"kind": ("kind", "str_or_empty"), "id": ("id", "str")}


@dataclass(frozen=True)
class AccessPolicySubjectSpec(_WireModel):
    """Selectors matching verified callers on a policy or rule."""

    any: bool | None = None
    principals: list[str] = _list_field()
    subjects: list[str] = _list_field()
    groups: list[AccessPolicyGroupRef] = _list_field()
    roles: list[str] = _list_field()
    workloads: list[str] = _list_field()
    scopes: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "any": ("any", "bool"),
        "principals": ("principals", "strs"),
        "subjects": ("subjects", "strs"),
        "groups": ("groups", [AccessPolicyGroupRef]),
        "roles": ("roles", "strs"),
        "workloads": ("workloads", "strs"),
        "scopes": ("scopes", "strs"),
    }


@dataclass(frozen=True)
class AccessPolicyTargetSpec(_WireModel):
    """Selectors matching target models, surfaces, tools, skills, or agents."""

    any: bool | None = None
    models: list[str] = _list_field()
    native_models: list[str] = _list_field()
    providers: list[str] = _list_field()
    surfaces: list[str] = _list_field()
    protocols: list[str] = _list_field()
    operations: list[str] = _list_field()
    model_labels: dict[str, list[str]] = field(default_factory=dict)
    connections: list[str] = _list_field()
    tools: list[str] = _list_field()
    tool_sets: list[str] = _list_field()
    skills: list[str] = _list_field()
    agents: list[str] = _list_field()
    access_points: list[str] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "any": ("any", "bool"),
        "models": ("models", "strs"),
        "native_models": ("native_models", "strs"),
        "providers": ("providers", "strs"),
        "surfaces": ("surfaces", "strs"),
        "protocols": ("protocols", "strs"),
        "operations": ("operations", "strs"),
        "model_labels": ("model_labels", "dict_str_list"),
        "connections": ("connections", "strs"),
        "tools": ("tools", "strs"),
        "tool_sets": ("tool_sets", "strs"),
        "skills": ("skills", "strs"),
        "agents": ("agents", "strs"),
        "access_points": ("access_points", "strs"),
    }


@dataclass(frozen=True)
class AccessPolicyRule(_WireModel):
    """A single structured and optional CEL rule inside an access policy."""

    id: str | None = None
    description: str | None = None
    planes: list[str] = _list_field()
    effect: str | None = None
    approval: dict[str, Any] | None = None
    subjects: AccessPolicySubjectSpec | None = None
    except_subjects: AccessPolicySubjectSpec | None = None
    targets: AccessPolicyTargetSpec | None = None
    when: str | None = None
    message: str | None = None
    expires_at: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "description": ("description", "str"),
        "planes": ("planes", "strs"),
        "effect": ("effect", "str"),
        "approval": ("approval", "dict"),
        "subjects": ("subjects", AccessPolicySubjectSpec),
        "except_subjects": ("except", AccessPolicySubjectSpec),
        "targets": ("targets", AccessPolicyTargetSpec),
        "when": ("when", "str"),
        "message": ("message", "str"),
        "expires_at": ("expires_at", "optional_timestamp"),
    }


@dataclass(frozen=True)
class AccessPolicy(_WireModel):
    """Tenant-scoped, fail-closed, multi-plane access policy specification."""

    id: str | None = None
    description: str | None = None
    scope: AccessPolicyScope | None = None
    planes: list[str] = _list_field()
    mode: str | None = None
    default_effect: str | None = None
    subjects: AccessPolicySubjectSpec | None = None
    rules: list[AccessPolicyRule] = _list_field()
    expires_at: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "description": ("description", "str"),
        "scope": ("scope", AccessPolicyScope),
        "planes": ("planes", "strs"),
        "mode": ("mode", "str"),
        "default_effect": ("default_effect", "str"),
        "subjects": ("subjects", AccessPolicySubjectSpec),
        "rules": ("rules", [AccessPolicyRule]),
        "expires_at": ("expires_at", "optional_timestamp"),
    }


@dataclass(frozen=True)
class AccessPolicyRecord:
    """Stored access policy record with optimistic concurrency revision."""

    id: str
    revision: int
    spec: AccessPolicy
    tenant_id: str | None = None
    kind: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)

    @classmethod
    def from_wire(cls, data: Any) -> AccessPolicyRecord:
        d = _expect_dict(data, "access_policy_record")
        rec_id = _req_str(d, "id")
        rev = _req_int(d, "revision")
        spec_raw = d.get("spec")
        if spec_raw is None:
            raise _decode_err("missing required object field 'spec'")
        return cls(
            id=rec_id,
            revision=rev,
            spec=AccessPolicy.from_wire(spec_raw),
            tenant_id=_opt_str(d, "tenant_id"),
            kind=_opt_str(d, "kind"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class AccessPolicyRecordPage:
    """Page of access policy records with optional pagination cursor."""

    records: list[AccessPolicyRecord] = field(default_factory=list)
    next_cursor: str | None = None
    scanned: int | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)

    @classmethod
    def from_wire(cls, data: Any) -> AccessPolicyRecordPage:
        d = _expect_dict(data, "access_policy_record_page")
        recs_raw = d.get("records")
        records: list[AccessPolicyRecord] = []
        if recs_raw is not None:
            for item in _expect_list(recs_raw, "records"):
                records.append(AccessPolicyRecord.from_wire(item))
        next_cursor = _opt_str(d, "next_cursor")
        if next_cursor == "":
            next_cursor = None
        return cls(
            records=records,
            next_cursor=next_cursor,
            scanned=_opt_int(d, "scanned"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class AccessPolicyDecision(_WireModel):
    """Outcome of evaluating a single access policy or rule."""

    allowed: bool | None = None
    decision: str | None = None
    requires_approval: bool | None = None
    approval: dict[str, Any] | None = None
    approval_requirements: list[dict[str, Any]] = _list_field()
    class_: str | None = None
    reason: str | None = None
    policy_id: str | None = None
    rule_id: str | None = None
    mode: str | None = None
    scope: AccessPolicyScope | None = None
    message: str | None = None
    error: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "allowed": ("allowed", "bool"),
        "decision": ("decision", "str"),
        "requires_approval": ("requires_approval", "bool"),
        "approval": ("approval", "dict"),
        "approval_requirements": ("approval_requirements", "dicts"),
        "class_": ("class", "str"),
        "reason": ("reason", "str"),
        "policy_id": ("policy_id", "str"),
        "rule_id": ("rule_id", "str"),
        "mode": ("mode", "str"),
        "scope": ("scope", AccessPolicyScope),
        "message": ("message", "str"),
        "error": ("error", "str"),
    }

    @property
    def error_class(self) -> str | None:
        return self.class_


@dataclass(frozen=True)
class AccessPolicyStackDecision(_WireModel):
    """Outcome of evaluating a hierarchical access-policy stack."""

    allowed: bool | None = None
    decision: str | None = None
    requires_approval: bool | None = None
    approval: dict[str, Any] | None = None
    approval_requirements: list[dict[str, Any]] = _list_field()
    class_: str | None = None
    reason: str | None = None
    policy_id: str | None = None
    rule_id: str | None = None
    scope: AccessPolicyScope | None = None
    message: str | None = None
    error: str | None = None
    evaluated: int | None = None
    matched: list[AccessPolicyDecision] = _list_field()
    audit_hits: list[AccessPolicyDecision] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "allowed": ("allowed", "bool"),
        "decision": ("decision", "str"),
        "requires_approval": ("requires_approval", "bool"),
        "approval": ("approval", "dict"),
        "approval_requirements": ("approval_requirements", "dicts"),
        "class_": ("class", "str"),
        "reason": ("reason", "str"),
        "policy_id": ("policy_id", "str"),
        "rule_id": ("rule_id", "str"),
        "scope": ("scope", AccessPolicyScope),
        "message": ("message", "str"),
        "error": ("error", "str"),
        "evaluated": ("evaluated", "int"),
        "matched": ("matched", [AccessPolicyDecision]),
        "audit_hits": ("audit_hits", [AccessPolicyDecision]),
    }

    @property
    def error_class(self) -> str | None:
        return self.class_


@dataclass(frozen=True)
class AccessPolicyModelFacts(_WireModel):
    """Target model metadata evaluated during access-policy projection."""

    id: str | None = None
    alias: str | None = None
    native_model: str | None = None
    provider: str | None = None
    protocol: str | None = None
    operation: str | None = None
    surface_id: str | None = None
    labels: dict[str, str] = field(default_factory=dict)
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "id": ("id", "str"),
        "alias": ("alias", "str"),
        "native_model": ("native_model", "str"),
        "provider": ("provider", "str"),
        "protocol": ("protocol", "str"),
        "operation": ("operation", "str"),
        "surface_id": ("surface_id", "str"),
        "labels": ("labels", "str_map"),
    }


@dataclass(frozen=True)
class AccessPolicyProjectedModel(_WireModel):
    """Projected access-policy outcome for one model under a caller group."""

    model: AccessPolicyModelFacts | None = None
    allowed: bool | None = None
    conditional: bool | None = None
    class_: str | None = None
    reason: str | None = None
    policy_id: str | None = None
    rule_id: str | None = None
    scope: AccessPolicyScope | None = None
    message: str | None = None
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "model": ("model", AccessPolicyModelFacts),
        "allowed": ("allowed", "bool"),
        "conditional": ("conditional", "bool"),
        "class_": ("class", "str"),
        "reason": ("reason", "str"),
        "policy_id": ("policy_id", "str"),
        "rule_id": ("rule_id", "str"),
        "scope": ("scope", AccessPolicyScope),
        "message": ("message", "str"),
    }

    @property
    def error_class(self) -> str | None:
        return self.class_


@dataclass(frozen=True)
class AccessPolicyGroupProjection(_WireModel):
    """Effective allowed and denied models for one group on an access point."""

    group: AccessPolicyGroupRef | None = None
    allowed: list[AccessPolicyProjectedModel] = _list_field()
    denied: list[AccessPolicyProjectedModel] = _list_field()
    raw: dict[str, Any] = _raw_field()
    _FIELDS = {
        "group": ("group", AccessPolicyGroupRef),
        "allowed": ("allowed", [AccessPolicyProjectedModel]),
        "denied": ("denied", [AccessPolicyProjectedModel]),
    }


@dataclass(frozen=True)
class AccessPolicyExplainRequest:
    """Dry-run request evaluating the tenant policy stack and an optional candidate policy."""

    input: dict[str, Any] | Any = field(default_factory=dict)
    candidate: AccessPolicy | dict[str, Any] | None = None
    raw: dict[str, Any] = _raw_field()
    _KEYS: ClassVar[frozenset[str]] = frozenset({"input", "candidate"})

    @classmethod
    def from_wire(cls, data: Any) -> AccessPolicyExplainRequest:
        d = _expect_dict(data, "access_policy_explain_request")
        _check_wire_keys(d, cls._KEYS)
        inp = copy.deepcopy(_opt_dict(d, "input") or {})
        cand_raw = d.get("candidate")
        candidate = AccessPolicy.from_wire(cand_raw) if cand_raw is not None else None
        return cls(input=inp, candidate=candidate, raw=copy.deepcopy(d))

    def to_wire(self) -> dict[str, Any]:
        if hasattr(self.input, "to_wire"):
            inp = self.input.to_wire()
        elif isinstance(self.input, dict):
            inp = _serialize_wire_value(self.input)
        else:
            raise ValueError("input must be a dict or wire-serializable object")
        if self.candidate is None:
            cand = None
        elif hasattr(self.candidate, "to_wire"):
            cand = self.candidate.to_wire()
        elif isinstance(self.candidate, dict):
            cand = _serialize_wire_value(self.candidate)
        else:
            raise ValueError("candidate must be an AccessPolicy, dict, or None")
        return _wire_object(self.raw, self._KEYS, {"input": inp, "candidate": cand})


@dataclass(frozen=True)
class AccessPolicyProjectRequest:
    """Dry-run request computing effective allowed and denied models for a group on an access point."""

    access_point_id: str = ""
    group: AccessPolicyGroupRef | dict[str, Any] = field(default_factory=AccessPolicyGroupRef)
    now: str | datetime | None = None
    raw: dict[str, Any] = _raw_field()
    _KEYS: ClassVar[frozenset[str]] = frozenset({"access_point_id", "group", "now"})

    @classmethod
    def from_wire(cls, data: Any) -> AccessPolicyProjectRequest:
        d = _expect_dict(data, "access_policy_project_request")
        _check_wire_keys(d, cls._KEYS)
        grp_raw = d.get("group")
        group = AccessPolicyGroupRef.from_wire(grp_raw) if grp_raw is not None else AccessPolicyGroupRef()
        return cls(
            access_point_id=_opt_str(d, "access_point_id") or "",
            group=group,
            now=_opt_timestamp(d, "now"),
            raw=copy.deepcopy(d),
        )

    def to_wire(self) -> dict[str, Any]:
        if hasattr(self.group, "to_wire"):
            grp = self.group.to_wire()
        elif isinstance(self.group, dict):
            grp = _serialize_wire_value(self.group)
        else:
            raise ValueError("group must be an AccessPolicyGroupRef or dict")
        now_val = _serialize_timestamp(self.now) if self.now is not None else None
        return _wire_object(
            self.raw,
            self._KEYS,
            {"access_point_id": self.access_point_id, "group": grp, "now": now_val},
        )


@dataclass(frozen=True)
class AccessPolicyTestRequest:
    """Dry-run request evaluating a saved or inline access policy against sample facts."""

    input: dict[str, Any] | Any = field(default_factory=dict)
    policy: AccessPolicy | dict[str, Any] | None = None
    raw: dict[str, Any] = _raw_field()
    _KEYS: ClassVar[frozenset[str]] = frozenset({"policy", "input"})

    @classmethod
    def from_wire(cls, data: Any) -> AccessPolicyTestRequest:
        d = _expect_dict(data, "access_policy_test_request")
        _check_wire_keys(d, cls._KEYS)
        inp = copy.deepcopy(_opt_dict(d, "input") or {})
        pol_raw = d.get("policy")
        policy = AccessPolicy.from_wire(pol_raw) if pol_raw is not None else None
        return cls(input=inp, policy=policy, raw=copy.deepcopy(d))

    def to_wire(self) -> dict[str, Any]:
        if hasattr(self.input, "to_wire"):
            inp = self.input.to_wire()
        elif isinstance(self.input, dict):
            inp = _serialize_wire_value(self.input)
        else:
            raise ValueError("input must be a dict or wire-serializable object")
        if self.policy is None:
            pol = None
        elif hasattr(self.policy, "to_wire"):
            pol = self.policy.to_wire()
        elif isinstance(self.policy, dict):
            pol = _serialize_wire_value(self.policy)
        else:
            raise ValueError("policy must be an AccessPolicy, dict, or None")
        return _wire_object(self.raw, self._KEYS, {"input": inp, "policy": pol})


@dataclass(frozen=True)
class OperatorWarning:
    """Actionable configuration guardrail warning for operators."""

    code: str
    severity: str
    message: str
    surface_id: str | None = None
    identity_ref: str | None = None
    budget_id: str | None = None
    remediation: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> OperatorWarning:
        d = _expect_dict(data, "operator_warning")
        return cls(
            code=_req_str(d, "code"),
            severity=_req_str(d, "severity"),
            surface_id=_opt_str(d, "surface_id"),
            identity_ref=_opt_str(d, "identity_ref"),
            budget_id=_opt_str(d, "budget_id"),
            message=_req_str(d, "message"),
            remediation=_opt_str(d, "remediation"),
            raw=copy.deepcopy(d),
        )


@dataclass(frozen=True)
class OverviewDiagnostics:
    """Tenant-wide operator validation warnings."""

    warnings: list[OperatorWarning] = field(default_factory=list)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> OverviewDiagnostics:
        d = _expect_dict(data, "overview_diagnostics")
        raw_warnings = d.get("warnings")
        if raw_warnings is None:
            warnings: list[OperatorWarning] = []
        else:
            warnings = [
                OperatorWarning.from_wire(item)
                for item in _expect_list(raw_warnings, "overview_diagnostics.warnings")
            ]
        return cls(warnings=warnings, raw=copy.deepcopy(d))


from ._models_wave4 import (  # noqa: E402,F401
    HEADER_CLIENT_REQUEST_ID,
    HEADER_TAGS,
    TAG_BY_BRANCH,
    TAG_BY_DAG,
    TAG_BY_HARNESS,
    TAG_BY_SKILLS,
    TAG_BY_SKILL_SET,
    TAG_BY_TENANT,
    TAG_BY_TURN,
    TAG_SJ_RUN,
    A2AGatewayRPCError,
    A2AGatewayRPCResponse,
    AccessPointAgentsDiscovery,
    AgentBindingRequest,
    AgentConnectionSharesResult,
    AgentDelegationPin,
    AgentDelegationSpec,
    AgentIdentityPlan,
    AgentIdentityPreset,
    AgentIdentityPresetCatalog,
    AgentSkillPin,
    AgentVerifyResponse,
    AlertDeliveryResult,
    AlertEventCatalog,
    AlertEventType,
    AlertWebhookRecord,
    AlertWebhookSpec,
    AuditEvent,
    AuditExportResult,
    AuditExportTrailer,
    AuditPage,
    BindingView,
    BudgetAdjustment,
    BudgetAdjustmentEntry,
    BudgetAdjustmentRecord,
    BudgetTopUpRequest,
    ChildInvocation,
    ConnectionTool,
    CreateSharedAgentInput,
    CreateSharedSkillInput,
    CurrentTenantResponse,
    DashboardStats,
    Delegation,
    DelegationChain,
    DelegationsPage,
    DelegationStatus,
    EgressDecision,
    EgressEvaluateRequest,
    EgressEvaluateResponse,
    EgressSettleRequest,
    EgressSettleResponse,
    EgressWireFormat,
    EnvoyLiteArtifact,
    EnvoyLiteBundle,
    EnvoyLiteRequest,
    ExecutionEvent,
    ExecutionRun,
    FleetBundle,
    FleetContentPolicy,
    FleetDecisionRequest,
    FleetDecisionResult,
    FleetDevice,
    FleetDeviceDetail,
    FleetDevicePage,
    FleetDeviceRecord,
    FleetDeviceUpdate,
    FleetEnrollRequest,
    FleetFreshness,
    FleetGate,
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
    GatewayAgentCapabilities,
    GatewayAgentCard,
    GatewayAgentSkill,
    IdentityPresetField,
    InvalidateResponse,
    LoginDiscovery,
    MarketplaceAnalyticsReport,
    MarketplaceAnalyticsRow,
    MarketplaceCatalogEntry,
    MarketplaceCatalogPage,
    MarketplaceVersionDelta,
    MDMArtifact,
    MDMBundle,
    MDMCatalog,
    MDMCatalogItem,
    MDMRenderRequest,
    OAuthAuthorizationStart,
    OAuthProfile,
    OAuthProfileRecord,
    OAuthSessionStatus,
    OIDCDiscoveryRequest,
    OIDCDiscoveryResponse,
    OIDCDiscoveryResult,
    OperatorAudit,
    Plane,
    PlatformPosture,
    PlatformPostureReport,
    PolicyDenial,
    PolicyDenialsPage,
    PriceCatalogEntry,
    PriceCatalogImportItemResult,
    PriceCatalogImportRequest,
    PriceCatalogImportResponse,
    PriceCatalogRates,
    PriceCatalogSearchResponse,
    PriceCatalogTier,
    ProbeStatus,
    PublishSharedAgentVersionInput,
    PublishSharedSkillVersionInput,
    ReadinessReport,
    RecordDelegationRequest,
    RecordSkillInvocationRequest,
    ResourceGrant,
    ResourceLineageRef,
    ResourceOwner,
    ResourceProvenance,
    RunsHealth,
    RunsPage,
    SharedAgent,
    SharedAgentInvokeInput,
    SharedAgentInvokeResult,
    SharedAgentPublishResult,
    SharedAgentSpec,
    SharedAgentVersion,
    SharedAgentVersionSummary,
    SharedSkill,
    SharedSkillBundle,
    SharedSkillPublishResult,
    SkillActivationAnalytics,
    SkillFile,
    SkillInvocation,
    SkillServerSummary,
    SkillStatus,
    SkillVersion,
    SkillVersionSummary,
    SubsystemProbe,
    TenantCounts,
    TenantListResponse,
    TenantSpec,
    TenantSummary,
    TenantUsage24h,
    TenantView,
    ToolAuthCatalog,
    ToolAuthField,
    ToolAuthorizationChallenge,
    ToolAuthorizationResponse,
    ToolAuthorizationSessionInfo,
    ToolAuthType,
    ToolCallResult,
    ToolRulesTestRequest,
    ToolRulesTestResult,
    ToolRuleTraceEntry,
    ToolSecretReferences,
    TrustAttestation,
    TrustAttestationResult,
    TrustGovernanceInput,
    TrustQuarantine,
    TrustQuarantineResult,
    TrustSummary,
    UpdateDelegationRequest,
    UpdateSharesInput,
    UsageBackfillReasons,
    UsageBackfillRequest,
    UsageBackfillResult,
    UsagePlane,
    UserIdentityPlan,
    UserIdentityPreset,
    UserIdentityPresetCatalog,
    UserProviderRequest,
    UserProviderView,
    UserVerifyResponse,
    VoidBudgetAdjustmentResult,
)
from ._models_trust import (  # noqa: E402,F401
    ApprovalDecisionRequest,
    ApprovalRequest,
    ApproverRequirement,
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
from ._models_enterprise import (  # noqa: E402,F401
    BulkAdjustmentItem,
    BulkAdjustmentRequest,
    BulkAdjustmentResponse,
    BulkAdjustmentRowResponse,
    BulkLicensedSeatsRequest,
    BulkLicensedSeatsResponse,
    BulkLicensedSeatsRowError,
    ContractDiscount,
    ContractDiscountRecord,
    CreateTopUpRequestBody,
    DecideTopUpRequestBody,
    LicensedSeat,
    LicensedSeatRecord,
    MeActiveTopUp,
    MeBudget,
    MeBudgetCategoryRollup,
    MeBudgetWindow,
    MeBudgetsResponse,
    MeUsageResponse,
    ProductivityReportRequest,
    TopUpReceipt,
    TopUpRequest,
    TopUpRequestList,
    TopUpSurveyQuestion,
)
