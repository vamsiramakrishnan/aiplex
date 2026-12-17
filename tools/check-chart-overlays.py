#!/usr/bin/env python3
"""Render every values overlay and check the high-availability path.

`helm lint` without `helm dependency build` skips template rendering, so a
template that calls `fail` still lints clean. This renders each overlay with
tools/render-chart.sh (offline, Ory disabled) and checks the settings
docs/high-availability.md promises.
"""

from pathlib import Path
import subprocess
import tempfile

import yaml

ROOT = Path(__file__).resolve().parent.parent
CHART = ROOT / "deploy/helm/aiplex"
RENDER = ROOT / "tools/render-chart.sh"
NO_ORY = ["--set", "hydra.enabled=false", "--set", "kratos.enabled=false"]


def render(files=(), settings=None, error=None, values=None):
    args = ["bash", str(RENDER)]
    for name in files:
        args += ["-f", str(CHART / name)]
    if values:
        extra = tempfile.NamedTemporaryFile("w", suffix=".yaml", delete=False)
        yaml.safe_dump(values, extra)
        extra.close()
        args += ["-f", extra.name]
    args += NO_ORY
    for key, value in (settings or {}).items():
        args += ["--set", f"{key}={value}"]
    result = subprocess.run(args, capture_output=True, text=True)
    if error:
        assert result.returncode and error in result.stderr, (files, settings, error, result.stderr[-400:])
        return None
    assert result.returncode == 0, (files, settings, result.stderr[-800:])
    return {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(result.stdout) if d}


def container(chart, name):
    spec = chart[("Deployment", name)]["spec"]["template"]["spec"]
    return spec, spec["containers"][0]


def env(c):
    return {e["name"]: e.get("value") for e in c.get("env", [])}


def check_defaults():
    chart = render()
    spec, api = container(chart, "aiplex-api")
    assert api["startupProbe"]["httpGet"]["path"] == "/healthz"
    assert "initialDelaySeconds" not in api["livenessProbe"]
    assert api["readinessProbe"]["timeoutSeconds"] == 2
    assert "GOMEMLIMIT" not in env(api)
    assert "priorityClassName" not in spec
    _, opa = container(chart, "opa-ext-authz")
    assert opa["readinessProbe"]["httpGet"]["path"] == "/health?plugins"
    assert "/data/data.json" in opa["args"]
    assert ("PodDisruptionBudget", "opa-ext-authz-pdb") in chart


def check_overlays():
    for files in [("values-dev.yaml",), ("values-portable.yaml",)]:
        render(files)
    # Three replicas with availability need the store named explicitly.
    render(("values-prod.yaml",), error="shared storage")
    prod = render(("values-prod.yaml",), {"api.storage.backend": "firestore", "global.projectId": "acme-prod"})
    assert ("PodDisruptionBudget", "aiplex-api-pdb") in prod
    assert env(container(prod, "aiplex-api")[1])["GOMEMLIMIT"] == "920MiB"


def check_ha():
    chart = render(("values-prod.yaml", "values-ha.yaml"), {"api.storage.backend": "firestore", "global.projectId": "acme-prod"})
    hpa = chart[("HorizontalPodAutoscaler", "aiplex-api-hpa")]["spec"]
    assert hpa["minReplicas"] == 3
    assert hpa["behavior"]["scaleUp"]["stabilizationWindowSeconds"] == 0
    assert chart[("PodDisruptionBudget", "aiplex-api-pdb")]["spec"]["unhealthyPodEvictionPolicy"] == "AlwaysAllow"
    deployment = chart[("Deployment", "aiplex-api")]["spec"]
    assert deployment["strategy"]["rollingUpdate"] == {"maxUnavailable": 0, "maxSurge": "25%"}
    assert deployment["minReadySeconds"] == 10
    spec, api = container(chart, "aiplex-api")
    zone, = [t for t in spec["topologySpreadConstraints"] if t["topologyKey"] == "topology.kubernetes.io/zone"]
    assert zone["whenUnsatisfiable"] == "DoNotSchedule" and zone["minDomains"] == 3
    assert zone["matchLabelKeys"] == ["pod-template-hash"]
    host, = [t for t in spec["topologySpreadConstraints"] if t["topologyKey"] == "kubernetes.io/hostname"]
    assert host["whenUnsatisfiable"] == "ScheduleAnyway" and "minDomains" not in host
    assert spec["terminationGracePeriodSeconds"] > 55 + 10
    assert env(api)["GOMEMLIMIT"] == "920MiB"
    assert env(api)["AIPLEX_DB_MAX_OPEN_CONNS"] == "25"
    opa = chart[("Deployment", "opa-ext-authz")]["spec"]
    assert opa["replicas"] == 3 and opa["strategy"]["rollingUpdate"]["maxUnavailable"] == 0


def check_envoy_gateway():
    egp = {"gateway": {"envoyGatewayPolicies": True},
           "opa": {"jwt": {"issuer": "https://issuer.test", "jwks": '{"keys": []}'}}}
    chart = render(values=egp)
    client = chart[("ClientTrafficPolicy", "aiplex-client-traffic")]["spec"]
    stripped = set(client["headers"]["earlyRequestHeaders"]["remove"])
    # ext_authz sets these from a verified token; the rate limit keys on x-jwt-sub.
    assert {"x-jwt-sub", "x-aiplex-tenant", "x-aiplex-caller-kind", "x-aiplex-auth-source"} <= stripped
    assert client["path"]["escapedSlashesAction"] == "RejectRequest"
    backend = chart[("BackendTrafficPolicy", "global-rate-limit")]["spec"]
    # Envoy's 15s route default would cut model streams.
    assert backend["timeout"]["http"]["requestTimeout"] == "3600s"
    # Metered POSTs: retry only failures that never reached a backend.
    assert set(backend["retry"]["retryOn"]["triggers"]) == {"connect-failure", "refused-stream"}
    rules = backend["rateLimit"]["global"]["rules"]
    assert [r["limit"]["requests"] for r in rules] == [200, 5000]
    data = chart[("ConfigMap", "opa-data")]["data"]["data.json"]
    assert '"issuer":"https://issuer.test"' in data
    off = render(values=egp, settings={"gateway.envoy.rateLimitRules": "null"})
    render(settings={"opa.jwt.jwks.keys": "x"}, error="must be a string")
    render(values={"opa": {"jwt": {"jwks": "not-json"}}}, error="JWKS JSON document")
    assert "rateLimit" not in off[("BackendTrafficPolicy", "global-rate-limit")]["spec"]


def check_guards():
    two = {"api.replicas": 2}
    # Without a project the collector's Google exporters cannot render.
    noproj = {"global.projectId": "", "otel.enabled": "false"}
    for settings, error in [
        ({**two, "api.storage.backend": "memory"}, "resolves to memory"),
        ({**two, "api.storage.backend": "sqlite", "api.storage.sqlitePath": "/data/a.db"}, "resolves to sqlite"),
        ({**two, **noproj}, "resolves to memory"),
        ({**two, **noproj, "api.env.AIPLEX_STORAGE_BACKEND": "sqlite"}, "resolves to sqlite"),
        ({"api.terminationGracePeriodSeconds": 20}, "must exceed api.drainTimeout"),
        ({"api.goMemLimit": "lots"}, "api.goMemLimit"),
        ({"api.storage.pool.maxOpenConns": 0}, "maxOpenConns >= 1"),
        ({"api.storage.pool.maxIdleConns": 50}, "maxIdleConns <= maxOpenConns"),
        # 12 HA replicas × 25 = 300 > 80% of 300.
        ({"api.autoscaling.enabled": "true", "api.autoscaling.maxReplicas": 12, "api.storage.backend": "firestore",
          "global.projectId": "acme", "api.storage.pool.serverMaxConnections": 300}, "exceeds 80% of serverMaxConnections"),
        ({"api.availability.enabled": "true", "api.storage.backend": "firestore", "global.projectId": "acme-prod",
          "api.availability.zoneSpread": "Maybe"}, "zoneSpread"),
        ({"gateway.envoyGatewayPolicies": "true"}, "opa.jwt.issuer and opa.jwt.jwks"),
    ]:
        render(settings=settings, error=error)
    # "auto" with a project resolves to Firestore, which is shared.
    render(settings={**two})
    render(settings={**two, **noproj, "api.storage.databaseUrlSecret.name": "db"})
    render(settings={**noproj, "api.replicas": 1, "api.storage.backend": "memory"})
    render(settings={"api.autoscaling.enabled": "true", "api.autoscaling.maxReplicas": 12, "api.storage.backend": "firestore",
                     "global.projectId": "acme", "api.storage.pool.serverMaxConnections": 400})


def main():
    check_defaults()
    check_overlays()
    check_ha()
    check_envoy_gateway()
    check_guards()
    print("Chart overlay and high-availability checks passed.")


if __name__ == "__main__":
    main()
