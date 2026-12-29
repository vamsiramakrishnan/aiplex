#!/usr/bin/env bash
# Install the v0.9.0 release, upgrade to the checkout and roll back on the same database.
set -euo pipefail
cd "$(dirname "$0")/../.."
baseline=8bda9049e5dbf530cbaa654378b303397f46d8fb
node=kindest/node:v1.34.0@sha256:7416a61b42b1662ca6ca89f02028ac133a309a2a30ba309614e8ec94d976dc5a
name="aiplex-$(python3 -c 'import uuid; print(uuid.uuid4().hex[:16])')"
dir=$(mktemp -d)
export KUBECONFIG="$dir/kubeconfig"
unset HELM_KUBEAPISERVER HELM_KUBECONTEXT HELM_KUBETOKEN KUBERNETES_MASTER
created=false
phase=build
cleanup() {
  local status=$?
  if [[ $created == true ]]; then
    if (( status != 0 )); then
      echo "AIPlex qualification failed during $phase" >&2
      kubectl -n aiplex-system get deployment,pods,services -o wide || true
      kubectl -n aiplex-system get events --field-selector type=Warning \
        -o custom-columns=OBJECT:.involvedObject.name,REASON:.reason,COUNT:.count || true
    fi
    kind delete cluster --name "$name" || true
  fi
  docker image rm "aiplex-api:$name" "aiplex-api:$name-old" >/dev/null 2>&1 || true
  rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

# A shallow checkout may not contain the exact release commit. Never follow a moving tag.
git cat-file -e "$baseline^{commit}" 2>/dev/null || git fetch --no-write-fetch-head --no-tags --depth=1 origin "$baseline"
mkdir "$dir/previous"
git archive "$baseline" | tar -x -C "$dir/previous"
arch=$(go env GOHOSTARCH)
mkdir -p "$dir/build/linux/$arch"
build_api() (
  cd "$1"
  bash tools/render-chart.sh --package "$2"
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -buildvcs=false \
    -o "$dir/build/linux/$arch/aiplex-api" ./cmd/aiplex-api
  docker build --platform "linux/$arch" -f Dockerfile.release-api --label "io.aiplex.test=$3" -t "aiplex-api:$3" "$dir/build"
)
build_api "$dir/previous" "$dir/previous" "$name-old"
build_api "$PWD" "$dir" "$name"
previous="$dir/previous/aiplex-0.9.0.tgz"
current=("$dir"/aiplex-*.tgz)
[[ -f $previous && ${#current[@]} == 1 && -f ${current[0]} ]]

phase=cluster
kind create cluster --name "$name" --image "$node" --kubeconfig "$KUBECONFIG" --wait 120s
created=true
[[ $(kubectl config current-context) == "kind-$name" ]]
export AIPLEX_KIND_CONTEXT="kind-$name"
kind load docker-image --name "$name" "aiplex-api:$name-old" "aiplex-api:$name"
kubectl create namespace aiplex-system
phase=postgres
python3 tools/qualification/kind-check.py postgres

# Keep the portable chart's two replicas, PostgreSQL, disruption budget and access-point enforcement.
options=(--namespace aiplex-system --kube-context "kind-$name" --wait --timeout 3m)
values=(
  --set api.image.repository=aiplex-api
  --set api.env.JWT_ISSUER=https://issuer.example.com,api.env.JWT_AUDIENCE=aiplex-api
  --set api.env.JWT_JWKS_URL=https://issuer.example.com/keys,api.env.AIPLEX_TENANT_ID=payments
  --set anvil.enabled=true,anvil.origin=https://anvil.example.com,anvil.audience=anvil-payments
)
check_api() {
  kubectl -n aiplex-system rollout status deployment/aiplex-api --timeout=2m
  python3 tools/qualification/kind-check.py verify "$1" "$(basename "$2" .tgz)" "aiplex-api:$3" "$4" "$dir/revision"
}
phase=install
helm install aiplex "$previous" "${options[@]}" "${values[@]}" --set "api.image.tag=$name-old,api.bootstrapAdminGroup=operators"
check_api 1 "$previous" "$name-old" operators
phase=upgrade
# The egress bridge (on by default since 2.3.1) needs release images this run
# does not build; the API path is what this check covers.
helm upgrade aiplex "${current[0]}" "${options[@]}" "${values[@]}" --reset-values \
  --set "api.image.tag=$name,api.bootstrapAdminGroup=platform" --set egress.enabled=false
check_api 2 "${current[0]}" "$name" platform
phase=rollback
helm rollback aiplex 1 "${options[@]}"
check_api 3 "$previous" "$name-old" operators
