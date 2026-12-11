"""Shared wire-decoding and serialization helpers for AIPlex SDK models."""

from __future__ import annotations

import copy
import math
from dataclasses import dataclass, field
from datetime import datetime, timezone
from decimal import Decimal, InvalidOperation
from typing import Any, ClassVar

from ._wire_shapes import SHAPES
from .errors import AiplexError


def _decode_err(msg: str) -> AiplexError:
    return AiplexError(msg, code="decode_error", status_code=None)


def _expect_dict(val: Any, name: str = "response") -> dict[str, Any]:
    if not isinstance(val, dict):
        raise _decode_err(f"{name} must be a JSON object")
    return val


def _expect_list(val: Any, name: str = "response") -> list[Any]:
    if not isinstance(val, list):
        raise _decode_err(f"{name} must be a JSON array")
    return val


def _opt_str(obj: dict[str, Any], key: str) -> str | None:
    val = obj.get(key)
    if val is None:
        return None
    if not isinstance(val, str):
        raise _decode_err(f"field '{key}' must be a string")
    return val


def _req_str(obj: dict[str, Any], key: str) -> str:
    val = _opt_str(obj, key)
    if val is None:
        raise _decode_err(f"missing required string field '{key}'")
    return val


def _opt_int(obj: dict[str, Any], key: str) -> int | None:
    val = obj.get(key)
    if val is None:
        return None
    if isinstance(val, bool) or not isinstance(val, int):
        raise _decode_err(f"field '{key}' must be an integer")
    return val


def _req_int(obj: dict[str, Any], key: str) -> int:
    val = _opt_int(obj, key)
    if val is None:
        raise _decode_err(f"missing required integer field '{key}'")
    return val


def _opt_bool(obj: dict[str, Any], key: str) -> bool | None:
    val = obj.get(key)
    if val is None:
        return None
    if not isinstance(val, bool):
        raise _decode_err(f"field '{key}' must be a boolean")
    return val


def _str_map(obj: dict[str, Any], key: str) -> dict[str, str]:
    val = obj.get(key)
    if val is None:
        return {}
    if not isinstance(val, dict):
        raise _decode_err(f"field '{key}' must be an object")
    out: dict[str, str] = {}
    for k, v in val.items():
        if not isinstance(k, str) or not isinstance(v, str):
            raise _decode_err(f"entries of '{key}' must be strings")
        out[k] = v
    return out


def _opt_float(obj: dict[str, Any], key: str) -> float | None:
    val = obj.get(key)
    if val is None:
        return None
    if isinstance(val, bool) or not isinstance(val, (int, float)):
        raise _decode_err(f"field '{key}' must be a number")
    out = float(val)
    if not math.isfinite(out):
        raise _decode_err(f"field '{key}' must be a finite number")
    return out


def _opt_dict(obj: dict[str, Any], key: str) -> dict[str, Any] | None:
    val = obj.get(key)
    if val is None:
        return None
    if not isinstance(val, dict):
        raise _decode_err(f"field '{key}' must be an object")
    return dict(val)


def _str_list(obj: dict[str, Any], key: str) -> list[str]:
    val = obj.get(key)
    if val is None:
        return []
    if not isinstance(val, list):
        raise _decode_err(f"field '{key}' must be a list")
    out: list[str] = []
    for item in val:
        if not isinstance(item, str):
            raise _decode_err(f"elements of '{key}' must be strings")
        out.append(item)
    return out


def _int_list(obj: dict[str, Any], key: str) -> list[int]:
    val = obj.get(key)
    if val is None:
        return []
    if not isinstance(val, list):
        raise _decode_err(f"field '{key}' must be a list")
    out: list[int] = []
    for item in val:
        if isinstance(item, bool) or not isinstance(item, int):
            raise _decode_err(f"elements of '{key}' must be integers")
        out.append(item)
    return out


def _opt_str_or_empty(obj: dict[str, Any], key: str) -> str:
    val = _opt_str(obj, key)
    return "" if val is None else val


def _dict_list(obj: dict[str, Any], key: str) -> list[dict[str, Any]]:
    val = obj.get(key)
    if val is None:
        return []
    if not isinstance(val, list):
        raise _decode_err(f"field '{key}' must be a list")
    out: list[dict[str, Any]] = []
    for item in val:
        if not isinstance(item, dict):
            raise _decode_err(f"elements of '{key}' must be objects")
        out.append(dict(item))
    return out


def _str_dict(obj: dict[str, Any], key: str) -> dict[str, str]:
    return _str_map(obj, key)


def _int_map(obj: dict[str, Any], key: str) -> dict[str, int]:
    val = obj.get(key)
    if val is None:
        return {}
    if not isinstance(val, dict):
        raise _decode_err(f"field '{key}' must be an object")
    out: dict[str, int] = {}
    for k, v in val.items():
        if not isinstance(k, str):
            raise _decode_err(f"keys of '{key}' must be strings")
        if v is None:
            continue
        if isinstance(v, bool) or not isinstance(v, int):
            raise _decode_err(f"values of '{key}' must be integers")
        out[k] = v
    return out


def _dict_str_list(obj: dict[str, Any], key: str) -> dict[str, list[str]]:
    val = obj.get(key)
    if val is None:
        return {}
    if not isinstance(val, dict):
        raise _decode_err(f"field '{key}' must be an object")
    out: dict[str, list[str]] = {}
    for k, v in val.items():
        if not isinstance(k, str):
            raise _decode_err(f"keys of '{key}' must be strings")
        if v is None:
            out[k] = []
            continue
        if not isinstance(v, list):
            raise _decode_err(f"values of '{key}' must be lists")
        items: list[str] = []
        for item in v:
            if not isinstance(item, str):
                raise _decode_err(f"elements of '{key}.{k}' must be strings")
            items.append(item)
        out[k] = items
    return out


def _opt_timestamp(obj: dict[str, Any], key: str) -> str | None:
    return _opt_str(obj, key)


def _serialize_timestamp(value: Any) -> str:
    if isinstance(value, str):
        return value
    if isinstance(value, datetime):
        dt = value.replace(tzinfo=timezone.utc) if value.tzinfo is None else value.astimezone(timezone.utc)
        return dt.isoformat().replace("+00:00", "Z")
    raise ValueError("timestamp must be an ISO-8601 string or datetime")


def _serialize_wire_value(val: Any) -> Any:
    if isinstance(val, float) and not math.isfinite(val):
        raise ValueError("numeric values must be finite")
    if hasattr(val, "to_wire"):
        return val.to_wire()
    if isinstance(val, datetime):
        return _serialize_timestamp(val)
    if isinstance(val, dict):
        return {k: _serialize_wire_value(v) for k, v in val.items()}
    if isinstance(val, list):
        return [_serialize_wire_value(item) for item in val]
    return copy.deepcopy(val)


def _parse_cost_fields(
    d: dict[str, Any]
) -> tuple[str | None, str | None, int | None, int | None, Decimal | None]:
    basis = _opt_str(d, "basis")
    currency = _opt_str(d, "currency")
    scale = _opt_int(d, "scale")
    amount_str = _opt_str(d, "amount")
    amount_dec_str = _opt_str(d, "amount_decimal")

    amount_minor: int | None = None
    if amount_str is not None:
        try:
            amount_minor = int(amount_str, 10)
        except ValueError as exc:
            raise _decode_err(f"invalid cost amount '{amount_str}'") from exc

    amount: Decimal | None = None
    if amount_dec_str is not None:
        try:
            amount = Decimal(amount_dec_str)
        except InvalidOperation as exc:
            raise _decode_err(f"invalid cost amount_decimal '{amount_dec_str}'") from exc
    elif amount_str is not None and scale is not None:
        try:
            amount = Decimal(amount_str).scaleb(-scale)
        except InvalidOperation as exc:
            raise _decode_err(f"invalid cost amount '{amount_str}'") from exc

    if amount is not None and not amount.is_finite():
        raise _decode_err("cost amount must be a finite decimal")

    if basis == "unknown":
        return basis, None, None, None, None

    return basis, currency, amount_minor, scale, amount


def _check_wire_keys(raw: dict[str, Any], keys: frozenset[str]) -> None:
    for key in raw:
        if key not in keys and key.casefold() in keys:
            raise _decode_err(f"field '{key}' must use canonical spelling '{key.casefold()}'")


def _assert_canonical_spec(kind: str, value: Any) -> None:
    def visit(value: Any, shape: dict[str, Any], path: str) -> None:
        if isinstance(value, list):
            if "items" in shape:
                for i, item in enumerate(value):
                    visit(item, shape["items"], f"{path}[{i}]")
        elif isinstance(value, dict) and "properties" in shape:
            properties = shape["properties"]
            _check_wire_keys(value, frozenset(properties))
            for key, item in value.items():
                if key in properties:
                    visit(item, properties[key], f"{path}.{key}")

    visit(value, SHAPES[kind], kind)


def _wire_object(raw: dict[str, Any], keys: frozenset[str], values: dict[str, Any]) -> dict[str, Any]:
    out = {k: copy.deepcopy(v) for k, v in raw.items() if k.casefold() not in keys}
    for key, value in values.items():
        if value is not None:
            out[key] = _serialize_wire_value(value)
        elif key in raw and raw[key] is None:
            out[key] = None
    return out


def _wire_list(raw: dict[str, Any], key: str, values: list[Any]) -> list[Any] | None:
    return values if values or (key in raw and raw[key] is not None) else None


_SCALAR_PARSERS: dict[str, Any] = {
    "str": _opt_str,
    "str_or_empty": _opt_str_or_empty,
    "int": _opt_int,
    "float": _opt_float,
    "bool": _opt_bool,
    "strs": _str_list,
    "ints": _int_list,
    "dicts": _dict_list,
    "dict": _opt_dict,
    "str_map": _str_map,
    "int_map": _int_map,
    "dict_str_list": _dict_str_list,
    "optional_timestamp": _opt_timestamp,
}

_LIST_KINDS = frozenset({"strs", "ints", "dicts"})
_MAP_KINDS = frozenset({"str_map", "int_map", "dict_str_list"})


def _parse_member(d: dict[str, Any], wire: str, kind: Any) -> Any:
    if isinstance(kind, str):
        return _SCALAR_PARSERS[kind](d, wire)
    if isinstance(kind, list):
        raw = d.get(wire)
        if raw is None:
            return []
        return [kind[0].from_wire(x) for x in _expect_list(raw, wire)]
    raw = d.get(wire)
    return None if raw is None else kind.from_wire(raw)


class _WireModel:
    """Table-driven wire (de)serialisation for specification dataclasses."""

    _FIELDS: ClassVar[dict[str, tuple[str, Any]]] = {}
    _ALWAYS: ClassVar[frozenset[str]] = frozenset()
    _PRESERVE_WIRE_EMPTY: ClassVar[bool] = False

    @classmethod
    def from_wire(cls, data: Any) -> Any:
        d = _expect_dict(data, cls.__name__)
        if cls.__name__ == "Budget":
            _assert_canonical_spec("Budget", d)
        _check_wire_keys(d, frozenset(wire for wire, _ in cls._FIELDS.values()))
        kwargs = {attr: _parse_member(d, wire, kind) for attr, (wire, kind) in cls._FIELDS.items()}
        if cls._PRESERVE_WIRE_EMPTY:
            for attr, (wire, _) in cls._FIELDS.items():
                if wire in d and d[wire] is None:
                    kwargs[attr] = None
        return cls(raw=copy.deepcopy(d), **kwargs)  # type: ignore[call-arg]

    def to_wire(self) -> dict[str, Any]:
        known = {wire for wire, _ in self._FIELDS.values()}
        raw: dict[str, Any] = getattr(self, "raw", {})
        out: dict[str, Any] = {k: copy.deepcopy(v) for k, v in raw.items() if k.casefold() not in known}
        for attr, (wire, kind) in self._FIELDS.items():
            value = getattr(self, attr)
            preserve_empty = self._PRESERVE_WIRE_EMPTY and wire in raw and value is not None
            if self._PRESERVE_WIRE_EMPTY and value is None and wire in raw and raw[wire] is None:
                out[wire] = None
            if isinstance(kind, list):
                if value or attr in self._ALWAYS or preserve_empty:
                    out[wire] = [x.to_wire() if hasattr(x, "to_wire") else _serialize_wire_value(x) for x in value or []]
            elif isinstance(kind, str):
                if kind in _LIST_KINDS:
                    if value or attr in self._ALWAYS or preserve_empty:
                        out[wire] = _serialize_wire_value(list(value or []))
                elif kind in _MAP_KINDS:
                    if value or attr in self._ALWAYS or preserve_empty:
                        out[wire] = _serialize_wire_value(dict(value or {}))
                elif kind == "optional_timestamp":
                    if value is not None:
                        out[wire] = _serialize_timestamp(value)
                elif value is not None:
                    out[wire] = _serialize_wire_value(value)
            elif value is not None:
                out[wire] = value.to_wire() if hasattr(value, "to_wire") else _serialize_wire_value(value)
        if type(self).__name__ == "Budget":
            _assert_canonical_spec("Budget", out)
        return out


def _raw_field() -> Any:
    return field(default_factory=dict, repr=False, compare=False)


def _list_field() -> Any:
    return field(default_factory=list)


def _map_field() -> Any:
    return field(default_factory=dict)


@dataclass(frozen=True)
class Cost:
    """Fixed-point monetary cost of a usage record."""

    basis: str | None = None
    currency: str | None = None
    amount_minor: int | None = None
    scale: int | None = None
    amount: Decimal | None = None
    #: Unrounded amount in minor units as a fraction ("37/4"); only when amount was rounded up.
    exact: str | None = None
    #: The price an estimate used.
    price_id: str | None = None
    #: Set when the cost was unknown at write time and priced afterwards.
    backfilled_at: str | None = None
    #: Undiscounted gross minor units when a ContractDiscount applied.
    gross_amount_minor: int | None = None
    #: Undiscounted gross decimal amount when a ContractDiscount applied.
    gross_amount: Decimal | None = None
    #: Unrounded gross minor units fraction when a ContractDiscount rounded.
    gross_exact: str | None = None
    #: Applied contract discount in basis points (1..10000).
    discount_basis_points: int | None = None
    #: Identifier of the applied ContractDiscount rule.
    discount_id: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> Cost:
        d = _expect_dict(data, "cost")
        basis, currency, amount_minor, scale, amount = _parse_cost_fields(d)
        gross_minor, gross_amount, gross_exact = _parse_gross_fields(d, basis, scale, "cost")
        return cls(
            basis=basis,
            currency=currency,
            amount_minor=amount_minor,
            scale=scale,
            amount=amount,
            exact=_opt_str(d, "exact") if basis != "unknown" else None,
            price_id=_opt_str(d, "price_id") if basis != "unknown" else None,
            backfilled_at=_opt_str(d, "backfilled_at") if basis != "unknown" else None,
            gross_amount_minor=gross_minor,
            gross_amount=gross_amount,
            gross_exact=gross_exact,
            discount_basis_points=_opt_int(d, "discount_basis_points") if basis != "unknown" else None,
            discount_id=_opt_str(d, "discount_id") if basis != "unknown" else None,
            raw=dict(d),
        )


def _parse_gross_fields(
    d: dict[str, Any], basis: str | None, scale: int | None, ctx: str
) -> tuple[int | None, Decimal | None, str | None]:
    if basis == "unknown":
        return None, None, None
    gross_minor: int | None = None
    gross_amount: Decimal | None = None
    gross_str = _opt_str(d, "gross_amount")
    gross_dec_str = _opt_str(d, "gross_amount_decimal")
    if gross_str is not None:
        try:
            gross_minor = int(gross_str, 10)
        except ValueError as exc:
            raise _decode_err(f"invalid {ctx} gross_amount '{gross_str}'") from exc
    if gross_dec_str is not None:
        try:
            gross_amount = Decimal(gross_dec_str)
        except InvalidOperation as exc:
            raise _decode_err(f"invalid {ctx} gross_amount_decimal '{gross_dec_str}'") from exc
    elif gross_str is not None and scale is not None:
        try:
            gross_amount = Decimal(gross_str).scaleb(-scale)
        except InvalidOperation as exc:
            raise _decode_err(f"invalid {ctx} gross_amount '{gross_str}'") from exc
    if gross_amount is not None and not gross_amount.is_finite():
        raise _decode_err(f"{ctx} gross_amount must be a finite decimal")
    return gross_minor, gross_amount, _opt_str(d, "gross_exact")


@dataclass(frozen=True)
class CostTotal:
    """Aggregated fixed-point monetary cost across records."""

    currency: str | None = None
    basis: str | None = None
    amount_minor: int | None = None
    scale: int | None = None
    amount: Decimal | None = None
    records: int | None = None
    exact: str | None = None
    gross_amount_minor: int | None = None
    gross_amount: Decimal | None = None
    gross_exact: str | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_wire(cls, data: Any) -> CostTotal:
        d = _expect_dict(data, "cost_total")
        basis, currency, amount_minor, scale, amount = _parse_cost_fields(d)
        gross_minor, gross_amount, gross_exact = _parse_gross_fields(d, basis, scale, "cost_total")
        return cls(
            currency=currency,
            basis=basis,
            amount_minor=amount_minor,
            scale=scale,
            amount=amount,
            records=_opt_int(d, "records"),
            exact=_opt_str(d, "exact") if basis != "unknown" else None,
            gross_amount_minor=gross_minor,
            gross_amount=gross_amount,
            gross_exact=gross_exact,
            raw=dict(d),
        )


def _cost_total_list(obj: dict[str, Any], key: str = "cost") -> list[CostTotal]:
    val = obj.get(key)
    if val is None:
        return []
    items = _expect_list(val, key)
    return [CostTotal.from_wire(item) for item in items]
