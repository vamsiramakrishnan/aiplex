package aiplex.authz

import rego.v1

default allow := false

# Extract Bearer token strictly; fail closed on missing or malformed header.
bearer_token := raw if {
    auth := input.attributes.request.http.headers.authorization
    startswith(auth, "Bearer ")
    raw := trim_prefix(auth, "Bearer ")
    raw != ""
}

# Verify signature, issuer, audience, and expiry against operator-supplied JWKS
# (data.aiplex.jwks: the JWKS JSON document as a string).
# Fails closed when data.aiplex.jwks or data.aiplex.issuer is unset.
verified_token := result if {
    jwks := data.aiplex.jwks
    issuer := data.aiplex.issuer
    jwks != ""
    issuer != ""
    result := io.jwt.decode_verify(
        bearer_token,
        {
            "cert": jwks, # "cert" accepts a JWKS document; "jwks" is not a decode_verify constraint
            "iss": issuer,
            "aud": data.aiplex.audience,
            "time": time.now_ns(),
        },
    )
    result[0] == true
}

claims := verified_token[2]
scopes := split(object.get(claims, "scope", ""), " ")
body := parsed if {
    raw := object.get(input.attributes.request.http, "body", "")
    raw != ""
    parsed := json.unmarshal(raw)
}
path := input.attributes.request.http.path

has_path_traversal(p) if {
    base_path := split(p, "?")[0]
    lower_path := lower(base_path)
    some needle in {"//", "\\", "%2e", "%2f", "%5c"}
    contains(lower_path, needle)
}

has_path_traversal(p) if {
    base_path := split(p, "?")[0]
    some seg in split(base_path, "/")
    seg in {".", ".."}
}

# ── Access Points (/ap/<id>/...) ──
# Authenticated callers pass through to aiplex-api for per-access-point subject
# admission, budget accounting, hooks, and model allowlists.
allow if {
    verified_token[0] == true
    startswith(path, "/ap/")
    not has_path_traversal(path)
    segments := split(trim_prefix(split(path, "?")[0], "/ap/"), "/")
    count(segments) >= 2
    segments[0] != ""
    segments[1] != ""
}

# ── MCPlex: tool calls ──
allow if {
    body.method == "tools/call"
    sprintf("mcp:tools:%s", [body.params.name]) in scopes
}

# ── A2APlex: agent-to-agent task delegation ──
allow if {
    startswith(path, "/a2a/")
    sprintf("a2a:task:%s", [body.task_type]) in scopes
}

# ── LLMPlex: model inference ──
allow if {
    startswith(path, "/llm/")
    model := input.attributes.request.http.headers["x-model-id"]
    sprintf("llm:model:%s", [model]) in scopes
}

# ── SkillsPlex: skill invocation (skills/invoke JSON-RPC) ──
allow if {
    body.method == "skills/invoke"
    sprintf("skill:invoke:%s", [body.params.name]) in scopes
}

# ── SkillsPlex: HTTP-style skill calls under /skills/ ──
allow if {
    startswith(path, "/skills/")
    sprintf("skill:invoke:%s", [body.skill_name]) in scopes
}

# ── Discovery (protocol-scoped planes only) ──
allow if {
    verified_token[0] == true
    not has_path_traversal(path)
    regex.match("^/(mcp|skills|a2a|ap)/", path)
    body.method in {"initialize", "tools/list", "resources/list",
                    "tasks/list", "agents/list", "models/list",
                    "skills/list", "ping"}
}

# ── Runs ──
# GET /api/v1/runs* and per-run subroutes require aiplex:runs:read.
# Operator-action POSTs each require their own action-scoped grant.

method := input.attributes.request.http.method

allow if {
    method == "GET"
    startswith(path, "/api/v1/runs")
    "aiplex:runs:read" in scopes
}

# Operator actions — POST /api/v1/runs/{id}/{action}.
# We parse the last path segment as the action name and require the
# matching aiplex:runs:{action} scope.
allow if {
    method == "POST"
    startswith(path, "/api/v1/runs/")
    not has_path_traversal(path)
    segments := split(trim_prefix(split(path, "?")[0], "/api/v1/runs/"), "/")
    count(segments) == 2
    segments[0] != ""
    action := segments[1]
    action in {"redrive", "reconcile", "cancel", "signal", "compensate", "compact"}
    sprintf("aiplex:runs:%s", [action]) in scopes
}
