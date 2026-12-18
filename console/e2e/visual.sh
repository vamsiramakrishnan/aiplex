#!/usr/bin/env bash
# Runs the visual project inside the pinned Playwright container, so the
# baselines are rendered with the same Linux Chromium and fonts everywhere.
# The seeded stack must already be running on the host (e2e/run.sh start)
# and console/node_modules installed with npm ci.
#   console/e2e/visual.sh path/to/harness.json [--update-snapshots]
set -euo pipefail
console="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
harness="$(cd "$(dirname "${1:?usage: visual.sh harness.json [playwright args]}")" && pwd)/$(basename "$1")"
shift
# Keep the tag in step with @playwright/test in package.json; the digest pins the image.
image="mcr.microsoft.com/playwright:v1.66.0-noble@sha256:34fd38488e4367bb217f88795119f8f07eb2822ee8684d7f24d3430945319bbe"
pinned="$(node -p "require('$console/node_modules/@playwright/test/package.json').version")"
case "$image" in
  *":v$pinned-"*) ;;
  *) echo "visual.sh: the container ($image) does not match @playwright/test $pinned; update the image tag and digest" >&2; exit 1 ;;
esac
docker run --rm --network host --ipc host \
  -v "$console:$console" -v "$(dirname "$harness"):$(dirname "$harness"):ro" -w "$console" \
  -e AIPLEX_E2E_HARNESS="$harness" -e CI="${CI:-}" -e AIPLEX_E2E_CONSOLE -e AIPLEX_PW_REPORT=e2e/out/pw-report-visual \
  --user "$(id -u):$(id -g)" -e HOME=/tmp \
  "$image" npx playwright test --project visual "$@"
