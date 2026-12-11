#!/usr/bin/env bash
set -euo pipefail

MODE="hermetic"
if [[ "${AIPLEX_QUALIFY_LIVE:-0}" == "1" ]]; then
  MODE="live"
fi

for arg in "$@"; do
  case "$arg" in
    --hermetic)
      MODE="hermetic"
      ;;
    --live)
      MODE="live"
      ;;
    -h|--help)
      cat <<'EOF'
Usage: tools/qualify_enterprise_agy.sh [--hermetic | --live]

Modes:
  --hermetic   Run local loopback qualification (4,000-principal <5ms QuotaPlex
               scale proof + TestEnterpriseQualification* end-to-end suite).
               Does not contact real cloud APIs. (Default)
  --live       Run opt-in live control-plane qualification against an existing
               AIPlex deployment. Requires AIPLEX_URL, AIPLEX_ACCESS_POINT,
               and either AIPLEX_TOKEN or AIPLEX_TOKEN_FILE without echoing secrets.
EOF
      exit 0
      ;;
    *)
      echo "Unknown option: $arg" >&2
      exit 2
      ;;
  esac
done

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

if [[ "$MODE" == "hermetic" ]]; then
  echo "==> [1/2] QuotaPlex 4,000-principal <5ms p99 scale proof"
  AIPLEX_STRICT_SCALE_SLA=1 go test -v -count=1 ./pkg/quotaplex -run TestQuotaPlexScale4kConcurrentPrincipalsSub5msP99

  echo "==> [2/2] Enterprise end-to-end qualification suite (hermetic)"
  go test -tags=e2e -v -count=1 ./tests/e2e -run TestEnterpriseQualification

  echo "HERMETIC QUALIFICATION PASSED (local loopback mocks; NOT a live cloud run)"
  exit 0
fi

# Live cloud qualification mode: fail closed with zero credential logging.
missing=()
[[ -n "${AIPLEX_URL:-}" ]] || missing+=("AIPLEX_URL")
[[ -n "${AIPLEX_ACCESS_POINT:-}" ]] || missing+=("AIPLEX_ACCESS_POINT")
if [[ -z "${AIPLEX_TOKEN:-}" && -z "${AIPLEX_TOKEN_FILE:-}" ]]; then
  missing+=("AIPLEX_TOKEN or AIPLEX_TOKEN_FILE")
fi
if (( ${#missing[@]} > 0 )); then
  echo "Live qualification requires unset variables: ${missing[*]}" >&2
  exit 2
fi

TOKEN_HEADER_VAL=""
if [[ -n "${AIPLEX_TOKEN_FILE:-}" ]]; then
  TOKEN_HEADER_VAL="$(tr -d '\r\n' < "$AIPLEX_TOKEN_FILE")"
else
  TOKEN_HEADER_VAL="${AIPLEX_TOKEN}"
fi

AUTH_CURL_CFG="$(mktemp)"
trap 'rm -f "$AUTH_CURL_CFG"' EXIT
chmod 600 "$AUTH_CURL_CFG"
printf 'header = "Authorization: Bearer %s"\n' "$TOKEN_HEADER_VAL" > "$AUTH_CURL_CFG"
unset TOKEN_HEADER_VAL

BASE_URL="${AIPLEX_URL%/}"
echo "==> Probing deployment readiness at ${BASE_URL}/readyz"
curl -fsS "${BASE_URL}/readyz" > /dev/null

echo "==> Checking verified caller budgets on /api/v1/me/budgets"
curl -fsS -K "$AUTH_CURL_CFG" "${BASE_URL}/api/v1/me/budgets" > /dev/null

echo "==> Checking dynamic model discovery on /ap/${AIPLEX_ACCESS_POINT}/v1/models"
curl -fsS -K "$AUTH_CURL_CFG" "${BASE_URL}/ap/${AIPLEX_ACCESS_POINT}/v1/models" > /dev/null

echo "LIVE QUALIFICATION PROBES PASSED (${BASE_URL})"
