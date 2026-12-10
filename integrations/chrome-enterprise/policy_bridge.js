// AIPlex Enterprise Browser Companion (Manifest V3 service worker scaffold).
// Zero embedded secrets: configuration is read exclusively from MDM-enforced
// chrome.storage.managed and fails closed when unconfigured or unauthenticated.

const MANAGED_POLICY_KEYS = [
  "aiplex_base_url",
  "access_point_id",
  "egress_callout_url",
  "mode",
  "allowed_workspace_domains",
];

function isLoopbackHost(hostname) {
  const host = String(hostname || "").toLowerCase();
  return host === "localhost" || host === "127.0.0.1" || host === "::1" || host === "[::1]";
}

function validateEndpointURL(raw) {
  if (typeof raw !== "string") {
    return null;
  }
  const trimmed = raw.trim();
  if (!trimmed || /[\x00\r\n\t]/.test(trimmed)) {
    return null;
  }
  let parsed;
  try {
    parsed = new URL(trimmed);
  } catch {
    return null;
  }
  if (parsed.username || parsed.password || parsed.search || parsed.hash) {
    return null;
  }
  if (parsed.protocol === "https:") {
    return trimmed.replace(/\/+$/, "");
  }
  if (parsed.protocol === "http:" && isLoopbackHost(parsed.hostname)) {
    return trimmed.replace(/\/+$/, "");
  }
  return null;
}

function validateTargetURL(raw) {
  if (typeof raw !== "string") {
    return null;
  }
  const trimmed = raw.trim();
  if (!trimmed || /[\x00\r\n\t]/.test(trimmed)) {
    return null;
  }
  let parsed;
  try {
    parsed = new URL(trimmed);
  } catch {
    return null;
  }
  if (parsed.username || parsed.password || parsed.hash) {
    return null;
  }
  if (
    parsed.protocol !== "https:" &&
    !(parsed.protocol === "http:" && isLoopbackHost(parsed.hostname))
  ) {
    return null;
  }
  return parsed.search ? trimmed : trimmed.replace(/\/+$/, "");
}

function isValidRuntimeToken(token) {
  return (
    typeof token === "string" &&
    token.trim().length > 0 &&
    !/[\x00\r\n]/.test(token)
  );
}

async function readManagedPolicy() {
  if (
    typeof chrome === "undefined" ||
    !chrome.storage ||
    !chrome.storage.managed
  ) {
    return {
      configured: false,
      reason: "chrome_managed_storage_unavailable",
    };
  }

  const raw = await chrome.storage.managed.get(MANAGED_POLICY_KEYS);
  const egressCalloutURL = validateEndpointURL(raw.egress_callout_url);
  const aiplexBaseURL = validateEndpointURL(raw.aiplex_base_url);
  const accessPointID =
    typeof raw.access_point_id === "string" ? raw.access_point_id.trim() : "";
  const mode =
    raw.mode === "managed-egress" || raw.mode === "gateway-bridge"
      ? raw.mode
      : "";
  const allowedWorkspaceDomains = Array.isArray(raw.allowed_workspace_domains)
    ? raw.allowed_workspace_domains.filter(
        (d) => typeof d === "string" && d.trim().length > 0
      )
    : [];

  if (!egressCalloutURL || !accessPointID) {
    return {
      configured: false,
      reason: "managed_policy_unconfigured",
      aiplex_base_url: aiplexBaseURL || "",
      access_point_id: accessPointID,
      egress_callout_url: egressCalloutURL || "",
      mode: mode || "managed-egress",
      allowed_workspace_domains: allowedWorkspaceDomains,
    };
  }

  return {
    configured: true,
    aiplex_base_url: aiplexBaseURL || "",
    access_point_id: accessPointID,
    egress_callout_url: egressCalloutURL,
    mode: mode || "managed-egress",
    allowed_workspace_domains: allowedWorkspaceDomains,
  };
}

function parseTargetURL(raw) {
  const safe = validateTargetURL(raw);
  if (!safe) {
    return null;
  }
  try {
    const parsed = new URL(safe);
    return {
      url: safe,
      destination_host: parsed.hostname,
      destination_path: (parsed.pathname || "/") + (parsed.search || ""),
    };
  } catch {
    return null;
  }
}

function buildHealthURL(policy) {
  if (policy.aiplex_base_url) {
    return `${policy.aiplex_base_url}/readyz`;
  }
  try {
    const parsed = new URL(policy.egress_callout_url);
    return `${parsed.origin}/readyz`;
  } catch {
    return `${policy.egress_callout_url}/readyz`;
  }
}

// Fail-closed egress callout helper. Never mints, caches, or injects credentials;
// requires a caller-supplied runtime OIDC bearer token.
async function evaluateEgressCall({
  targetUrl,
  method = "POST",
  wireFormat = "antigravity-web",
  proxyId = "chrome-enterprise",
  model = "",
  body,
  elevationId = "",
  bearerToken,
} = {}) {
  const policy = await readManagedPolicy();
  if (!policy.configured) {
    return {
      allowed: false,
      reason: policy.reason || "managed_policy_unconfigured",
    };
  }

  const parsedTarget = parseTargetURL(targetUrl);
  if (!parsedTarget) {
    return {
      allowed: false,
      reason: "invalid_target_url",
    };
  }

  if (!isValidRuntimeToken(bearerToken)) {
    return {
      allowed: false,
      reason: "oidc_bearer_token_required",
    };
  }

  const payload = {
    proxy_id: typeof proxyId === "string" && proxyId.trim() ? proxyId.trim() : "chrome-enterprise",
    destination_host: parsedTarget.destination_host,
    destination_path: parsedTarget.destination_path,
    method: String(method || "POST").toUpperCase(),
    wire_format: String(wireFormat || "antigravity-web"),
    access_point_id: policy.access_point_id,
  };
  if (typeof model === "string" && model.trim()) {
    payload.model = model.trim();
  }
  if (body !== undefined && body !== null) {
    payload.body = body;
  }

  const headers = {
    "Content-Type": "application/json",
    Authorization: `Bearer ${bearerToken.trim()}`,
  };
  if (typeof elevationId === "string" && elevationId.trim() && !/[\x00\r\n]/.test(elevationId)) {
    headers["X-Aiplex-Elevation-Id"] = elevationId.trim();
  }

  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), 5000);
  try {
    const response = await fetch(`${policy.egress_callout_url}/evaluate`, {
      method: "POST",
      headers,
      body: JSON.stringify(payload),
      signal: controller.signal,
    });

    let resBody = null;
    try {
      resBody = await response.json();
    } catch {
      resBody = null;
    }

    if (!response.ok) {
      return {
        allowed: false,
        reason: (resBody && (resBody.code || resBody.reason)) || "egress_callout_denied",
        status: response.status,
        elevation_id: (resBody && resBody.elevation_id) || response.headers.get("X-Aiplex-Elevation-Id") || "",
        www_authenticate: (resBody && resBody.www_authenticate) || response.headers.get("WWW-Authenticate") || "",
        message: (resBody && resBody.message) || "",
      };
    }

    if (!resBody || typeof resBody !== "object") {
      return {
        allowed: false,
        reason: "invalid_egress_response",
      };
    }

    if (resBody.decision === "allow") {
      return {
        allowed: true,
        reservation_id: resBody.reservation_id || "",
        hook_decision: resBody.hook_decision || "",
        transformed_body: resBody.transformed_body,
        decision: resBody,
      };
    }
    return {
      allowed: false,
      reason: resBody.code || resBody.reason || "egress_denied",
      message: resBody.message || "",
      elevation_id: resBody.elevation_id || response.headers.get("X-Aiplex-Elevation-Id") || "",
      www_authenticate: resBody.www_authenticate || response.headers.get("WWW-Authenticate") || "",
      decision: resBody,
    };
  } catch {
    return {
      allowed: false,
      reason: "egress_callout_unreachable",
    };
  } finally {
    clearTimeout(timeout);
  }
}

async function settleEgressCall({
  reservationId,
  httpStatus = 200,
  aborted = false,
  latencyMs = 0,
  responseContentType = "",
  responseBody,
  responseText = "",
  observedUsage,
  bearerToken,
} = {}) {
  const policy = await readManagedPolicy();
  if (!policy.configured) {
    return {
      settled: false,
      decision: "deny",
      reason: policy.reason || "managed_policy_unconfigured",
    };
  }
  if (!isValidRuntimeToken(bearerToken)) {
    return {
      settled: false,
      decision: "deny",
      reason: "oidc_bearer_token_required",
    };
  }
  if (typeof reservationId !== "string" || !reservationId.trim()) {
    return {
      settled: false,
      decision: "deny",
      reason: "reservation_id_required",
    };
  }

  const payload = {
    reservation_id: reservationId.trim(),
    http_status: Number.isInteger(httpStatus) ? httpStatus : 0,
  };
  if (aborted) {
    payload.aborted = true;
  }
  if (typeof latencyMs === "number" && latencyMs > 0) {
    payload.latency_ms = Math.trunc(latencyMs);
  }
  if (typeof responseContentType === "string" && responseContentType.trim()) {
    payload.response_content_type = responseContentType.trim();
  }
  if (responseBody !== undefined && responseBody !== null) {
    payload.response_body = responseBody;
  } else if (typeof responseText === "string" && responseText.length > 0) {
    payload.response_text = responseText;
  }
  if (observedUsage && typeof observedUsage === "object") {
    payload.observed_usage = observedUsage;
  }

  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), 5000);
  try {
    const response = await fetch(`${policy.egress_callout_url}/settle`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${bearerToken.trim()}`,
      },
      body: JSON.stringify(payload),
      signal: controller.signal,
    });
    let resBody = null;
    try {
      resBody = await response.json();
    } catch {
      return {
        settled: false,
        decision: "deny",
        reason: "invalid_egress_response",
        status: response.status,
      };
    }
    if (!response.ok || !resBody || typeof resBody !== "object") {
      return {
        settled: false,
        decision: "deny",
        reason: (resBody && resBody.code) || "egress_settle_failed",
        message: (resBody && resBody.message) || "",
        status: response.status,
      };
    }
    return resBody;
  } catch {
    return {
      settled: false,
      decision: "deny",
      reason: "egress_callout_unreachable",
    };
  } finally {
    clearTimeout(timeout);
  }
}

async function checkHealth({ bearerToken } = {}) {
  const policy = await readManagedPolicy();
  if (!policy.configured) {
    return {
      ok: false,
      configured: false,
      reason: policy.reason || "managed_policy_unconfigured",
    };
  }

  const headers = {};
  if (isValidRuntimeToken(bearerToken)) {
    headers.Authorization = `Bearer ${bearerToken.trim()}`;
  }

  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), 5000);
  try {
    const response = await fetch(buildHealthURL(policy), {
      method: "GET",
      headers,
      signal: controller.signal,
    });
    return {
      ok: response.ok,
      configured: true,
      status: response.status,
      mode: policy.mode,
      access_point_id: policy.access_point_id,
    };
  } catch {
    return {
      ok: false,
      configured: true,
      reason: "egress_callout_unreachable",
    };
  } finally {
    clearTimeout(timeout);
  }
}

if (
  typeof chrome !== "undefined" &&
  chrome.runtime &&
  chrome.runtime.onMessage
) {
  chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
    (async () => {
      try {
        switch (message && message.type) {
          case "aiplex:get_managed_policy":
            sendResponse(await readManagedPolicy());
            return;
          case "aiplex:evaluate_egress":
            sendResponse(await evaluateEgressCall(message.payload || {}));
            return;
          case "aiplex:settle_egress":
            sendResponse(await settleEgressCall(message.payload || {}));
            return;
          case "aiplex:health_check":
            sendResponse(await checkHealth(message.payload || {}));
            return;
          default:
            sendResponse({ ok: false, allowed: false, reason: "unknown_action" });
        }
      } catch {
        sendResponse({
          ok: false,
          allowed: false,
          reason: "policy_bridge_error",
        });
      }
    })();
    return true;
  });
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    MANAGED_POLICY_KEYS,
    validateEndpointURL,
    readManagedPolicy,
    evaluateEgressCall,
    settleEgressCall,
    checkHealth,
  };
}
