"""Exception definitions for the AIPlex client."""

from __future__ import annotations

import email.utils
import re
import time
from typing import Any

#: A write's expected revision is not the stored one (status 409 or 412, by resource).
REVISION_CONFLICT = "REVISION_CONFLICT"
#: A write sent no revision (428). Budgets and revisioned resources use this code.
REVISION_REQUIRED = "REVISION_REQUIRED"
#: A write sent no revision (428). Configuration objects use this code.
PRECONDITION_REQUIRED = "PRECONDITION_REQUIRED"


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
