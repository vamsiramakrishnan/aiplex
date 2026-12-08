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

// Fail-closed egress callout helper. Never mints, caches, or injects credentials;
// requires a caller-supplied runtime OIDC bearer token.
async function evaluateEgressCall({
  targetUrl,
  method = "POST",
  resourceType = "fetch",
  bearerToken,
  workspaceDomain = "",
} = {}) {
  const policy = await readManagedPolicy();
  if (!policy.configured) {
    return {
      allowed: false,
      reason: policy.reason || "managed_policy_unconfigured",
    };
  }

  const safeTarget = validateEndpointURL(targetUrl);
  if (!safeTarget) {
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

  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), 5000);
  try {
    const response = await fetch(`${policy.egress_callout_url}/evaluate`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${bearerToken.trim()}`,
      },
      body: JSON.stringify({
        access_point_id: policy.access_point_id,
        mode: policy.mode,
        target_url: safeTarget,
        method: String(method || "POST").toUpperCase(),
        resource_type: String(resourceType || "fetch"),
        workspace_domain:
          typeof workspaceDomain === "string" ? workspaceDomain.trim() : "",
      }),
      signal: controller.signal,
    });

    if (!response.ok) {
      return {
        allowed: false,
        reason: "egress_callout_denied",
        status: response.status,
      };
    }

    let body;
    try {
      body = await response.json();
    } catch {
      return {
        allowed: false,
        reason: "invalid_egress_response",
      };
    }

    if (body && body.allowed === true) {
      return {
        allowed: true,
        decision: body,
      };
    }
    return {
      allowed: false,
      reason: (body && body.reason) || "egress_denied",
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
    const response = await fetch(`${policy.egress_callout_url}/health`, {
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
    checkHealth,
  };
}
