#!/usr/bin/env bash
# Disposable, single-node qualification. No existing cluster, external issuer
# or cloud load balancer required. The Gateway is reachable only by port-forward.
set -euo pipefail
cd "$(dirname "$0")/../../.."
name="aiplex-mesh-$(python3 -c 'import uuid; print(uuid.uuid4().hex[:12])')"
node=kindest/node:v1.34.0@sha256:7416a61b42b1662ca6ca89f02028ac133a309a2a30ba309614e8ec94d976dc5a
istio=1.31.5
gateway_api=v1.6.0
dir=$(mktemp -d)
export KUBECONFIG="$dir/kubeconfig"
unset HELM_KUBEAPISERVER HELM_KUBECONTEXT HELM_KUBETOKEN KUBERNETES_MASTER
created=false
phase=build
cleanup() {
  local status=$?
  if [[ -n ${forward_pid:-} ]]; then
    kill "$forward_pid" 2>/dev/null || true
    wait "$forward_pid" 2>/dev/null || true
  fi
  if [[ $created == true ]]; then
    if (( status != 0 )); then
      echo "Istio qualification failed during $phase" >&2
      kubectl get pods -A -o wide || true
      kubectl get gateways.gateway.networking.k8s.io,httproutes.gateway.networking.k8s.io -A -o yaml || true
      kubectl get events -A --field-selector type=Warning || true
    fi
    kind delete cluster --name "$name" || true
  fi
  docker image rm "aiplex-api:$name" >/dev/null 2>&1 || true
  rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

bash tools/render-chart.sh --package "$dir"
arch=$(go env GOHOSTARCH)
mkdir -p "$dir/build/linux/$arch"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
  -o "$dir/build/linux/$arch/aiplex-api" ./cmd/aiplex-api
docker build --platform "linux/$arch" -f Dockerfile.release-api -t "aiplex-api:$name" "$dir/build"

phase=cluster
kind create cluster --name "$name" --image "$node" --kubeconfig "$KUBECONFIG" --wait 120s
created=true
[[ $(kubectl config current-context) == "kind-$name" ]]
kind load docker-image --name "$name" "aiplex-api:$name"

phase=istio
curl --fail --silent --show-error --location --retry 3 --max-time 90 \
  "https://github.com/kubernetes-sigs/gateway-api/releases/download/$gateway_api/standard-install.yaml" \
  -o "$dir/gateway-api.yaml"
kubectl apply --server-side -f "$dir/gateway-api.yaml"
kubectl wait --for=condition=Established --timeout=90s \
  crd/gateways.gateway.networking.k8s.io crd/httproutes.gateway.networking.k8s.io
opts=(--repo https://blob.istio.io/istio-release/charts --version "$istio"
      --namespace istio-system --kube-context "kind-$name" --wait --timeout 4m)
helm install istio-base base "${opts[@]}" --create-namespace --set defaultRevision=default
helm install istiod istiod "${opts[@]}"

phase=gateway
kubectl create namespace ingress
kubectl create namespace aiplex-system
kubectl label namespace aiplex-system istio-injection=enabled
openssl req -x509 -nodes -days 1 -newkey rsa:2048 -subj /CN=ai.example.test \
  -addext subjectAltName=DNS:ai.example.test -keyout "$dir/key" -out "$dir/cert" 2>"$dir/cert.log"
kubectl -n ingress create secret tls edge-cert --key="$dir/key" --cert="$dir/cert"
kubectl apply -f tools/qualification/istio/gateway.yaml
kubectl -n ingress wait --for=create deployment/edge-istio --timeout=90s
kubectl -n ingress rollout status deployment/edge-istio --timeout=3m
sa=$(kubectl -n ingress get deployment edge-istio -o jsonpath='{.spec.template.spec.serviceAccountName}')
[[ -n $sa && $sa != default ]]
[[ $(kubectl -n ingress get service edge-istio -o jsonpath='{.spec.type}') == ClusterIP ]]

phase=install
helm install aiplex "$dir"/aiplex-*.tgz --kube-context "kind-$name" \
  --namespace aiplex-system --wait --timeout 3m \
  --set "api.image.repository=aiplex-api,api.image.tag=$name" \
  --set api.storage.backend=memory,api.storage.databaseUrlSecret.name= \
  --set api.availability.enabled=false,api.replicas=1 \
  --set api.env.JWT_ISSUER=https://issuer.example.com,api.env.JWT_AUDIENCE=aiplex-api \
  --set api.env.JWT_JWKS_URL=https://issuer.example.com/keys,api.env.AIPLEX_TENANT_ID=payments \
  --set mesh.enabled=true,mesh.strictMtls=true,egress.enabled=false \
  --set gateway.existing.enabled=true,gateway.existing.name=edge,gateway.existing.namespace=ingress \
  --set gateway.existing.sectionName=https,gateway.existing.hostname=ai.example.test \
  --set "gateway.existing.serviceAccount=$sa"
kubectl -n aiplex-system get pod -l app.kubernetes.io/name=aiplex-api \
  -o jsonpath='{.items[0].spec.containers[*].name} {.items[0].spec.initContainers[*].name}' | grep -w istio-proxy
kubectl -n ingress wait --for=condition=Programmed gateway.gateway.networking.k8s.io/edge --timeout=90s

phase=ingress
kubectl -n ingress port-forward --address 127.0.0.1 service/edge-istio :443 >"$dir/forward" 2>&1 &
forward_pid=$!
for _ in {1..100}; do
  port=$(sed -nE 's/.*127\.0\.0\.1:([0-9]+) ->.*/\1/p' "$dir/forward")
  [[ -n $port ]] && break
  sleep 0.1
done
[[ -n $port ]] || { cat "$dir/forward" >&2; exit 1; }

# Allow time for the Gateway and sidecar to converge on each new route or policy.
expect_status() {
  local path=$1 expected=$2 status deadline=$((SECONDS + 60))
  while (( SECONDS < deadline )); do
    status=$(curl --silent --show-error --max-time 4 --noproxy '*' --cacert "$dir/cert" \
      --connect-to "ai.example.test:443:127.0.0.1:$port" --output /dev/null --write-out '%{http_code}' \
      "https://ai.example.test$path" 2>"$dir/curl.log") || status=unreachable
    if [[ $status == "$expected" ]]; then
      echo "$phase $path returned $status"
      return
    fi
    sleep 1
  done
  cat "$dir/curl.log" >&2
  echo "$path returned $status, expected $expected" >&2
  return 1
}

# AIPlex itself requires user authentication. No management path is routed.
expect_status /ap/payments/mcp 401
expect_status /api/v1/tenants 404

phase=path-policy
# Deliberately add a second route inside this cluster. The sidecar must still
# deny the Gateway access to the administrator path before AIPlex sees it.
kubectl -n aiplex-system get httproute ap-route -o json | python3 -c '
import json, sys
route = json.load(sys.stdin)
spec = route["spec"]
spec["rules"][0]["matches"] = [{"path": {"type": "Exact", "value": "/api/v1/tenants"}}]
json.dump(dict(apiVersion=route["apiVersion"], kind="HTTPRoute",
               metadata={"name":"negative-control", "namespace":"aiplex-system"}, spec=spec), sys.stdout)
' | kubectl create -f -
expect_status /api/v1/tenants 403
expect_status /ap/payments/mcp 401

phase=workload-identity
# Changing just the allowed mTLS identity must exclude the real Gateway.
kubectl -n aiplex-system patch authorizationpolicy.security.istio.io allow-gateway-access-points \
  --type=json -p='[{"op":"replace","path":"/spec/rules/0/from/0/source/serviceAccounts/0","value":"ingress/unrelated"}]'
expect_status /ap/payments/mcp 403
