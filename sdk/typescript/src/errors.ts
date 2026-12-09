/** A write's expected revision is not the stored one (status 409 or 412, by resource). */
export const REVISION_CONFLICT = "REVISION_CONFLICT";
/** A write sent no revision (428). Budgets and revisioned resources use this code. */
export const REVISION_REQUIRED = "REVISION_REQUIRED";
/** A write sent no revision (428). Configuration objects use this code. */
export const PRECONDITION_REQUIRED = "PRECONDITION_REQUIRED";

type ErrorShape = { statusCode?: unknown; status?: unknown; code?: unknown } | null | undefined;

function shape(error: unknown): { status: number | null; code: string } {
  const e = (error !== null && typeof error === "object" ? error : null) as ErrorShape;
  const raw = e?.statusCode ?? e?.status;
  return { status: typeof raw === "number" ? raw : null, code: typeof e?.code === "string" ? e.code : "" };
}

const noCode = (code: string) => code === "" || code === "unknown";

/**
 * True for a stale-revision refusal: the code REVISION_CONFLICT with any status
 * (the API answers 409 or 412, depending on the resource), or a 412 that carries
 * no code. Other 409 refusals (QUOTAPLEX_REQUIRED, BUDGET_HAS_CHILDREN,
 * ALREADY_EXISTS) are false: re-reading and sending the same change does not
 * resolve them. Accepts an {@link AiplexError}, a transport `HTTPError` or any
 * object with `status` or `statusCode` and `code`. The Go and Python SDKs decide
 * the same way (schemas/control-plane/testdata/errors.json).
 */
export function isRevisionConflict(error: unknown): boolean {
  const { status, code } = shape(error);
  return code === REVISION_CONFLICT || (status === 412 && noCode(code));
}

/** True when a write was refused for sending no revision: REVISION_REQUIRED, PRECONDITION_REQUIRED, or a 428 with no code. */
export function isRevisionRequired(error: unknown): boolean {
  const { status, code } = shape(error);
  return code === REVISION_REQUIRED || code === PRECONDITION_REQUIRED || (status === 428 && noCode(code));
}

/**
 * Milliseconds a Retry-After header asks for: delay-seconds or an HTTP date.
 * Null when there is no usable header; a date in the past is 0.
 */
export function parseRetryAfter(value: string | null | undefined, now: number = Date.now()): number | null {
  const text = (value ?? "").trim();
  if (!text) return null;
  if (/^\d+$/.test(text)) {
    const seconds = Number(text);
    return Number.isSafeInteger(seconds) ? seconds * 1000 : null;
  }
  const when = Date.parse(text);
  if (!/[A-Za-z]/.test(text) || Number.isNaN(when)) return null;
  return Math.max(0, when - now);
}

/**
 * Options for constructing an {@link AiplexError}.
 */
export interface AiplexErrorInit {
  statusCode?: number | null;
  code: string;
  message: string;
  details?: Record<string, unknown> | null;
  requestId?: string | null;
  upstreamRequestId?: string | null;
  traceId?: string | null;
  attemptId?: string | null;
  etag?: string | null;
  retryAfterMs?: number | null;
}

/**
 * Error thrown by {@link AiplexClient} for every API, decode, pagination, or transport failure.
 */
export class AiplexError extends Error {
  public readonly statusCode: number | null;
  public readonly code: string;
  public readonly details: Record<string, unknown> | null;
  public readonly requestId: string | null;
  public readonly upstreamRequestId: string | null;
  public readonly traceId: string | null;
  public readonly attemptId: string | null;
  public readonly etag: string | null;
  /** Milliseconds the server asked the caller to wait (Retry-After), or null when it did not say. */
  public readonly retryAfterMs: number | null;

  constructor(init: AiplexErrorInit) {
    const statusCode = init.statusCode ?? null;
    const formatted =
      statusCode === null
        ? `aiplex: ${init.code}: ${init.message}`
        : `aiplex: ${init.code} (${statusCode}): ${init.message}`;
    super(formatted);
    this.name = "AiplexError";
    this.statusCode = statusCode;
    this.code = init.code;
    this.details = init.details ?? null;
    this.requestId = init.requestId ?? null;
    this.upstreamRequestId = init.upstreamRequestId ?? null;
    this.traceId = init.traceId ?? null;
    this.attemptId = init.attemptId ?? null;
    this.etag = init.etag ?? null;
    this.retryAfterMs = init.retryAfterMs ?? null;
    Object.setPrototypeOf(this, AiplexError.prototype);
  }

  /**
   * True for a stale revision: code REVISION_CONFLICT (status 409 or 412), or a
   * 412 with no code. See {@link isRevisionConflict}. Before this rule, any 409
   * was reported as a revision conflict and a 412 was not.
   */
  public get isRevisionConflict(): boolean {
    return isRevisionConflict(this);
  }

  /** True when the write sent no revision. See {@link isRevisionRequired}. */
  public get isRevisionRequired(): boolean {
    return isRevisionRequired(this);
  }

  /**
   * Returns the specification field named in a validation error's details, or null.
   */
  public get field(): string | null {
    if (this.details === null) {
      return null;
    }
    const f = this.details["field"];
    return typeof f === "string" ? f : null;
  }
}

const SENSITIVE_OBJECT_KEYS = new Set([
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
]);

const REDACTION_PATTERNS: Array<{ re: RegExp; replacement: string }> = [
  {
    re: /(Authorization\s*:\s*(?:Bearer|Basic)\s+)(?!\[redacted\]|\[REDACTED\])[^\s,;]+/gi,
    replacement: "$1[REDACTED]",
  },
  {
    re: /(\b(?:Bearer|Basic)\s+)(?!\[redacted\]|\[REDACTED\])[A-Za-z0-9._~+/=-]{8,}/gi,
    replacement: "$1[REDACTED]",
  },
  {
    re: /((?:https?|wss?):\/\/)([^:@/\s]+):([^@/\s]+)@/gi,
    replacement: "$1[REDACTED]:[REDACTED]@",
  },
  {
    re: /(\b(?:access_token|refresh_token|id_token|client_secret|api_key|apikey|secret|password|token)\b["']?\s*[:=]\s*["']?)(?!\[redacted\]|\[REDACTED\])([^\s&"',;\]\}]+)/gi,
    replacement: "$1[REDACTED]",
  },
  {
    re: /\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b/g,
    replacement: "[REDACTED]",
  },
  {
    re: /\b(?:sk-[A-Za-z0-9_-]{12,}|AIza[0-9A-Za-z_-]{20,}|gh[pousr]_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|aiplex_(?:pat|tok|sec)_[A-Za-z0-9._-]{8,})\b/g,
    replacement: "[REDACTED]",
  },
];

/**
 * Redacts all occurrences of a secret token and credential patterns from a string.
 */
export function redactText(text: string, token: string): string {
  if (!text) {
    return text;
  }
  let out = token ? text.split(token).join("[redacted]") : text;
  for (const { re, replacement } of REDACTION_PATTERNS) {
    out = out.replace(re, replacement);
  }
  return out;
}

function isSensitiveKey(key: string): boolean {
  const normalized = key.trim().toLowerCase().replaceAll("-", "_");
  return SENSITIVE_OBJECT_KEYS.has(normalized);
}

/**
 * Deeply redacts all occurrences of a secret token, credential patterns, and sensitive keys within a value.
 */
export function redactValue(value: unknown, token: string): unknown {
  if (typeof value === "string") {
    return redactText(value, token);
  }
  if (Array.isArray(value)) {
    return value.map((item) => redactValue(item, token));
  }
  if (value !== null && typeof value === "object") {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(value)) {
      const safeKey = redactText(k, token);
      if (isSensitiveKey(k) && typeof v === "string" && v !== "") {
        const redactedByPattern = redactText(v, token);
        out[safeKey] = redactedByPattern !== v ? redactedByPattern : "[REDACTED]";
      } else {
        out[safeKey] = redactValue(v, token);
      }
    }
    return out;
  }
  return value;
}

/**
 * Deeply redacts all occurrences of a secret token from a record object.
 */
export function redactRecord(
  record: Record<string, unknown> | null,
  token: string,
): Record<string, unknown> | null {
  if (record === null) {
    return null;
  }
  return redactValue(record, token) as Record<string, unknown>;
}
