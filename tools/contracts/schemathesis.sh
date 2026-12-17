#!/usr/bin/env bash
# Run Schemathesis against a running AIPlex API (normally `aiplex dev`, see
# tools/dev-up.sh) using the checked-in control-plane OpenAPI document.
#
#   AIPLEX_URL=... AIPLEX_TOKEN=... tools/contracts/schemathesis.sh REPORT_DIR
#
# Checks: no 5xx (not_a_server_error), documented status codes
# (status_code_conformance) and response bodies that match their schema
# (response_schema_conformance). The run is bounded (ST_MAX_EXAMPLES per
# operation, ST_MAX_TIME seconds) and seeded so it repeats. The coverage phase
# is off: it generates tens of thousands of cases and trips the API's rate
# limits. The spec defines no OpenAPI links, so the stateful phase runs on the
# dependencies Schemathesis infers. Known failures are accepted in
# tools/contracts/schemathesis-baseline.json; anything new fails the run.
# Set ST_BASELINE_UPDATE=1 to record the current failures instead.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
REPORT="${1:?report directory}"
: "${AIPLEX_URL:?}" "${AIPLEX_TOKEN:?}"
mkdir -p "$REPORT"
baseline=(--baseline "$ROOT/tools/contracts/schemathesis-baseline.json")
if [[ "${ST_BASELINE_UPDATE:-0}" == "1" ]]; then
    baseline+=(--baseline-update)
fi
cd "$ROOT"
SCHEMATHESIS_HOOKS=tools.contracts.schemathesis_hooks PYTHONPATH="$ROOT" schemathesis run \
    schemas/control-plane/openapi.json \
    --url "$AIPLEX_URL" \
    --header "Authorization: Bearer $AIPLEX_TOKEN" \
    --checks not_a_server_error,status_code_conformance,response_schema_conformance \
    --phases examples,fuzzing,stateful \
    --max-examples "${ST_MAX_EXAMPLES:-10}" \
    --max-time "${ST_MAX_TIME:-900}" \
    --seed "${ST_SEED:-20261217}" --generation-database none \
    --workers "${ST_WORKERS:-2}" \
    --rate-limit "${ST_RATE_LIMIT:-40/s}" \
    --request-timeout 15 \
    --continue-on-failure \
    "${baseline[@]}" \
    --report junit,ndjson --report-dir "$REPORT" \
    --output-sanitize true --no-color
