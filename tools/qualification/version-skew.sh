#!/usr/bin/env bash
# Keep fixtures and assertions at HEAD while changing the real API and CLI.
set -euo pipefail
cd "$(dirname "$0")/../.."
if (( $# == 0 )); then
    for release in v2.2.0 v1.6.0 v1.5.0; do
        bash tools/qualification/version-skew.sh "$release"
    done
    exit 0
fi
case $1 in
    v2.2.0) baseline=c0d75d2b25007aea42df79472b9d9f07c92558e7 ;;
    v1.6.0) baseline=bd74d1d587b2e1e94cd29d5454a4f11b3e9d34e5 ;;
    v1.5.0) baseline=2865e7e0892e9d378a42bb5de3b24282cb3415c6 ;;
    v0.9.0) baseline=8bda9049e5dbf530cbaa654378b303397f46d8fb ;;
    *) echo 'usage: version-skew.sh [v2.2.0|v1.6.0|v1.5.0|v0.9.0]' >&2; exit 2 ;;
esac
previous=$(mktemp -d)
trap 'rm -rf "$previous"' EXIT
git --no-lazy-fetch archive "$baseline" | tar -x -C "$previous"

# Resolve only the dependencies used here with the caller's Go proxy settings.
# Both test runs then build offline, including subprocesses spawned by TestMain.
go list -mod=readonly -deps -test -tags=e2e,versionskew ./tests/e2e >/dev/null
for source in . "$previous"; do
    (cd "$source" && go list -buildvcs=false -mod=readonly -deps ./cmd/aiplex-{api,cli} >/dev/null)
done

# Reject skipped, missing and duplicate tests using the enterprise runner.
python3 - "$previous" "$1" <<'PY'
import os
from pathlib import Path
import subprocess
import sys

from tools.qualification.enterprise import go_suite, local_env

previous = Path(sys.argv[1]).resolve()
version = sys.argv[2]
env = local_env()
env["GOFLAGS"] = "-buildvcs=false"  # git archive has no .git directory
suite = (
    "TestWhoAndConnect",
    "TestSharedRequestBudgetAcrossModelToolAndAgent",
    "TestRoutingQuotaDenialIsFinalByDefault",
    "TestAnvilThroughAccessPoint",
)
if version != "v0.9.0":
    suite += (
        "TestConnectWriteCodex",
        "TestResilienceProviderRecovery",
        "TestEnterpriseQualificationGroupIsolationAndRestart",
        "TestPersistentRestartPreservesSeededResourceEdits",
    )


def run(tests, **overrides):
    go_suite("./tests/e2e", "^(" + "|".join(tests) + ")$", tests,
             {**env, **overrides}, "-tags=e2e,versionskew")


print(f"{version} CLI against the current API", flush=True)
run(suite, E2E_CLI_SOURCE=str(previous))
print(f"Current CLI against the {version} API", flush=True)
if version == "v0.9.0":
    run(suite, E2E_API_SOURCE=str(previous))
    sys.exit(0)

# The persistent journey switches between two unified binaries on one listener.
binary = previous / "aiplex"
subprocess.run(["go", "build", "-mod=readonly", "-o", str(binary), "./cmd/aiplex-cli"],
               cwd=previous, env=env, check=True)
run((*suite, "TestVersionSkewPersistentUpgrade"), E2E_API_SOURCE=str(previous),
    E2E_PREVIOUS_BINARY=str(binary))

# Replicas of the release before this one may share a database with current ones.
if version == "v2.2.0":
    print("Rolling upgrade from v2.2.0 on one PostgreSQL database", flush=True)
    if dsn := os.environ.get("AIPLEX_TEST_POSTGRES_DSN"):
        run(("TestVersionSkewSharedDatabase", "TestVersionSkewConversations"), E2E_PREVIOUS_BINARY=str(binary),
            AIPLEX_TEST_POSTGRES_DSN=dsn)
    else:
        print("not run: AIPLEX_TEST_POSTGRES_DSN is not set", flush=True)
PY
