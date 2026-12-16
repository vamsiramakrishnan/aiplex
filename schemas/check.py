#!/usr/bin/env python3
"""Check the language-neutral v1 wire contracts and representative examples."""

from __future__ import annotations

import copy
import datetime
import json
from pathlib import Path
import re

from jsonschema import Draft202012Validator, FormatChecker, ValidationError


ROOT = Path(__file__).resolve().parent
FORMATS = FormatChecker()
KNOWN_CLIENTS = {"go", "python", "typescript"}
HTTP_METHODS = {"get", "put", "post", "delete", "patch", "head", "options"}


def load_json_strict(path: Path) -> object:
    def reject_non_finite(token: str) -> object:
        raise ValueError(f"Non-finite JSON constant {token!r} in {path}")

    return json.loads(path.read_text(encoding="utf-8"), parse_constant=reject_non_finite)


@FORMATS.checks("date-time", raises=ValueError)
def timestamp(value: object) -> bool:
    # Explicitly enable RFC3339 formats without jsonschema's optional packages.
    if not isinstance(value, str):
        return True
    if not re.fullmatch(
        r"\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[Zz]|[+-]\d{2}:\d{2})",
        value,
    ):
        return False
    datetime.datetime.fromisoformat(value.upper().replace("Z", "+00:00"))
    return True


def validator(name: str) -> Draft202012Validator:
    schema = load_json_strict(ROOT / "v1" / f"{name}.schema.json")
    Draft202012Validator.check_schema(schema)
    return Draft202012Validator(schema, format_checker=FORMATS)


def openapi_component_validator(openapi: dict[str, object], name: str) -> Draft202012Validator:
    components = openapi.get("components")
    if not isinstance(components, dict):
        raise AssertionError("OpenAPI document missing components object")
    schemas = components.get("schemas")
    if not isinstance(schemas, dict) or name not in schemas:
        raise AssertionError(f"OpenAPI component schema {name!r} not found")
    wrapped = {
        "$schema": "https://json-schema.org/draft/2020-12/schema",
        "$ref": f"#/components/schemas/{name}",
        "components": components,
    }
    return Draft202012Validator(wrapped, format_checker=FORMATS)


def reject(checker: Draft202012Validator, value: object) -> None:
    try:
        checker.validate(value)
    except ValidationError:
        return
    raise AssertionError(f"Invalid wire object accepted: {value!r}")


def _resolve_local_ref(doc: object, ref: str) -> object:
    if not isinstance(ref, str) or not ref.startswith("#/"):
        raise AssertionError(f"Unsupported or non-local OpenAPI $ref: {ref!r}")
    cur = doc
    for raw_seg in ref[2:].split("/"):
        seg = raw_seg.replace("~1", "/").replace("~0", "~")
        if not isinstance(cur, dict) or seg not in cur:
            raise AssertionError(f"Broken OpenAPI $ref target: {ref!r}")
        cur = cur[seg]
    return cur


def _collect_refs(node: object, refs: list[str]) -> None:
    if isinstance(node, dict):
        ref = node.get("$ref")
        if ref is not None:
            if not isinstance(ref, str):
                raise AssertionError(f"Non-string $ref encountered: {ref!r}")
            refs.append(ref)
        for value in node.values():
            _collect_refs(value, refs)
    elif isinstance(node, list):
        for item in node:
            _collect_refs(item, refs)


def check_v1_contracts() -> None:
    request = {
        "version": "v1", "tenant_id": "example", "request_id": "request-1",
        "principal_id": "principal-1", "actor_id": "agent-1", "resource_id": "model-1",
        "membership_snapshot_ref": {"id": "membership-1", "version": "7"},
    }
    snapshot = {
        "version": "v1", "ref": request["membership_snapshot_ref"],
        "tenant_id": "example", "principal_id": "principal-1",
        "groups": ["entra:engineering", "entra:research"],
        "issued_at": "2026-11-09T00:00:00Z", "expires_at": "2026-11-09T00:05:00Z",
    }
    descriptor = json.loads(
        (ROOT.parent / "examples/modules/echo/modules.json").read_text(encoding="utf-8")
    )["modules"][0]["descriptor"]
    fixtures = {
        "request-context": request, "membership-snapshot": snapshot,
        "module-descriptor": descriptor,
    }
    for name, value in fixtures.items():
        checker = validator(name)
        checker.validate(value)
        invalid = {**value, "unexpected_field": "not-v1"}
        reject(checker, invalid)
        for field in ("version",) if name != "module-descriptor" else ("contract_version", "name"):
            invalid = copy.deepcopy(value)
            del invalid[field]
            reject(checker, invalid)

    request_checker = validator("request-context")
    reject(request_checker, {**request, "version": "v2"})
    reject(request_checker, {**request, "principal_id": ""})
    reject(request_checker, {**request, "membership_snapshot_ref": {"id": "incomplete"}})
    snapshot_checker = validator("membership-snapshot")
    reject(snapshot_checker, {**snapshot, "groups": ["entra:research", "entra:research"]})
    reject(snapshot_checker, {**snapshot, "expires_at": "not-a-time"})
    descriptor_checker = validator("module-descriptor")
    reject(descriptor_checker, {**descriptor, "version": "1.0.0-prerelease"})
    reject(descriptor_checker, {**descriptor, "capabilities": ["example.echo", "example.echo"]})
    reject(descriptor_checker, {**descriptor, "api_prefixes": ["/api/../admin"]})
    reject(descriptor_checker, {**descriptor, "config_schema": []})


def check_native_refusal(case: dict) -> None:
    # These examples also go through the real protocol producers in Go.
    body, headers, expect = case["body"], case["headers"], case["expect"]
    if case["status"] != 429 or not isinstance(body, dict) or not isinstance(headers, dict):
        raise AssertionError("expected a native refusal with response headers")
    error = body.get("error", body)
    if not isinstance(error, dict) or not isinstance(error.get("message"), str) or not error["message"]:
        raise AssertionError("native refusal must explain the decision")
    code = error.get("code")
    if code not in (429, "quota_budget_exhausted", "insufficient_quota"):
        raise AssertionError("invalid native quota code")
    if expect["code"] == "QUOTA_BUDGET_EXHAUSTED":
        details = expect["details"]
        required = {
            "X-Aiplex-Error-Code": expect["code"],
            "X-Should-Retry": "false",
            "X-Aiplex-Reservation": details["reservation"],
            "X-Aiplex-Remaining": details["remaining"],
            "X-Aiplex-Budget-ID": details["budget_id"],
            "X-Aiplex-Top-Up-URL": details["self_service_topup_url"],
        }
        if details["automatic_retry"] is not False or not required.items() <= headers.items():
            raise AssertionError("native recovery guidance differs from SDK expectations")
    elif code != expect["code"] or any(k.lower().startswith("x-aiplex-") for k in headers):
        raise AssertionError("provider refusal was relabeled as local")


def check_control_plane_contracts() -> tuple[int, int]:
    cp_root = ROOT / "control-plane"
    openapi = load_json_strict(cp_root / "openapi.json")
    if not isinstance(openapi, dict):
        raise AssertionError("OpenAPI document must be a JSON object")
    version = openapi.get("openapi")
    if not isinstance(version, str) or not version.startswith("3.1."):
        raise AssertionError(f"Expected OpenAPI 3.1.x, got {version!r}")

    refs: list[str] = []
    _collect_refs(openapi, refs)
    for ref in refs:
        _resolve_local_ref(openapi, ref)

    components = openapi.get("components")
    if not isinstance(components, dict) or not isinstance(components.get("schemas"), dict):
        raise AssertionError("OpenAPI document missing components.schemas")
    schemas = components["schemas"]
    for name, schema in schemas.items():
        if not isinstance(schema, dict):
            raise AssertionError(f"Component schema {name!r} must be an object")
        Draft202012Validator.check_schema(schema)

    paths = openapi.get("paths")
    if not isinstance(paths, dict) or not paths:
        raise AssertionError("OpenAPI document missing paths")

    operation_ids: set[str] = set()
    for path, methods in paths.items():
        if not isinstance(methods, dict):
            raise AssertionError(f"Path item {path!r} must be an object")
        path_params = set(re.findall(r"\{([^}]+)\}", path))
        for method, operation in methods.items():
            if method.lower() not in HTTP_METHODS:
                continue
            if not isinstance(operation, dict):
                raise AssertionError(f"Operation {method.upper()} {path} must be an object")
            op_id = operation.get("operationId")
            if not isinstance(op_id, str) or not op_id.strip():
                raise AssertionError(f"Operation {method.upper()} {path} missing operationId")
            if op_id in operation_ids:
                raise AssertionError(f"Duplicate OpenAPI operationId: {op_id!r}")
            operation_ids.add(op_id)

            clients = operation.get("x-aiplex-clients")
            if not isinstance(clients, dict) or not clients or any(
                not isinstance(c, str) or c not in KNOWN_CLIENTS or not isinstance(method_name, str) or not method_name.strip()
                for c, method_name in clients.items()
            ):
                raise AssertionError(f"Invalid x-aiplex-clients on {op_id!r}: {clients!r}")

            declared_params = {
                param.get("name")
                for param in operation.get("parameters", [])
                if isinstance(param, dict) and param.get("in") == "path"
            }
            if path_params != declared_params:
                raise AssertionError(
                    f"Path parameter mismatch on {op_id!r}: path={sorted(path_params)} declared={sorted(declared_params)}"
                )

    testdata = cp_root / "testdata"
    ap_checker = openapi_component_validator(openapi, "AccessPoint")
    budget_checker = openapi_component_validator(openapi, "Budget")
    error_checker = openapi_component_validator(openapi, "APIError")
    ring_checker = openapi_component_validator(openapi, "FleetRingRecord")
    rollout_checker = openapi_component_validator(openapi, "FleetRolloutRecord")
    device_checker = openapi_component_validator(openapi, "FleetDeviceRecord")
    receipt_checker = openapi_component_validator(openapi, "FleetReceiptResult")

    ap_doc = load_json_strict(testdata / "access-point.json")
    ap_checker.validate(ap_doc)
    reject(ap_checker, {**ap_doc, "unexpected_field": "nope"})  # type: ignore[dict-item]
    reject(ap_checker, {k: v for k, v in ap_doc.items() if k != "id"})  # type: ignore[union-attr]

    for budget_name in ("budget.json", "budget-windows.json"):
        budget_doc = load_json_strict(testdata / budget_name)
        budget_checker.validate(budget_doc)
        reject(budget_checker, {**budget_doc, "unexpected_field": "nope"})  # type: ignore[dict-item]
        reject(budget_checker, {k: v for k, v in budget_doc.items() if k != "id"})  # type: ignore[union-attr]

    errors_doc = load_json_strict(testdata / "errors.json")
    if not isinstance(errors_doc, dict) or not isinstance(errors_doc.get("cases"), list) or not errors_doc["cases"]:
        raise AssertionError("testdata/errors.json must contain a non-empty cases list")
    for case in errors_doc["cases"]:
        body = case.get("body") if isinstance(case, dict) else None
        if isinstance(case, dict) and case.get("native") is True:
            check_native_refusal(case)
        elif isinstance(body, dict) and "jsonrpc" not in body:
            error_checker.validate(body)
    reject(error_checker, {"message": "missing code"})
    reject(error_checker, {"code": "ERR", "message": "extra", "unexpected_field": True})

    fleet_doc = load_json_strict(testdata / "fleet.json")
    if not isinstance(fleet_doc, dict) or not isinstance(fleet_doc.get("scenarios"), list) or not fleet_doc["scenarios"]:
        raise AssertionError("testdata/fleet.json must contain a non-empty scenarios list")
    for scenario in fleet_doc["scenarios"]:
        for step in scenario.get("steps", []):
            rb = step.get("response_body")
            if not isinstance(rb, dict):
                continue
            status = step.get("expect", {}).get("status")
            if isinstance(status, int) and status >= 400:
                error_checker.validate(rb)
            elif rb.get("kind") == "fleet-ring":
                ring_checker.validate(rb)
            elif rb.get("kind") == "fleet-rollout":
                rollout_checker.validate(rb)
            elif rb.get("kind") == "fleet-device":
                device_checker.validate(rb)
            elif isinstance(step.get("path"), str) and step["path"].endswith("/receipts"):
                receipt_checker.validate(rb)

    price_doc = load_json_strict(testdata / "price_full.json")
    if not isinstance(price_doc, dict) or not isinstance(price_doc.get("price"), dict):
        raise AssertionError("testdata/price_full.json must contain a price object")
    price = price_doc["price"]
    for key in ("id", "model_id", "provider", "currency"):
        if not isinstance(price.get(key), str) or not price[key]:
            raise AssertionError(f"testdata/price_full.json missing non-empty {key!r}")
    if isinstance(price.get("scale"), bool) or not isinstance(price.get("scale"), int):
        raise AssertionError("testdata/price_full.json price.scale must be an integer")
    if not isinstance(price.get("meters"), dict) or not price["meters"]:
        raise AssertionError("testdata/price_full.json price.meters must be a non-empty object")
    for ts_key in ("effective_from", "effective_until"):
        if ts_key in price and not timestamp(price[ts_key]):
            raise AssertionError(f"testdata/price_full.json {ts_key!r} must be RFC3339 date-time")

    return len(schemas), len(operation_ids)


def main() -> None:
    check_v1_contracts()
    schema_count, operation_count = check_control_plane_contracts()
    print(
        f"Validated 3 v1 schemas, standalone module descriptor, invalid-wire fixtures, "
        f"{schema_count} OpenAPI component schemas across {operation_count} operations, "
        f"and control-plane testdata fixtures"
    )


if __name__ == "__main__":
    main()
