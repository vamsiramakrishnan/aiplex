#!/usr/bin/env bash
# Render the chart's overlays and validate every manifest with kubeconform
# -strict: unknown fields, duplicate keys and kinds without a schema all fail.
#
# Needs helm, kubeconform, python3 with PyYAML, curl and network access to
# docker.io and raw.githubusercontent.com. Every schema source is pinned:
#   - Kubernetes kinds: yannh/kubernetes-json-schema at a fixed commit, for
#     the chart's minimum Kubernetes version.
#   - Gateway API and Envoy Gateway kinds: converted from the CRDs in the
#     Envoy Gateway chart the gateway docs target, checked by SHA-256.
#   - Istio and GKE kinds: datreeio/CRDs-catalog at a fixed commit.
set -euo pipefail

K8S_VERSION=1.30.0
K8S_SCHEMAS_COMMIT=8f3a9bddccbbf525cf0ec3580f752659011e1fa8
CRD_CATALOG_COMMIT=c8d113b36f975e6aa942b34a80a2074d242dea08
EG_CHART=oci://docker.io/envoyproxy/gateway-helm
EG_VERSION=v1.4.1
EG_CHART_SHA256=e724f6743c5b63b475cb319b9df88bebea4cf8c768b3107c37897c1f1d28f00e

root=$(cd "$(dirname "$0")/.." && pwd)
chart="$root/deploy/helm/aiplex"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Envoy Gateway and Gateway API schemas from the pinned chart's CRDs.
helm pull "$EG_CHART" --version "$EG_VERSION" --destination "$tmp" >/dev/null
echo "$EG_CHART_SHA256  $tmp/gateway-helm-$EG_VERSION.tgz" | sha256sum --check --quiet
tar -xzf "$tmp/gateway-helm-$EG_VERSION.tgz" -C "$tmp" gateway-helm/crds
mapfile -t crds < <(find "$tmp/gateway-helm/crds" -name '*.yaml' | sort)
python3 "$root/tools/crd-json-schema.py" "$tmp/schemas" "${crds[@]}"

# Overlays: the base chart, each environment, high availability on the
# production overlay, and the optional Envoy Gateway policies on top.
no_ory=(--set hydra.enabled=false --set kratos.enabled=false)
shared=(--set api.storage.backend=firestore --set global.projectId=acme-prod)
cat >"$tmp/envoy-gateway.yaml" <<'YAML'
gateway:
  envoyGatewayPolicies: true
opa:
  jwt:
    issuer: https://issuer.test
    jwks: '{"keys": []}'
YAML
render() {
  local name=$1
  shift
  bash "$root/tools/render-chart.sh" "${no_ory[@]}" "$@" >"$tmp/rendered/$name.yaml"
}
mkdir "$tmp/rendered"
render base
render dev -f "$chart/values-dev.yaml"
render portable -f "$chart/values-portable.yaml"
render prod -f "$chart/values-prod.yaml" "${shared[@]}"
render ha -f "$chart/values-prod.yaml" -f "$chart/values-ha.yaml" "${shared[@]}"
render ha-envoy-gateway -f "$chart/values-prod.yaml" -f "$chart/values-ha.yaml" \
  -f "$tmp/envoy-gateway.yaml" "${shared[@]}"

kubeconform -strict -summary \
  -kubernetes-version "$K8S_VERSION" \
  -schema-location "https://raw.githubusercontent.com/yannh/kubernetes-json-schema/$K8S_SCHEMAS_COMMIT/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json" \
  -schema-location "$tmp/schemas/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json" \
  -schema-location "https://raw.githubusercontent.com/datreeio/CRDs-catalog/$CRD_CATALOG_COMMIT/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json" \
  "$tmp"/rendered/*.yaml
