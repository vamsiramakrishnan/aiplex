/** HTTP mechanics shared by the Node SDK and the Console's browser session adapter.
 * This module never reads process.env, localStorage, window or session state.
 */
import { parse, stringify, toSafeNumberOrThrow } from "lossless-json";
import { AiplexError, parseRetryAfter, redactText, redactValue } from "./errors.js";

export { isRevisionConflict, isRevisionRequired, parseRetryAfter, PRECONDITION_REQUIRED, REVISION_CONFLICT, REVISION_REQUIRED } from "./errors.js";

export type Revision = number | bigint;
export type IntegerMode = "bigint" | "string" | "safe-integer";

/** Exact JSON integers survive a read/modify/write. Monetary strings stay strings. */
export function parseJSON(text: string, integerMode: IntegerMode = "bigint"): unknown {
  return parse(text, null, { parseNumber: (token: string) => {
    if (integerMode === "safe-integer") {
      if (!/^-?\d+$/.test(token) || !Number.isSafeInteger(Number(token))) throw new RangeError("JSON numbers must be exact browser-safe decimal integers");
      return Number(token);
    }
    if (/^-?\d+$/.test(token)) {
      const integer = BigInt(token);
      if (integer > BigInt(Number.MAX_SAFE_INTEGER) || integer < BigInt(Number.MIN_SAFE_INTEGER)) {
        return integerMode === "string" ? token : integer;
      }
    }
    const number = toSafeNumberOrThrow(token, { approx: true });
    if (Number.isInteger(number) && !Number.isSafeInteger(number)) throw new RangeError("JSON number cannot be represented as an exact safe integer");
    return number;
  } });
}

/** BigInt extensions serialize as JSON numbers, without truncation or string coercion. */
export function stringifyJSON(value: unknown): string {
  const text = stringify(value);
  if (text === undefined) throw new TypeError("a JSON value is required");
  return text;
}

/** Reject resource IDs that URL normalization or repeated decoding could reroute. */
export function encodeResourceId(id: string): string {
  if (typeof id !== "string" || !id || id.trim() !== id || new TextEncoder().encode(id).length > 512) {
    throw new TypeError("id must be a non-empty string of at most 512 UTF-8 bytes without surrounding whitespace");
  }
  // Go's URL parser keeps RawPath for noncanonical escaping. Chi then returns
  // the escaped spelling to the handler instead of the original resource ID.
  const encoded = encodeURIComponent(id)
    .replace(/[!'()*]/g, char => `%${char.charCodeAt(0).toString(16).toUpperCase()}`)
    .replace(/%(?:24|26|2B|2C|3A|3B|3D|40)/g, escape => decodeURIComponent(escape));
  let current = encoded;
  for (let depth = 0; depth < 8; depth++) {
    if (current === "." || current === ".." || /[/\\\u0000-\u001f\u007f]/.test(current)) throw new TypeError("id must be a single resource path segment");
    let decoded: string;
    try { decoded = decodeURIComponent(current); } catch { throw new TypeError("id contains invalid path encoding"); }
    if (decoded === current) return encoded;
    current = decoded;
  }
  throw new TypeError("id contains excessive path encoding");
}

/** Relative browser requests must stay on this origin, including after URL normalization. */
export function assertLocalPath(path: string): void {
  if (!path.startsWith("/") || path.startsWith("//") || /[\\\u0000\r\n]/.test(path)) {
    throw new TypeError("an absolute local API path is required");
  }
  const url = new URL(path, "https://aiplex.invalid");
  if (url.origin !== "https://aiplex.invalid" || url.hash) throw new TypeError("an absolute local API path is required");
}

export function revisionHeader(revision: Revision, deletion = false, quoted = false): string {
  // Persisted revisions use the common signed 64-bit store boundary.
  if ((typeof revision !== "bigint" && (typeof revision !== "number" || !Number.isSafeInteger(revision))) || revision < 0 || revision > 9223372036854775807n || (deletion && revision === 0) || (deletion && revision === 0n)) {
    throw new TypeError(deletion ? "revision for delete must be a positive int64 integer" : "revision must be a non-negative int64 integer");
  }
  return quoted ? `"${revision}"` : String(revision);
}

/** Query values are not truth-tested: false, 0 and exact correlation filters survive. */
export function queryParams(values: Record<string, unknown>): URLSearchParams {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(values)) {
    if (value === undefined || value === null) continue;
    if (key === "tags") {
      if (typeof value !== "object" || Array.isArray(value)) throw new TypeError("tags must be an object");
      for (const [tag, tagValue] of Object.entries(value)) {
        if (typeof tagValue !== "string") throw new TypeError("tag values must be strings");
        params.set(`tag.${tag}`, tagValue);
      }
      continue;
    }
    if (value === "") {
      if (["request_id", "client_request_id", "parent_request_id", "trace_id"].includes(key)) throw new TypeError(`${key} must not be empty; omit it to not filter`);
      continue;
    }
    if (!["string", "number", "boolean", "bigint"].includes(typeof value)) throw new TypeError(`${key} must be a scalar query value`);
    params.set(key, String(value));
  }
  return params;
}

export class HTTPError extends Error {
  readonly status: number | null;
  readonly code: string;
  readonly details: unknown;
  readonly requestId: string | null;
  readonly upstreamRequestId: string | null;
  readonly traceId: string | null;
  readonly attemptId: string | null;
  readonly etag: string | null;
  /** Milliseconds the server asked the caller to wait (Retry-After), or null. */
  readonly retryAfterMs: number | null;
  constructor(message: string, status: number | null, code: string, details?: unknown, requestId?: string | null, traceId?: string | null, retryAfterMs?: number | null, attemptId?: string | null, etag?: string | null, upstreamRequestId?: string | null) {
    super(message); this.name = "HTTPError"; this.status = status; this.code = code; this.details = details;
    this.requestId = requestId ?? null; this.upstreamRequestId = upstreamRequestId ?? null;
    this.traceId = traceId ?? null; this.retryAfterMs = retryAfterMs ?? null;
    this.attemptId = attemptId ?? null; this.etag = etag ?? null;
  }
}

function isObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

async function responseText(response: Response): Promise<string | undefined> {
  return typeof response.text === "function" ? response.text() : undefined;
}

/**
 * Supports the API envelope, JSON-RPC refusals, and opt-in bounded plain text.
 * A symbolic body code takes precedence over X-Aiplex-Error-Code, followed by
 * a numeric JSON-RPC fallback and then "unknown". JSON-RPC numbers describe a
 * protocol category, so they must not hide the specific AIPlex authority code.
 * A local budget 429 normalizes native aliases to QUOTA_BUDGET_EXHAUSTED.
 * The request ID comes from the body, else X-Aiplex-Request-Id, X-Request-Id, or X-Upstream-Request-Id.
 * Retry-After becomes retryAfterMs.
 */
export async function readHTTPError(response: Response, token = "", plainText = false): Promise<HTTPError> {
  let raw: string | undefined;
  let body: unknown;
  let parsed = false;
  try {
    raw = await responseText(response);
    body = raw === undefined ? await response.json() : parseJSON(raw);
    parsed = true;
  } catch { /* fall back to bounded, safe status text */ }
  const obj = isObject(body) ? body : {};
  const rpc = isObject(obj["error"]) ? obj["error"] : {};
  const scalar = (v: unknown): string | undefined => typeof v === "string" || typeof v === "number" ? String(v) : undefined;
  let message = scalar(obj["message"]) ?? (typeof obj["error"] === "string" ? obj["error"] : scalar(rpc["message"]));
  const contentType = response.headers?.get("Content-Type")?.split(";", 1)[0]?.trim().toLowerCase();
  if (!parsed && plainText && contentType === "text/plain") {
    const line = (raw ?? "").replace(/\s+/g, " ").trim();
    if (line) message = line.length > 300 ? `${line.slice(0, 299)}…` : line;
  }
  const header = (name: string): string | undefined => response.headers?.get(name)?.trim() || undefined;
  const symbolicCode = (value: unknown): string | undefined => typeof value === "string" && value.trim() !== "" ? value : undefined;
  const headerCode = header("X-Aiplex-Error-Code");
  let code = symbolicCode(obj["code"]) ?? symbolicCode(rpc["code"]) ?? headerCode
    ?? scalar(obj["code"]) ?? scalar(rpc["code"]) ?? "unknown";
  let details = obj["details"];
  // Provider-native aliases alone do not identify a local budget refusal.
  if (response.status === 429 && headerCode === "QUOTA_BUDGET_EXHAUSTED"
      && [headerCode, "insufficient_quota", "quota_budget_exhausted"].includes(code)) {
    code = headerCode;
    const recovery: Record<string, unknown> = { automatic_retry: false };
    for (const [key, name] of Object.entries({
      budget_id: "X-Aiplex-Budget-ID", reservation: "X-Aiplex-Reservation",
      remaining: "X-Aiplex-Remaining", self_service_topup_url: "X-Aiplex-Top-Up-URL",
    })) {
      const value = header(name);
      if (value) recovery[key] = value;
    }
    details = { ...(isObject(details) ? details : {}), ...recovery };
  }
  const upstreamRequestId = header("X-Upstream-Request-Id");
  const requestId = typeof obj["request_id"] === "string" ? obj["request_id"] : header("X-Aiplex-Request-Id") ?? header("X-Request-Id") ?? upstreamRequestId;
  return new HTTPError(
    redactText(message || response.statusText || `HTTP ${response.status}`, token), response.status,
    redactText(code, token), redactValue(details, token),
    requestId !== undefined ? redactText(requestId, token) : null,
    typeof obj["trace_id"] === "string" ? redactText(obj["trace_id"], token) : null,
    parseRetryAfter(response.headers?.get("Retry-After")),
    redactText(header("X-Aiplex-Attempt-ID") ?? "", token) || null,
    redactText(header("ETag") ?? "", token) || null,
    upstreamRequestId !== undefined ? redactText(upstreamRequestId, token) : null,
  );
}

function refusedRedirect(response: Response, url: string, token: string): HTTPError {
  let target = "";
  const location = response.headers?.get("location");
  if (location) {
    try { const parsed = new URL(location, url); if (parsed.host && parsed.host.length <= 253) target = ` to ${parsed.protocol}//${parsed.host}`; } catch { /* omit unsafe/unusable location */ }
  }
  return new HTTPError(redactText(`the API answered with a redirect${target || " (the answer has no usable Location)"}; the client does not follow redirects because they can forward credentials and request bodies. Check AIPLEX_URL and proxy configuration`, token), response.status || null, "redirect_refused");
}

/** Keep Record header spelling for compatibility; correctly accept Headers/tuples too. */
export function headersRecord(input?: HeadersInit): Record<string, string> {
  if (!input) return {};
  if (input instanceof Headers || Array.isArray(input)) { const result: Record<string, string> = {}; new Headers(input).forEach((value, key) => { result[key] = value; }); return result; }
  return { ...input };
}

export interface HTTPRequestOptions extends RequestInit {
  token?: string | null;
  json?: unknown;
  /** Request timeout in milliseconds. Pass 0 to disable the client timeout timer (e.g. for streaming or long-running calls). */
  timeoutMs?: number;
  fetch?: typeof fetch;
  plainTextErrors?: boolean;
  onUnauthorized?: () => void;
}

/** Decode stays inside the cancellation lifetime, including response body reads. */
export async function httpRequest<T>(url: string, options: HTTPRequestOptions = {}, decode?: (response: Response) => Promise<T>): Promise<T> {
  const { token, json, timeoutMs, fetch: fetchImpl = globalThis.fetch, plainTextErrors, onUnauthorized, ...init } = options;
  if (timeoutMs !== undefined && (!Number.isFinite(timeoutMs) || timeoutMs < 0)) throw new TypeError("timeoutMs must be non-negative");
  const effectiveTimeout = timeoutMs !== undefined && timeoutMs > 0 ? timeoutMs : undefined;
  const controller = new AbortController();
  // Without a timeout, preserve the caller's signal identity through streams
  // and after completion. Only a timeout needs a composed controller/listener.
  const signal = effectiveTimeout === undefined && init.signal ? init.signal : controller.signal;
  const abort = () => controller.abort(init.signal?.reason);
  if (signal === controller.signal) {
    if (init.signal?.aborted) abort();
    else init.signal?.addEventListener("abort", abort, { once: true });
  }
  const timer = effectiveTimeout === undefined ? undefined : setTimeout(() => controller.abort(new DOMException("Request timed out", "TimeoutError")), effectiveTimeout);
  const headers = headersRecord(init.headers);
  for (const key of Object.keys(headers)) if (key.toLowerCase() === "authorization") delete headers[key];
  if (token) headers["Authorization"] = `Bearer ${token}`;
  if (json !== undefined) {
    for (const key of Object.keys(headers)) if (key.toLowerCase() === "content-type") delete headers[key];
    headers["Content-Type"] = "application/json";
  }
  try {
    signal.throwIfAborted();
    const response = await fetchImpl(url, { ...init, headers, body: json === undefined ? init.body : stringifyJSON(json), redirect: "manual", signal });
    if (signal.aborted) { await response.body?.cancel().catch(() => undefined); signal.throwIfAborted(); }
    if (response.type === "opaqueredirect" || [301, 302, 303, 307, 308].includes(response.status)) {
      await response.body?.cancel().catch(() => undefined); throw refusedRedirect(response, url, token ?? "");
    }
    if (response.status < 200 || response.status >= 300) {
      const refusal = await readHTTPError(response, token ?? "", plainTextErrors);
      // This refusal is about the user's session at the provider of a
      // connection. The AIPlex session is valid.
      if (response.status === 401 && refusal.code !== "DELEGATED_OAUTH_REQUIRED") onUnauthorized?.();
      throw refusal;
    }
    if (response.status === 204) return undefined as T;
    let result: T;
    if (decode) result = await decode(response);
    else {
      const text = await responseText(response);
      try { result = (text === undefined ? await response.json() : parseJSON(text)) as T; }
      catch { throw new HTTPError("response body is not valid JSON", null, "decode_error"); }
    }
    signal.throwIfAborted();
    return result;
  } catch (error) {
    if (signal.aborted) throw signal.reason;
    if (error instanceof HTTPError || error instanceof AiplexError) throw error;
    const name = error instanceof Error ? error.name : "Error";
    throw new HTTPError(`request failed: ${redactText(name, token ?? "")}. Check the network connection and API URL.`, null, "transport_error");
  } finally {
    if (timer !== undefined) clearTimeout(timer);
    if (signal === controller.signal) init.signal?.removeEventListener("abort", abort);
  }
}
