#!/usr/bin/env python3
"""Convert CustomResourceDefinitions into JSON schemas kubeconform can load.

usage: tools/crd-json-schema.py OUT_DIR CRD.yaml [CRD.yaml ...]

Writes OUT_DIR/<group>/<kind>_<version>.json for every served version, the
layout of the kubeconform schema location
"OUT_DIR/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json".

The schemas are strict like kubeconform's own: an object that lists its
properties rejects any other field unless the CRD preserves unknown fields.
`format: duration` is dropped because kubeconform checks it as an ISO 8601
duration ("PT1S"), while Kubernetes APIs use Go durations ("1s").
"""

import json
import sys
from pathlib import Path

import yaml

DROPPED_FORMATS = {"duration"}


def convert(schema, branch=False):
    """Return a converted copy of one schema node (never a property map).

    A branch of allOf, anyOf, oneOf or not only adds constraints to the
    object it belongs to, so it must not reject that object's other fields.
    """
    if not isinstance(schema, dict):
        return schema
    out = dict(schema)
    for key in ("properties", "patternProperties"):
        if key in out:
            out[key] = {name: convert(sub) for name, sub in out[key].items()}
    for key in ("allOf", "anyOf", "oneOf"):
        if key in out:
            out[key] = [convert(sub, branch=True) for sub in out[key]]
    if isinstance(out.get("not"), dict):
        out["not"] = convert(out["not"], branch=True)
    for key in ("items", "additionalProperties"):
        if isinstance(out.get(key), dict):
            out[key] = convert(out[key])
    if out.get("format") in DROPPED_FORMATS:
        del out["format"]
    if out.pop("nullable", False) and isinstance(out.get("type"), str):
        out["type"] = [out["type"], "null"]
    if (
        not branch
        and "properties" in out
        and "additionalProperties" not in out
        and not out.get("x-kubernetes-preserve-unknown-fields")
    ):
        out["additionalProperties"] = False
    return out


def main(argv):
    if len(argv) < 3:
        sys.exit(__doc__.strip().splitlines()[2])
    out_dir = Path(argv[1])
    written = 0
    for path in argv[2:]:
        for doc in yaml.safe_load_all(Path(path).read_text()):
            if not doc or doc.get("kind") != "CustomResourceDefinition":
                continue
            spec = doc["spec"]
            group, kind = spec["group"], spec["names"]["kind"].lower()
            for version in spec["versions"]:
                schema = (version.get("schema") or {}).get("openAPIV3Schema")
                if not version.get("served", True) or not schema:
                    continue
                target = out_dir / group / f"{kind}_{version['name']}.json"
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(json.dumps(convert(schema), indent=1, sort_keys=True) + "\n")
                written += 1
    if not written:
        sys.exit("no CustomResourceDefinition schemas found")
    print(f"wrote {written} schemas to {out_dir}")


if __name__ == "__main__":
    main(sys.argv)
