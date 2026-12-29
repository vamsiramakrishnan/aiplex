#!/usr/bin/env python3
"""Render the parent chart offline and check the shared Gateway contract."""

from pathlib import Path
import subprocess

import yaml


RENDER = Path(__file__).with_name("render-chart.sh")
SHARED = {
    "gateway.enabled": "false",
    "gateway.existing.enabled": "true",
    "gateway.existing.name": "edge",
    "gateway.existing.namespace": "ingress",
    "gateway.existing.hostname": "ai.example.org",
    "gateway.existing.sectionName": "https",
    "gateway.existing.serviceAccount": "edge-gateway",
    "mesh.revision": "",
}
NAMESPACES = {"aiplex-system", "a2aplex", "llmplex", "mcplex", "skillsplex"}


def render(settings, error=None, as_string=None):
    args = ["bash", str(RENDER)]
    for key, value in settings.items():
        args.extend(["--set-string" if key == as_string else "--set", f"{key}={value}"])
    result = subprocess.run(args, capture_output=True, text=True)
    if error:
        assert result.returncode and error in result.stderr, (settings, error, result.stderr)
        return
    assert result.returncode == 0, result.stderr
    return [item for item in yaml.safe_load_all(result.stdout) if item]


def objects(resources, kind):
    return [r for r in resources if r["kind"] == kind]


def main():
    default = render({})
    assert len(objects(default, "Gateway")) == 1
    assert all(ns["metadata"]["labels"]["istio.io/rev"] == "asm-managed-rapid"
               for ns in objects(default, "Namespace"))
    # Helm null deletes new default values, matching a previous release on upgrade.
    legacy = render({"namespaces": "null", "mesh.revision": "null", "gateway.existing": "null"})
    assert objects(legacy, "Namespace") == objects(default, "Namespace")
    assert objects(legacy, "HTTPRoute") == objects(default, "HTTPRoute")
    shared = render(SHARED)
    assert not objects(shared, "Gateway")
    namespaces = objects(shared, "Namespace")
    assert {ns["metadata"]["name"] for ns in namespaces} == NAMESPACES
    for ns in namespaces:
        assert ns["metadata"]["annotations"]["helm.sh/resource-policy"] == "keep"
        labels = ns["metadata"]["labels"]
        assert labels["istio-injection"] == "enabled" and "istio.io/rev" not in labels
    route, = objects(shared, "HTTPRoute")
    assert route["metadata"]["namespace"] == "aiplex-system"
    assert route["spec"] == {
        "parentRefs": [{"name": "edge", "namespace": "ingress", "sectionName": "https"}],
        "hostnames": ["ai.example.org"],
        "rules": [{
            "matches": [{"path": {"type": "PathPrefix", "value": "/ap"}}],
            "backendRefs": [{"name": "aiplex-api", "port": 8080}],
        }],
    }
    peers = objects(shared, "PeerAuthentication")
    assert {p["metadata"]["namespace"] for p in peers} == NAMESPACES
    assert all(p["spec"]["mtls"]["mode"] == "STRICT" for p in peers)
    policies = {p["metadata"]["name"]: p["spec"] for p in objects(shared, "AuthorizationPolicy")
                if p["metadata"]["namespace"] == "aiplex-system"}
    # The egress bridge admits harnesses from other namespaces: any mesh
    # identity by default, or the listed namespaces.
    egress = {"matchLabels": {"app.kubernetes.io/name": "aiplex-egress"}}
    assert policies.pop("allow-egress-clients") == {
        "selector": egress, "action": "ALLOW",
        "rules": [{"from": [{"source": {"principals": ["*"]}}], "to": [{"operation": {"ports": ["8080"]}}]}],
    }
    listed = render({**SHARED, "egress.clientNamespaces": "{harness-a,harness-b}"})
    rule, = [p for p in objects(listed, "AuthorizationPolicy") if p["metadata"]["name"] == "allow-egress-clients"]
    assert rule["spec"]["rules"][0]["from"] == [{"source": {"namespaces": ["harness-a", "harness-b"]}}]
    off = render({**SHARED, "egress.enabled": "false"})
    assert "allow-egress-clients" not in {p["metadata"]["name"] for p in objects(off, "AuthorizationPolicy")}
    for name, action, operation in [
        ("allow-gateway-access-points", "ALLOW", {"paths": ["/ap/*"], "ports": ["8080"]}),
        ("deny-gateway-other-api-paths", "DENY", {"notPaths": ["/ap/*"]}),
    ]:
        assert policies[name] == {
            "selector": {"matchLabels": {"app.kubernetes.io/name": "aiplex-api"}},
            "action": action,
            "rules": [{
                "from": [{"source": {"serviceAccounts": ["ingress/edge-gateway"]}}],
                "to": [{"operation": operation}],
            }],
        }

    small = {**SHARED, "namespaces.systemOnly": "true", "api.rbac.create": "false"}
    for create in ["true", "false"]:
        resources = render({**small, "namespaces.create": create})
        assert not objects(resources, "Role") and not objects(resources, "RoleBinding")
        ns = objects(resources, "Namespace")
        assert [item["metadata"]["name"] for item in ns] == (["aiplex-system"] if create == "true" else [])
        for item in resources:
            if item["kind"] != "Namespace":
                assert item["metadata"]["namespace"] == "aiplex-system"
        peer, = objects(resources, "PeerAuthentication")
        assert peer["spec"]["mtls"]["mode"] == "STRICT"
        rules = objects(resources, "AuthorizationPolicy")
        # systemOnly leaves the bridge outside the namespace-wide policies.
        assert {rule["metadata"]["name"] for rule in rules} == set(policies)
        for policy in [peer, *rules]:
            assert policy["spec"]["selector"] == {"matchLabels": {"app.kubernetes.io/name": "aiplex-api"}}

    render({**small, "api.rbac.create": "true"}, error="api.rbac.create")
    render({"namespaces.systemOnly": "true", "api.rbac.create": "false"}, error="gateway.enabled")
    for key in ["gateway.enabled", "gateway.existing.enabled", "namespaces.create",
                "namespaces.systemOnly", "mesh.enabled", "mesh.strictMtls"]:
        render({**SHARED, key: "false"}, error=key + " must be a boolean", as_string=key)

    managed = render({**SHARED, "namespaces.create": "false"})
    assert not objects(managed, "Namespace")
    assert objects(managed, "PeerAuthentication") == peers
    plain = render({**SHARED, "mesh.enabled": "false", "gateway.existing.serviceAccount": ""})
    assert objects(plain, "HTTPRoute") == [route]
    assert not [r for r in plain if "istio.io" in r["apiVersion"]]
    assert "istio" not in str(objects(plain, "Namespace"))

    for key, value in [
        ("gateway.enabled", "true"),
        ("gateway.envoyGatewayPolicies", "true"),
        ("mesh.enabled", "false"),
        ("mesh.strictMtls", "false"),
        ("gateway.existing.namespace", "aiplex-system"),
        ("gateway.existing.serviceAccount", "*"),
        ("gateway.existing.hostname", "*.example.org"),
        ("gateway.existing.hostname", "10.1.0.1"),
    ] + [(k, "") for k in SHARED if k.startswith("gateway.existing.") and k != "gateway.existing.enabled"]:
        render({**SHARED, key: value}, error=key)
    print("Shared Gateway and Istio chart checks passed.")


if __name__ == "__main__":
    main()
