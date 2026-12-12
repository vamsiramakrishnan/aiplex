#!/usr/bin/env python3
"""Validate the Anvil add-on from the API container's view of the chart."""

import hashlib
import json
from pathlib import Path
import subprocess

import yaml


RENDER = Path(__file__).with_name("render-chart.sh")
MOUNT = "/var/run/secrets/aiplex/anvil"
BASE = {
    "api.automountServiceAccountToken": "false",
    "api.env.AIPLEX_TENANT_ID": "payments",
    "api.requireAccessPoint": "true",
    "anvil.enabled": "true",
    "anvil.origin": "https://anvil.example.org:8443",
    "anvil.audience": "anvil-payments",
}


def render(settings, error=None):
    args = ["bash", str(RENDER)]
    for key, value in settings.items():
        args.extend(["--set", f"{key}={value}"])
    result = subprocess.run(args, capture_output=True, text=True)
    if error:
        assert result.returncode and error in result.stderr, (settings, error, result.stderr)
        return
    assert result.returncode == 0, result.stderr
    docs = [d for d in yaml.safe_load_all(result.stdout) if d]
    api, = [d for d in docs if d["kind"] == "Deployment" and d["metadata"]["name"] == "aiplex-api"]
    configs = [d for d in docs if d["metadata"]["name"] == "aiplex-anvil"]
    return api["spec"]["template"], configs


def main():
    default, configs = render({})
    assert default["spec"]["automountServiceAccountToken"] is True
    assert not configs and "aiplex-anvil" not in str(default)
    assert render({"anvil": "null", "api.automountServiceAccountToken": "null"}) == (default, configs)

    pod, (config,) = render(BASE)
    assert render({**BASE, "anvil.privateCIDRs": "null"}) == (pod, [config])
    assert config["kind"] == "ConfigMap" and config["metadata"]["namespace"] == "aiplex-system"
    raw = config["data"]["connections.json"]
    checksum = pod["metadata"]["annotations"]["checksum/anvil"]
    assert hashlib.sha256(raw.encode()).hexdigest() == checksum
    origins = [BASE["anvil.origin"]]
    assert json.loads(raw) == {
        "network": {"allowed_origins": origins},
        "identities": [{"type": "projected-token", "id": "anvil", "tenant_id": "payments",
                        "audience": "anvil-payments", "allowed_origins": origins,
                        "subject_token_file": f"{MOUNT}/token"}],
    }
    spec = pod["spec"]
    assert spec["serviceAccountName"] == "aiplex-api" and spec["automountServiceAccountToken"] is False
    assert spec["securityContext"]["fsGroup"] == spec["securityContext"]["runAsGroup"]
    api, = spec["containers"]
    env = {e["name"]: e.get("value") for e in api["env"]}
    assert len(env) == len(api["env"])
    assert env["AIPLEX_CONNECTIONS_FILE"] == f"{MOUNT}/connections.json"
    assert env["AIPLEX_REQUIRE_ACCESS_POINT"] == "true"
    mount, = [v for v in api["volumeMounts"] if v["mountPath"] == MOUNT]
    assert mount == {"name": "aiplex-anvil", "mountPath": MOUNT, "readOnly": True}
    volume, = [v for v in spec["volumes"] if v["name"] == mount["name"]]
    assert volume["projected"] == {
        "defaultMode": 0o440,
        "sources": [
            {"configMap": {"name": "aiplex-anvil",
                           "items": [{"key": "connections.json", "path": "connections.json"}]}},
            {"serviceAccountToken": {"path": "token", "expirationSeconds": 600, "audience": "anvil-payments"}},
        ],
    }

    cidrs = ["10.12.0.10/32", "172.16.0.0/12", "192.168.0.0/16", "fd00::1/128"]
    private, (config,) = render({**BASE, **{f"anvil.privateCIDRs[{i}]": c for i, c in enumerate(cidrs)}})
    assert private["metadata"]["annotations"]["checksum/anvil"] != checksum
    assert json.loads(config["data"]["connections.json"])["network"]["allow_private_cidrs"] == cidrs

    for key, value in [
        ("api.requireAccessPoint", "false"), ("api.env.AIPLEX_TENANT_ID", ""),
        ("api.env.AIPLEX_TENANT_ID", "__platform__"), ("api.env.AIPLEX_CONNECTIONS_FILE", "/other"),
        ("api.env.AIPLEX_REQUIRE_ACCESS_POINT", "false"), ("api.automountServiceAccountToken", "nope"),
        ("anvil.audience", ""), ("anvil.audience", "kubernetes"), ("anvil.audience", "https://kubernetes.default.svc"),
        ("anvil.origin", ""), ("anvil.origin", "http://anvil.example.org"), ("anvil.origin", "https://10.0.0.1"),
        ("anvil.origin", "https://*.example.org"), ("anvil.origin", "https://user@anvil.example.org"),
        ("anvil.origin", "https://anvil.example.org/mcp"), ("anvil.origin", "https://anvil.example.org:65536"),
        ("anvil.origin", "https://kubernetes.default.svc.cluster.local"), ("anvil.privateCIDRs", "10.0.0.1/32"),
    ]:
        render({**BASE, key: value}, key)
    render({**BASE, "api.env.JWT_AUDIENCE": BASE["anvil.audience"]}, "anvil.audience")
    for cidr in ("0.0.0.0/0", "10.0.0.0/7", "169.254.169.254/32", "fd00:2/64", "fd00::/6"):
        render({**BASE, "anvil.privateCIDRs[0]": cidr}, "anvil.privateCIDRs")
    extra = {**BASE, "api.extraVolumes[0].name": "other", "api.extraVolumes[0].configMap.name": "settings"}
    render({**extra, "api.extraVolumes[0].name": "aiplex-anvil"}, "api.extraVolumes")
    for path in (MOUNT, f"{MOUNT}/token", "/var/run/secrets", "/run/secrets/aiplex"):
        render({**extra, "api.extraVolumeMounts[0].name": "other",
                "api.extraVolumeMounts[0].mountPath": path}, "api.extraVolumeMounts")
    print("Anvil connections and projected token chart checks passed.")


if __name__ == "__main__":
    main()
