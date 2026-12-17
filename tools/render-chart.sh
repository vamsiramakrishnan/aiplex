#!/usr/bin/env bash
# Render the external-identity parent chart offline, or package it with
# portable defaults. The original GKE + Ory chart stays independently usable.
set -euo pipefail
src=$(cd "$(dirname "$0")/../deploy/helm/aiplex" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
chart="$tmp/aiplex"
mkdir "$chart"
cp -R "$src/templates" "$src"/values*.yaml "$src/values.schema.json" "$chart/"
python3 - "$src" "$chart" "${1:-}" <<'PY'
import sys
from pathlib import Path

import yaml

src, chart = map(Path, sys.argv[1:3])
meta = yaml.safe_load((src / 'Chart.yaml').read_text())
deps = meta.pop('dependencies')
if sorted(dep['name'] for dep in deps) != ['hydra', 'kratos']:
    sys.exit("Review new dependencies before packaging the external-identity chart.")
values = yaml.safe_load((src / 'values.yaml').read_text())
for dep in deps:
    values[dep['name']]['enabled'] = False

def merge(base, updates):
    for key, value in updates.items():
        if isinstance(value, dict):
            merge(base[key], value)
        else:
            base[key] = value

if sys.argv[3] == '--package':
    merge(values, yaml.safe_load((src / 'values-portable.yaml').read_text()))
    meta['description'] = 'AIPlex API with external identity and optional Gateway API, Istio and Anvil'
    meta['kubeVersion'] = '>=1.30.0-0'
(chart / 'Chart.yaml').write_text(yaml.safe_dump(meta))
(chart / 'values.yaml').write_text(yaml.safe_dump(values))
PY
cat > "$chart/templates/external-identity.yaml" <<'TPL'
{{- if or .Values.hydra.enabled .Values.kratos.enabled }}
{{- fail "The external identity package excludes Ory. Use the full chart to deploy Hydra or Kratos." }}
{{- end }}
TPL
if [[ ${1:-} = --package ]]; then
  [[ $# = 2 ]] || { echo 'usage: tools/render-chart.sh --package DIR' >&2; exit 2; }
  cp "$src/../portable-validation.tpl" "$chart/templates/portable.yaml"
  helm package "$chart" --destination "$2"
else
  helm template aiplex "$chart" "$@"
fi
