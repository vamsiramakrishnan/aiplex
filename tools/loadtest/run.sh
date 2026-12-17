#!/usr/bin/env bash
# Run the load and fault-injection checks of .github/workflows/load.yml
# locally or in CI:
#
#   tools/loadtest/run.sh BIN_DIR OUT_DIR
#
# BIN_DIR holds aiplex, aiplex-api and loadtest (go build -o BIN_DIR/loadtest
# ./tools/loadtest). vegeta and toxiproxy's server must be on PATH, or named
# by VEGETA and TOXIPROXY. Everything listens on loopback:
#
#   loadtest upstream (OpenAI and MCP fakes)  127.0.0.1:$UPSTREAM_PORT
#   toxiproxy API                             127.0.0.1:$TOXI_PORT
#   toxiproxy proxy -> upstream               127.0.0.1:$PROXY_PORT
#   aiplex dev                                127.0.0.1:$DEV_PORT
#
# The API reaches the upstream only through the proxy, so toxics act on the
# wire between them. OUT_DIR receives the vegeta results and reports, the
# Markdown summaries (load.md, faults.md) and the process logs, and nothing
# that holds the developer token: aiplex dev's home and the vegeta targets
# live in a temporary directory that is removed on exit. The exit status is
# non-zero when a threshold or a fault check fails.
set -euo pipefail
BIN="$(cd "$1" && pwd)"
mkdir -p "$2"
OUT="$(cd "$2" && pwd)"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
THRESHOLDS="${THRESHOLDS:-$ROOT/tools/loadtest/thresholds.json}"
VEGETA="${VEGETA:-vegeta}"
TOXIPROXY="${TOXIPROXY:-toxiproxy-server}"
UPSTREAM_PORT="${UPSTREAM_PORT:-19090}"
TOXI_PORT="${TOXI_PORT:-8474}"
PROXY_PORT="${PROXY_PORT:-18474}"
DEV_PORT="${DEV_PORT:-18080}"
ORIGIN="http://127.0.0.1:$PROXY_PORT"
WORK="$(mktemp -d)"

pids=()
cleanup() {
    if [[ -f "$WORK/dev/dev.pid" ]]; then
        kill -INT "$(cat "$WORK/dev/dev.pid")" 2>/dev/null || true
        for _ in $(seq 1 50); do kill -0 "$(cat "$WORK/dev/dev.pid")" 2>/dev/null || break; sleep 0.2; done
    fi
    for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done
    cp "$WORK/dev/dev.out" "$OUT/aiplex-dev.log" 2>/dev/null || true
    rm -rf "$WORK"
}
trap cleanup EXIT

wait_for() {
    for _ in $(seq 1 100); do
        if curl -sS -o /dev/null "$1" 2>/dev/null; then return 0; fi
        sleep 0.2
    done
    echo "$1 did not answer" >&2
    return 1
}

"$BIN/loadtest" upstream -listen "127.0.0.1:$UPSTREAM_PORT" >"$OUT/upstream.log" 2>&1 &
pids+=($!)
"$TOXIPROXY" -host 127.0.0.1 -port "$TOXI_PORT" >"$OUT/toxiproxy.log" 2>&1 &
pids+=($!)
wait_for "http://127.0.0.1:$UPSTREAM_PORT/"
wait_for "http://127.0.0.1:$TOXI_PORT/version"
for pid in "${pids[@]}"; do
    if ! kill -0 "$pid" 2>/dev/null; then
        cat "$OUT/upstream.log" "$OUT/toxiproxy.log" >&2
        echo "the fake upstream or toxiproxy exited" >&2
        exit 1
    fi
done
curl -fsS -X POST "http://127.0.0.1:$TOXI_PORT/proxies" \
    -d "{\"name\":\"upstream\",\"listen\":\"127.0.0.1:$PROXY_PORT\",\"upstream\":\"127.0.0.1:$UPSTREAM_PORT\"}" >/dev/null

# The in-process caller rate limit is off (allowed in development mode only):
# the run measures the gateway path, not the limiter.
AIPLEX_CALLER_RATE_LIMIT_RPM=0 "$ROOT/tools/dev-up.sh" "$BIN" "$WORK/dev" "$DEV_PORT" --allow-origin "$ORIGIN"
# shellcheck disable=SC1091
source "$WORK/dev/dev.env"
"$BIN/loadtest" seed -origin "$ORIGIN"
"$BIN/loadtest" targets -dir "$WORK"

status=0
reports=()
for name in model tool; do
    rate=$(python3 -c "import json,sys; print(json.load(open(sys.argv[1]))['attacks'][sys.argv[2]]['rate_per_second'])" "$THRESHOLDS" "$name")
    duration=$(python3 -c "import json,sys; print(json.load(open(sys.argv[1]))['attacks'][sys.argv[2]]['duration'])" "$THRESHOLDS" "$name")
    echo "attack $name: $rate/s for $duration (open loop)"
    "$VEGETA" attack -format=json -targets="$WORK/$name.json" -rate="$rate/s" -duration="$duration" \
        -timeout=30s -max-workers=1000 >"$OUT/$name.bin"
    "$VEGETA" report -type=json "$OUT/$name.bin" >"$OUT/$name.report.json"
    "$VEGETA" report -type=text "$OUT/$name.bin" >"$OUT/$name.report.txt"
    "$VEGETA" report -type='hist[0,5ms,10ms,25ms,50ms,100ms,250ms,500ms,1s]' "$OUT/$name.bin" >"$OUT/$name.hist.txt"
    reports+=("$name=$OUT/$name.report.json")
done
"$BIN/loadtest" check -thresholds "$THRESHOLDS" "${reports[@]}" | tee "$OUT/load.md" || status=1
"$BIN/loadtest" faults -thresholds "$THRESHOLDS" -toxiproxy "http://127.0.0.1:$TOXI_PORT" -proxy upstream | tee "$OUT/faults.md" || status=1
exit "$status"
