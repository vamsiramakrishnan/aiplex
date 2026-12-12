#!/usr/bin/env bash
# Exercise the packaged API and its Anvil projection in a disposable kind cluster.
set -euo pipefail
cd "$(dirname "$0")/../.."
name="aiplex-$(python3 -c 'import uuid; print(uuid.uuid4().hex[:16])')"
dir=$(mktemp -d)
export KUBECONFIG="$dir/kubeconfig"
unset HELM_KUBEAPISERVER HELM_KUBECONTEXT HELM_KUBETOKEN KUBERNETES_MASTER
image="aiplex-api:$name"
created=false
cleanup() {
  if [[ -n ${forward_pid:-} ]]; then
    kill "$forward_pid" 2>/dev/null || true
    wait "$forward_pid" 2>/dev/null || true
  fi
  if [[ $created == true ]]; then
    kind delete cluster --name "$name" || true
  fi
  docker image rm "$image" >/dev/null 2>&1 || true
  rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

bash tools/render-chart.sh --package "$dir"
arch=$(go env GOHOSTARCH)
mkdir -p "$dir/build/linux/$arch"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
  -o "$dir/build/linux/$arch/aiplex-api" ./cmd/aiplex-api
docker build --platform "linux/$arch" -f Dockerfile.release-api -t "$image" "$dir/build"
kind create cluster --name "$name" --kubeconfig "$KUBECONFIG" --wait 120s
created=true
[[ $(kubectl config current-context) == "kind-$name" ]]
kind load docker-image --name "$name" "$image"

# A single replica and memory isolate startup from cloud, database and upstream services.
helm install aiplex "$dir"/aiplex-*.tgz --kube-context "kind-$name" \
  --namespace aiplex-system --create-namespace --wait --timeout 2m \
  --set "api.image.repository=aiplex-api,api.image.tag=$name" \
  --set api.storage.backend=memory,api.storage.databaseUrlSecret.name= \
  --set api.availability.enabled=false,api.replicas=1,api.requireAccessPoint=true \
  --set api.bootstrapAdminGroup=operators \
  --set api.env.JWT_ISSUER=https://issuer.example.com,api.env.JWT_AUDIENCE=aiplex-api \
  --set api.env.JWT_JWKS_URL=https://issuer.example.com/keys,api.env.AIPLEX_TENANT_ID=payments \
  --set anvil.enabled=true,anvil.origin=https://anvil.example.com,anvil.audience=anvil-payments

: >"$dir/forward"
kubectl -n aiplex-system port-forward --address 127.0.0.1 service/aiplex-api :8080 >"$dir/forward" 2>&1 &
forward_pid=$!
python3 - "$dir/forward" <<'PY'
import http.client
from pathlib import Path
import re
import sys
import time

log = Path(sys.argv[1])
for _ in range(100):
    match = re.search(r"Forwarding from 127[.]0[.]0[.]1:([0-9]+)", log.read_text())
    if match:
        break
    time.sleep(0.1)
else:
    sys.exit("kubectl port-forward failed: " + log.read_text())

for path, expected in [("/healthz", 200), ("/readyz", 200), ("/ap/payments/mcp", 401)]:
    conn = http.client.HTTPConnection("127.0.0.1", int(match[1]), timeout=5)
    conn.request("GET", path)
    status = conn.getresponse().status
    conn.close()
    if status != expected:
        sys.exit(f"{path} returned {status}, expected {expected}")
    print(f"{path} returned {status}")
PY
