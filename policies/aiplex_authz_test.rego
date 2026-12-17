package aiplex.authz_test

import rego.v1
import data.aiplex.authz

# Mock JWT token construction for tests. Real OPA decodes via
# io.jwt.decode_verify with the issuer's JWKs; for unit tests we
# stub the `claims` and exercise the allow rules.

# Helper: an input with the given scope string + path + method.
mk_input(scope, path, method) := {
    "attributes": {"request": {"http": {
        "headers": {"authorization": "Bearer fake"},
        "path": path,
        "method": method,
        "body": "{}",
    }}}
}

# ── Runs read ─────────────────────────────────────────────────────────────

test_runs_read_allowed if {
    authz.allow with input as mk_input("aiplex:runs:read", "/api/v1/runs", "GET")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:read"}]
}

test_runs_read_subroute_allowed if {
    authz.allow with input as mk_input("aiplex:runs:read", "/api/v1/runs/r-1/events", "GET")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:read"}]
}

test_runs_read_denied_without_scope if {
    not authz.allow with input as mk_input("", "/api/v1/runs", "GET")
        with authz.verified_token as [true, {}, {"scope": ""}]
}

# ── Runs operator actions ────────────────────────────────────────────────

test_runs_redrive_allowed_with_scope if {
    authz.allow with input as mk_input("aiplex:runs:redrive", "/api/v1/runs/r-1/redrive", "POST")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:redrive"}]
}

test_runs_reconcile_allowed_with_scope if {
    authz.allow with input as mk_input("aiplex:runs:reconcile", "/api/v1/runs/r-1/reconcile", "POST")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:reconcile"}]
}

test_runs_cancel_allowed_with_scope if {
    authz.allow with input as mk_input("aiplex:runs:cancel", "/api/v1/runs/r-1/cancel", "POST")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:cancel"}]
}

test_runs_signal_allowed_with_scope if {
    authz.allow with input as mk_input("aiplex:runs:signal", "/api/v1/runs/r-1/signal", "POST")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:signal"}]
}

test_runs_compensate_allowed_with_scope if {
    authz.allow with input as mk_input("aiplex:runs:compensate", "/api/v1/runs/r-1/compensate", "POST")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:compensate"}]
}

test_runs_compact_allowed_with_scope if {
    authz.allow with input as mk_input("aiplex:runs:compact", "/api/v1/runs/r-1/compact", "POST")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:compact"}]
}

test_runs_compact_denied_without_scope if {
    not authz.allow with input as mk_input("aiplex:runs:read", "/api/v1/runs/r-1/compact", "POST")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:read"}]
}

# ── Discovery auth & path gating ─────────────────────────────────────────

mk_unauth_input(path, method, raw_body) := {
    "attributes": {"request": {"http": {
        "headers": {},
        "path": path,
        "method": method,
        "body": raw_body,
    }}}
}

mk_auth_body_input(path, method, raw_body) := {
    "attributes": {"request": {"http": {
        "headers": {"authorization": "Bearer fake"},
        "path": path,
        "method": method,
        "body": raw_body,
    }}}
}

test_unauthenticated_ping_on_llm_denied if {
    not authz.allow with input as mk_unauth_input("/llm/v1/chat/completions", "POST", "{\"method\":\"ping\"}")
}

test_unauthenticated_ping_on_budgets_denied if {
    not authz.allow with input as mk_unauth_input("/api/v1/budgets", "GET", "{\"method\":\"ping\"}")
}

test_unauthenticated_ping_on_mcp_denied if {
    not authz.allow with input as mk_unauth_input("/mcp/server", "POST", "{\"method\":\"ping\"}")
}

test_authenticated_ping_on_llm_denied if {
    not authz.allow with input as mk_auth_body_input("/llm/v1/chat/completions", "POST", "{\"method\":\"ping\"}")
        with authz.verified_token as [true, {}, {"scope": ""}]
}

test_authenticated_ping_on_budgets_denied if {
    not authz.allow with input as mk_auth_body_input("/api/v1/budgets", "GET", "{\"method\":\"ping\"}")
        with authz.verified_token as [true, {}, {"scope": ""}]
}

test_authenticated_discovery_on_mcp_allowed if {
    authz.allow with input as mk_auth_body_input("/mcp/server", "POST", "{\"method\":\"tools/list\"}")
        with authz.verified_token as [true, {}, {"scope": ""}]
    authz.allow with input as mk_auth_body_input("/mcp/server", "POST", "{\"method\":\"ping\"}")
        with authz.verified_token as [true, {}, {"scope": ""}]
}

# ── Access point path traversal ──────────────────────────────────────────

test_ap_path_traversal_denied if {
    every bad_path in [
        "/ap/../api/v1/budgets",
        "/ap/team/..",
        "/ap/team/.",
        "/ap/./v1/chat",
        "/ap/team//v1/chat",
        "/ap/team\\v1/chat",
        "/ap/team/%2e%2e/admin",
        "/ap/team/%2E/admin",
        "/ap/team/a%2fb",
        "/ap/team/a%5cb",
        "/ap/team/",
    ] {
        not authz.allow with input as mk_input("", bad_path, "GET")
            with authz.verified_token as [true, {}, {"scope": ""}]
    }
}

test_ap_well_known_dot_segment_allowed if {
    authz.allow with input as mk_input("", "/ap/team-ap/.well-known/agent.json", "GET")
        with authz.verified_token as [true, {}, {"scope": ""}]
}

# ── Denials ───────────────────────────────────────────────────────────────

test_runs_redrive_denied_without_scope if {
    not authz.allow with input as mk_input("aiplex:runs:read", "/api/v1/runs/r-1/redrive", "POST")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:read"}]
}

test_runs_redrive_denied_with_wrong_action_scope if {
    not authz.allow with input as mk_input("aiplex:runs:cancel", "/api/v1/runs/r-1/redrive", "POST")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:cancel"}]
}

test_runs_unknown_action_denied if {
    not authz.allow with input as mk_input("aiplex:runs:redrive", "/api/v1/runs/r-1/delete", "POST")
        with authz.verified_token as [true, {}, {"scope": "aiplex:runs:redrive aiplex:runs:cancel"}]
}

# ── Shared scope vectors and bidirectional known deviations ──────────────
# opa test policies/ loads policies/scope_vectors.json into data.scope_vectors
# and policies/known_deviations.json into data.known_deviations.

vectors_by_id[v.id] := v if {
    some v in data.scope_vectors
}

opa_deviations[d.id] := d if {
    some d in data.known_deviations
    d.engine == "opa"
}

opa_deviation_list := [d |
    some d in data.known_deviations
    d.engine == "opa"
]

vector_body(v) := json.marshal(b) if {
    b := object.get(v, "body", null)
    b != null
}

vector_body(v) := "" if {
    object.get(v, "body", null) == null
}

vector_input(v) := {
    "attributes": {"request": {"http": {
        "headers": object.union({"authorization": "Bearer fake"}, object.get(v, "headers", {})),
        "path": v.path,
        "method": v.method,
        "body": vector_body(v),
    }}},
}

eval_vector(v) := result if {
    result := authz.allow with input as vector_input(v)
        with authz.verified_token as [true, {}, {"scope": concat(" ", v.scopes)}]
}

deviation_holds(d) if {
    v := vectors_by_id[d.id]
    d.actual != v.expect
    eval_vector(v) == d.actual
}

test_scope_vectors_loaded if {
    count(data.scope_vectors) > 0
    count(vectors_by_id) == count(data.scope_vectors)
}

test_known_deviations_unique_for_opa if {
    count(opa_deviations) == count(opa_deviation_list)
}

test_scope_vectors_match_expected if {
    mismatches := {v.id |
        some v in data.scope_vectors
        not opa_deviations[v.id]
        eval_vector(v) != v.expect
    }
    count(mismatches) == 0
}

test_known_deviations_still_deviate if {
    stale_or_invalid := {d.id |
        some d in data.known_deviations
        d.engine == "opa"
        not deviation_holds(d)
    }
    count(stale_or_invalid) == 0
}

# ── Real signature verification (no verified_token stub) ──────────────────
# Every test above stubs verified_token, so they cannot catch a broken
# io.jwt.decode_verify call. These sign a token and run the real rule. An
# HMAC key keeps the fixture self-contained; "cert" takes JWKS documents of
# any key type, so the same constraint path verifies RS256 and ES256 keys.

fixture_jwk := {"kty": "oct", "kid": "test", "alg": "HS256", "k": "c2lnbmluZy1rZXktZm9yLXBvbGljeS10ZXN0cy0zMmI"}

fixture_jwks := json.marshal({"keys": [fixture_jwk]})

signed(claims) := io.jwt.encode_sign({"alg": "HS256", "kid": "test", "typ": "JWT"}, claims, fixture_jwk)

bearer_input(token, path, method) := {"attributes": {"request": {"http": {
    "headers": {"authorization": concat(" ", ["Bearer", token])},
    "path": path,
    "method": method,
}}}}

valid_claims := {"iss": "https://issuer.test", "aud": "aiplex-api", "exp": 4102444800, "scope": "aiplex:runs:read"}

test_real_signature_verifies if {
    token := signed(valid_claims)
    authz.verified_token[0] == true with input as bearer_input(token, "/api/v1/runs", "GET")
        with data.aiplex.jwks as fixture_jwks
        with data.aiplex.issuer as "https://issuer.test"
        with data.aiplex.audience as "aiplex-api"
    authz.allow with input as bearer_input(token, "/api/v1/runs", "GET")
        with data.aiplex.jwks as fixture_jwks
        with data.aiplex.issuer as "https://issuer.test"
        with data.aiplex.audience as "aiplex-api"
}

test_real_signature_wrong_issuer_denied if {
    token := signed(object.union(valid_claims, {"iss": "https://other.test"}))
    not authz.allow with input as bearer_input(token, "/api/v1/runs", "GET")
        with data.aiplex.jwks as fixture_jwks
        with data.aiplex.issuer as "https://issuer.test"
        with data.aiplex.audience as "aiplex-api"
}

test_real_signature_wrong_audience_denied if {
    token := signed(object.union(valid_claims, {"aud": "someone-else"}))
    not authz.allow with input as bearer_input(token, "/api/v1/runs", "GET")
        with data.aiplex.jwks as fixture_jwks
        with data.aiplex.issuer as "https://issuer.test"
        with data.aiplex.audience as "aiplex-api"
}

test_real_signature_expired_denied if {
    token := signed(object.union(valid_claims, {"exp": 1}))
    not authz.allow with input as bearer_input(token, "/api/v1/runs", "GET")
        with data.aiplex.jwks as fixture_jwks
        with data.aiplex.issuer as "https://issuer.test"
        with data.aiplex.audience as "aiplex-api"
}

test_real_signature_foreign_key_denied if {
    other := {"kty": "oct", "kid": "test", "alg": "HS256", "k": "YW5vdGhlci1rZXktdGhhdC1tdXN0LW5vdC12ZXJpZnk"}
    token := io.jwt.encode_sign({"alg": "HS256", "kid": "test", "typ": "JWT"}, valid_claims, other)
    not authz.allow with input as bearer_input(token, "/api/v1/runs", "GET")
        with data.aiplex.jwks as fixture_jwks
        with data.aiplex.issuer as "https://issuer.test"
        with data.aiplex.audience as "aiplex-api"
}

test_real_signature_missing_jwks_denied if {
    token := signed(valid_claims)
    not authz.allow with input as bearer_input(token, "/api/v1/runs", "GET")
        with data.aiplex.jwks as ""
        with data.aiplex.issuer as "https://issuer.test"
        with data.aiplex.audience as "aiplex-api"
}

# ── Mutation-killing tests (tools/mutate-rego.py) ─────────────────────────
# Each test below pins one guard that operator mutation showed no other test
# exercised. Removing the guard named in the comment makes the test fail.

stub_token(scope) := [true, {}, {"scope": scope}]

body_input(path, method, headers, raw_body) := {"attributes": {"request": {"http": {
    "headers": object.union({"authorization": "Bearer fake"}, headers),
    "path": path,
    "method": method,
    "body": raw_body,
}}}}

# count(segments) >= 2: an access point with exactly one subpath segment.
test_ap_single_subpath_segment_allowed if {
    authz.allow with input as mk_input("", "/ap/team-ap/v1", "GET")
        with authz.verified_token as stub_token("")
}

# verified_token[0] == true in the access-point rule.
test_ap_without_verified_token_denied if {
    not authz.allow with input as mk_unauth_input("/ap/team-ap/v1/chat/completions", "POST", "{}")
    not authz.allow with input as mk_input("", "/ap/team-ap/v1/chat/completions", "POST")
        with authz.verified_token as [false, {}, {}]
}

# startswith(path, "/ap/"): a relative path is not an access point.
test_ap_rule_requires_ap_prefix if {
    not authz.allow with input as mk_input("", "api/v1/budgets", "GET")
        with authz.verified_token as stub_token("")
}

# body.method == "tools/call": a tool scope does not grant other MCP methods.
test_tool_scope_only_grants_tools_call if {
    not authz.allow with input as body_input("/api/v1/budgets", "POST", {},
        "{\"method\":\"resources/read\",\"params\":{\"name\":\"search\"}}")
        with authz.verified_token as stub_token("mcp:tools:search")
}

# body.method == "skills/invoke": a skill scope does not grant other methods.
test_skill_scope_only_grants_skills_invoke if {
    not authz.allow with input as body_input("/api/v1/budgets", "POST", {},
        "{\"method\":\"skills/delete\",\"params\":{\"name\":\"summarize\"}}")
        with authz.verified_token as stub_token("skill:invoke:summarize")
}

# startswith(path, "/a2a/"): an A2A scope only applies under /a2a/.
test_a2a_scope_only_under_a2a if {
    not authz.allow with input as body_input("/api/v1/budgets", "POST", {}, "{\"task_type\":\"review\"}")
        with authz.verified_token as stub_token("a2a:task:review")
}

# startswith(path, "/llm/"): a model scope only applies under /llm/.
test_llm_scope_only_under_llm if {
    not authz.allow with input as body_input("/api/v1/budgets", "POST", {"x-model-id": "mock-gpt"}, "{}")
        with authz.verified_token as stub_token("llm:model:mock-gpt")
}

# startswith(path, "/skills/"): skill_name only counts under /skills/.
test_http_skill_scope_only_under_skills if {
    not authz.allow with input as body_input("/api/v1/budgets", "POST", {}, "{\"skill_name\":\"summarize\"}")
        with authz.verified_token as stub_token("skill:invoke:summarize")
}

# not has_path_traversal(path) in the discovery rule.
test_discovery_path_traversal_denied if {
    not authz.allow with input as mk_auth_body_input("/mcp/../api/v1/budgets", "POST", "{\"method\":\"tools/list\"}")
        with authz.verified_token as stub_token("")
}

# startswith(path, "/api/v1/runs"): the read scope is limited to runs.
test_runs_read_scope_only_for_runs if {
    not authz.allow with input as mk_input("aiplex:runs:read", "/api/v1/budgets", "GET")
        with authz.verified_token as stub_token("aiplex:runs:read")
}

# method == "POST": an action scope does not admit other methods.
test_runs_action_requires_post if {
    not authz.allow with input as mk_input("aiplex:runs:cancel", "/api/v1/runs/r-1/cancel", "GET")
        with authz.verified_token as stub_token("aiplex:runs:cancel")
}

# startswith(path, "/api/v1/runs/"): a relative "{id}/{action}" path is denied.
test_runs_action_requires_runs_prefix if {
    not authz.allow with input as mk_input("aiplex:runs:cancel", "r-1/cancel", "POST")
        with authz.verified_token as stub_token("aiplex:runs:cancel")
}

# not has_path_traversal(path) in the runs action rule.
test_runs_action_path_traversal_denied if {
    not authz.allow with input as mk_input("aiplex:runs:cancel", "/api/v1/runs/%2e%2e/cancel", "POST")
        with authz.verified_token as stub_token("aiplex:runs:cancel")
}

# count(segments) == 2: the action must be the last path segment.
test_runs_action_extra_segment_denied if {
    not authz.allow with input as mk_input("aiplex:runs:cancel", "/api/v1/runs/r-1/cancel/extra", "POST")
        with authz.verified_token as stub_token("aiplex:runs:cancel")
}

# action in {...}: a scope that happens to match is not an operator action.
test_runs_action_must_be_known if {
    not authz.allow with input as mk_input("aiplex:runs:read", "/api/v1/runs/r-1/read", "POST")
        with authz.verified_token as stub_token("aiplex:runs:read")
}

# startswith(auth, "Bearer "): a bare token without the Bearer scheme is denied
# even when its signature is valid.
test_real_signature_without_bearer_scheme_denied if {
    token := signed(valid_claims)
    not authz.allow with input as {"attributes": {"request": {"http": {
        "headers": {"authorization": token},
        "path": "/api/v1/runs",
        "method": "GET",
    }}}}
        with data.aiplex.jwks as fixture_jwks
        with data.aiplex.issuer as "https://issuer.test"
        with data.aiplex.audience as "aiplex-api"
}

# raw != "": "Bearer " with nothing after it yields no token at all.
test_empty_bearer_token_undefined if {
    not authz.bearer_token with input as {"attributes": {"request": {"http": {"headers": {"authorization": "Bearer "}}}}}
}

# issuer != "": an unset issuer fails closed instead of accepting any issuer
# (decode_verify skips the iss check when the constraint is empty).
test_real_signature_missing_issuer_denied if {
    token := signed(valid_claims)
    not authz.allow with input as bearer_input(token, "/api/v1/runs", "GET")
        with data.aiplex.jwks as fixture_jwks
        with data.aiplex.issuer as ""
        with data.aiplex.audience as "aiplex-api"
}

# result[0] == true: a token that fails verification leaves verified_token
# undefined rather than defined-but-false.
test_unverified_token_is_undefined if {
    other := {"kty": "oct", "kid": "test", "alg": "HS256", "k": "YW5vdGhlci1rZXktdGhhdC1tdXN0LW5vdC12ZXJpZnk"}
    token := io.jwt.encode_sign({"alg": "HS256", "kid": "test", "typ": "JWT"}, valid_claims, other)
    not authz.verified_token with input as bearer_input(token, "/api/v1/runs", "GET")
        with data.aiplex.jwks as fixture_jwks
        with data.aiplex.issuer as "https://issuer.test"
        with data.aiplex.audience as "aiplex-api"
}
