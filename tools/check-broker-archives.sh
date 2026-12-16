#!/usr/bin/env bash
# Check the same Linux bundles in PR snapshots, full builds and tagged releases.
set -euo pipefail
fail() { printf '%s\n' "$*" >&2; exit 1; }
(( $# >= 2 )) || fail "usage: check-broker-archives.sh DIST ARCH [ARCH ...]"
dist=$1
shift
for arch in "$@"; do
    broker=("$dist"/aiplex-broker_*_linux_"$arch".tar.gz)
    [[ ${#broker[@]} -eq 1 && -s "${broker[0]}" ]] || fail "missing or ambiguous Linux $arch broker bundle"
    members=$(tar -tzf "${broker[0]}") || fail "cannot read broker archive"
    for member in aiplex-broker aiplex-broker-enroll LICENSE examples/process-broker/{aiplex-broker.socket,aiplex-broker@.service,assignment.json,broker.json,verifier.json}; do
        grep -Fxq "$member" <<< "$members" || fail "Linux $arch broker bundle lacks $member"
    done
done
