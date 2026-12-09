"""Exception definitions for the AIPlex client."""

from __future__ import annotations

import email.utils
import re
import time
import unicodedata
from typing import Any

#: A write's expected revision is not the stored one (status 409 or 412, by resource).
REVISION_CONFLICT = "REVISION_CONFLICT"
#: A write sent no revision (428). Budgets and revisioned resources use this code.
REVISION_REQUIRED = "REVISION_REQUIRED"
#: A write sent no revision (428). Configuration objects use this code.
PRECONDITION_REQUIRED = "PRECONDITION_REQUIRED"

_RE_AUTH_BEARER = re.compile(r"(?i)(authorization\s*:\s*bearer\s+)\S+")
_RE_AUTH_BASIC = re.compile(r"(?i)(authorization\s*:\s*basic\s+)\S+")
_RE_BEARER_TOKEN = re.compile(r"(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{8,}")
_RE_BASIC_TOKEN = re.compile(r"(?i)\bbasic\s+[A-Za-z0-9+/=_-]{10,}")
_RE_JWT_TOKEN = re.compile(r"\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\b")
_RE_PROVIDER_TOKEN = re.compile(
    r"\b(?:sk-(?:proj-|ant-|live-|test-)?[A-Za-z0-9_-]{12,}"
    r"|AIza[A-Za-z0-9_-]{20,}"
    r"|gh[pousr]_[A-Za-z0-9_]{16,}"
    r"|xox[baprs]-[A-Za-z0-9-]{10,}"
    r"|AKIA[0-9A-Z]{16}"
    r"|aiplex_(?:pat|tok|sec)_[A-Za-z0-9_-]{8,})\b"
)
_RE_URL_USERINFO = re.compile(r"(https?://)[^/\s:@]+:[^/\s@]+@")
_RE_KEY_VALUE_SECRET = re.compile(
    r"""(?i)\b(access_token|refresh_token|id_token|client_secret|api_key|apikey|secret|password|token)\s*([:=])\s*("[^"\r\n]{6,}"|'[^'\r\n]{6,}'|[A-Za-z0-9._~+/=-]{8,})"""
)
_SENSITIVE_DETAIL_KEYS = frozenset(
    {
        "authorization",
        "access_token",
        "refresh_token",
        "id_token",
        "client_secret",
        "api_key",
        "apikey",
        "secret",
        "password",
        "token",
        "bearer_token",
    }
)


def redact_sensitive_text(s: str) -> str:
    """Redact common bearer, basic, JWT, provider-key, URL-credential, and key=value secrets."""
    if not s:
        return ""
    out = _RE_AUTH_BEARER.sub(r"\1[REDACTED]", s)
    out = _RE_AUTH_BASIC.sub(r"\1[REDACTED]", out)
    out = _RE_BEARER_TOKEN.sub("Bearer [REDACTED]", out)
    out = _RE_BASIC_TOKEN.sub("Basic [REDACTED]", out)
    out = _RE_JWT_TOKEN.sub("[REDACTED]", out)
    out = _RE_PROVIDER_TOKEN.sub("[REDACTED]", out)
    out = _RE_URL_USERINFO.sub(r"\1[REDACTED]@", out)
    out = _RE_KEY_VALUE_SECRET.sub(r"\1\2[REDACTED]", out)
    return out


def is_sensitive_detail_key(key: str) -> bool:
    """Return True if a detail field key names a raw credential or token."""
    return key.strip().lower() in _SENSITIVE_DETAIL_KEYS


def redact_sensitive_value(value: Any) -> Any:
    """Recursively redact sensitive tokens and keys in structured error details."""
    if isinstance(value, str):
        return redact_sensitive_text(value)
    if isinstance(value, dict):
        return redact_sensitive_map(value)
    if isinstance(value, list):
        return [redact_sensitive_value(item) for item in value]
    return value


def redact_sensitive_map(mapping: dict[str, Any] | None) -> dict[str, Any] | None:
    """Redact sensitive keys and nested values from a dict copy."""
    if mapping is None:
        return None
    out: dict[str, Any] = {}
    for k, v in mapping.items():
        if isinstance(k, str) and is_sensitive_detail_key(k):
            out[k] = "[REDACTED]"
        else:
            out[k] = redact_sensitive_value(v)
    return out


def plain_error_text(body: bytes, fallback: str) -> str:
    """Return a single sanitized line up to 300 chars from non-JSON error text."""
    try:
        decoded = body.decode("utf-8", errors="replace")
    except Exception:
        return fallback
    line, _, _ = decoded.strip().partition("\n")
    chars: list[str] = []
    for ch in line:
        if ch == " ":
            chars.append(ch)
        else:
            cat = unicodedata.category(ch)
            if cat[0] in ("L", "M", "N", "P", "S"):
                chars.append(ch)
            elif ch.isspace() or cat in ("Zs", "Zl", "Zp"):
                chars.append(" ")
    cleaned = "".join(chars).strip()
    if not cleaned:
        return fallback
    if len(cleaned) > 300:
        return cleaned[:300]
    return cleaned


def parse_retry_after(value: str | None, now: float | None = None) -> float | None:
    """Seconds a Retry-After header asks for (delay-seconds or an HTTP date).

    None when there is no usable header; a date in the past is 0.
    """
    text = (value or "").strip()
    if not text:
        return None
    if re.fullmatch(r"[0-9]+", text):
        try:
            return float(int(text))
        except (ValueError, OverflowError):
            # Optional retry metadata must not replace the actual API refusal.
            return None
    if not re.search(r"[A-Za-z]", text):
        return None
    try:
        when = email.utils.parsedate_to_datetime(text)
    except (TypeError, ValueError, IndexError, OverflowError):
        return None
    if when is None or when.tzinfo is None:
        return None
    current = time.time() if now is None else now
    return max(0.0, when.timestamp() - current)


class AiplexError(Exception):
    """Error raised for any API, transport, or decoding failure."""

    status_code: int | None
    code: str
    message: str
    details: dict[str, Any] | None
    request_id: str | None
    upstream_request_id: str | None
    trace_id: str | None
    attempt_id: str | None
    etag: str | None
    retry_after: float | None

    def __init__(
        self,
        message: str,
        *,
        code: str = "unknown",
        status_code: int | None = None,
        details: dict[str, Any] | None = None,
        request_id: str | None = None,
        upstream_request_id: str | None = None,
        trace_id: str | None = None,
        attempt_id: str | None = None,
        etag: str | None = None,
        retry_after: float | None = None,
    ) -> None:
        self.message = message
        self.code = code
        self.status_code = status_code
        self.details = details
        self.request_id = request_id
        self.upstream_request_id = upstream_request_id
        self.trace_id = trace_id
        self.attempt_id = attempt_id
        self.etag = etag
        #: Seconds the server asked the caller to wait (Retry-After), or None.
        self.retry_after = retry_after
        super().__init__(self._format())

    def _format(self) -> str:
        if self.status_code is None:
            if self.code == "transport_error":
                return f"aiplex: {self.code}: {self.message}"
            return f"aiplex: {self.code} (transport): {self.message}"
        return f"aiplex: {self.code} ({self.status_code}): {self.message}"

    @property
    def is_revision_conflict(self) -> bool:
        """True for a stale revision.

        The code REVISION_CONFLICT with any status (the API answers 409 or 412,
        depending on the resource), or a 412 that carries no code. Other 409
        refusals (QUOTAPLEX_REQUIRED, BUDGET_HAS_CHILDREN, ALREADY_EXISTS) are
        False: re-reading and sending the same change does not resolve them.
        Before this rule, any 409 was a revision conflict and a 412 was not.
        The Go and TypeScript SDKs decide the same way
        (schemas/control-plane/testdata/errors.json).
        """
        if self.code == REVISION_CONFLICT:
            return True
        return self.status_code == 412 and self.code in ("", "unknown")

    @property
    def is_revision_required(self) -> bool:
        """True when the write sent no revision: REVISION_REQUIRED, PRECONDITION_REQUIRED, or a 428 with no code."""
        if self.code in (REVISION_REQUIRED, PRECONDITION_REQUIRED):
            return True
        return self.status_code == 428 and self.code in ("", "unknown")

    @property
    def is_not_found(self) -> bool:
        """True for HTTP 404 Not Found."""
        return self.status_code == 404

    @property
    def is_unauthorized(self) -> bool:
        """True for HTTP 401 Unauthorized."""
        return self.status_code == 401

    @property
    def is_forbidden(self) -> bool:
        """True for HTTP 403 Forbidden."""
        return self.status_code == 403

    @property
    def is_budget_exhausted(self) -> bool:
        """True for a QuotaPlex budget exhaustion refusal."""
        return self.code == "QUOTA_BUDGET_EXHAUSTED"

    @property
    def is_budget_cost_unknown(self) -> bool:
        """True when a request cost could not be determined for a cost budget."""
        return self.code == "QUOTA_BUDGET_COST_UNKNOWN"

    @property
    def is_membership_unavailable(self) -> bool:
        """True for fail-closed QuotaPlex principal/actor membership availability refusals."""
        return self.code in ("QUOTA_MEMBERSHIP_UNAVAILABLE", "QUOTA_ACTOR_MEMBERSHIP_UNAVAILABLE")

    def __str__(self) -> str:
        return self._format()

    def __reduce__(
        self,
    ) -> tuple[type[AiplexError], tuple[str], dict[str, Any]]:
        return (
            self.__class__,
            (self.message,),
            {
                "code": self.code,
                "status_code": self.status_code,
                "details": self.details,
                "request_id": self.request_id,
                "upstream_request_id": self.upstream_request_id,
                "trace_id": self.trace_id,
                "attempt_id": self.attempt_id,
                "etag": self.etag,
                "retry_after": self.retry_after,
            },
        )


def redact_value(value: Any, secret: str) -> Any:
    """Recursively replace occurrences of secret in strings, dicts, and lists."""
    if not secret:
        return value
    if isinstance(value, str):
        return value.replace(secret, "[redacted]")
    if isinstance(value, dict):
        return {redact_value(k, secret): redact_value(v, secret) for k, v in value.items()}
    if isinstance(value, list):
        return [redact_value(item, secret) for item in value]
    return value
