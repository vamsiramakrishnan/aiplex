#!/usr/bin/env bash
# Start `aiplex dev` in the background for a CI job or a local contract/load
# run, wait until it answers, and write its environment.
#
#   tools/dev-up.sh BIN_DIR WORK_DIR [PORT] [extra aiplex dev flags...]
#
# BIN_DIR holds aiplex and aiplex-api (built with `make build` or go build).
# WORK_DIR receives home/ (an isolated HOME), dev.out, dev.env (the exports of
# `aiplex dev env`, including a local developer token) and dev.pid. Stop it
# with: kill -INT "$(cat WORK_DIR/dev.pid)". Loopback only, like aiplex dev.
set -euo pipefail
BIN="$(cd "$1" && pwd)"
WORK="$2"
PORT="${3:-18080}"
shift $(( $# < 3 ? $# : 3 ))
mkdir -p "$WORK/home"
WORK="$(cd "$WORK" && pwd)"
export HOME="$WORK/home" PATH="$BIN:$PATH"
unset AIPLEX_URL AIPLEX_TOKEN
aiplex dev --port "$PORT" --no-console "$@" >"$WORK/dev.out" 2>&1 &
echo $! >"$WORK/dev.pid"
for _ in $(seq 1 240); do
    if aiplex dev env >"$WORK/dev.env" 2>/dev/null; then
        echo "export HOME='$WORK/home'" >>"$WORK/dev.env"
        echo "aiplex dev is ready on 127.0.0.1:$PORT"
        exit 0
    fi
    if ! kill -0 "$(cat "$WORK/dev.pid")" 2>/dev/null; then
        cat "$WORK/dev.out" >&2
        echo "aiplex dev exited" >&2
        exit 1
    fi
    sleep 0.5
done
cat "$WORK/dev.out" >&2
echo "aiplex dev did not become ready" >&2
exit 1
