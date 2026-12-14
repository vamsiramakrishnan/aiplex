#!/usr/bin/env bash
# Run against a local stack started with: aiplex dev --quota-tariff
set -euo pipefail
dev_env=$(aiplex dev env)
eval "$dev_env"
prefix="demo-delegation-$$"
work=$(mktemp -d)
budget="$prefix"
aiplex budgets create "$budget" --name "Developer model spend" --unit cost --currency USD \
  --amount 0.002 --window 6h --anchor "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --user developer@localhost
trap 'rm -rf "$work"; aiplex budgets delete "$budget" --yes >/dev/null' EXIT

create_child() {
  aiplex a2a shared create "$1" --access-point local --model mock-gpt --visibility private -o json |
    python3 -c 'import json, sys; print(json.load(sys.stdin)["latest_digest"])'
}
reviewer="$prefix-reviewer"
verifier="$prefix-verifier"
reviewer_digest=$(create_child "$reviewer")
verifier_digest=$(create_child "$verifier")
cat >"$work/parent.yaml" <<EOF
id: $prefix
visibility: private
spec:
  name: Review and verify
  delegation:
    max_cost_usd: "0.002"
    children:
      - agent_id: $reviewer
        digest: $reviewer_digest
      - agent_id: $verifier
        digest: $verifier_digest
EOF
aiplex a2a shared create -f "$work/parent.yaml" --access-point local

post() {
  curl -sS "$AIPLEX_URL/ap/local/$1" -H "Authorization: Bearer $AIPLEX_TOKEN" \
    -H 'Content-Type: application/json' -d "$2" "${@:3}"
}

echo 'Spend USD 0.001 in a direct model call'
post v1/chat/completions '{"model":"mock-gpt","messages":[{"role":"user","content":"Hello"}]}' --fail >/dev/null

echo 'Invoke both children with a USD 0.002 task ceiling'
status=$(post "agents/$prefix/invoke" '{"input":"Review the change."}' -o "$work/receipt.json" -w '%{http_code}')
python3 - "$work/receipt.json" "$status" "$reviewer" "$budget" <<'PY'
import json
import sys

receipt, status, reviewer, budget = sys.argv[1:]
with open(receipt) as f:
    failure = json.load(f)
if status != "429" or failure.get("code") != "QUOTA_BUDGET_EXHAUSTED" or budget not in failure.get("message", ""):
    sys.exit(f"Expected the developer budget to refuse the verifier, got HTTP {status}: {failure}")
details = failure["details"]
children = details["completed_children"]
if len(children) != 1 or children[0]["agent_id"] != reviewer or not children[0]["request_id"]:
    sys.exit(f"Expected only the reviewer to complete: {failure}")
print(f'{failure["code"]}, root {details["root_request_id"]}, completed {children[0]["agent_id"]}')
PY
aiplex budgets status "$budget"
aiplex usage records --budget "$budget" --plane llmplex
