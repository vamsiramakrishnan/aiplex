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
    chart = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(result.stdout) if d}
    for (kind, name), doc in chart.items():
        if kind == "Deployment":
            for c in doc["spec"]["template"]["spec"]["containers"]:
                # An upgrade changes only the first of two variables with one name.
                names = [e["name"] for e in c.get("env", [])]
                assert len(names) == len(set(names)), (files, settings, name, "repeated variable", names)
    return chart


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
    check_egress_defaults(chart)


def check_egress_defaults(chart):
    """The egress bridge is on by default (docs/enforced-egress.md)."""
    spec = chart[("Deployment", "aiplex-egress")]["spec"]
    pod = spec["template"]["spec"]
    envoy, bridge = pod["containers"]
    assert envoy["image"].startswith("envoyproxy/envoy@sha256:")
    assert envoy["readinessProbe"]["tcpSocket"]["port"] == "http"
    assert bridge["readinessProbe"]["httpGet"]["path"] == "/readyz"
    assert pod["initContainers"][0]["image"] == bridge["image"]
    assert bridge["image"].endswith("/aiplex-egress-extproc:" + chart[("Deployment", "aiplex-api")]["spec"]["template"]["spec"]["containers"][0]["image"].rsplit(":", 1)[1])
    assert spec["strategy"]["rollingUpdate"]["maxUnavailable"] == 0
    assert ("PodDisruptionBudget", "aiplex-egress-pdb") in chart
    assert chart[("Service", "aiplex-egress")]["spec"]["ports"][0]["port"] == 8080
    off = render(settings={"egress.enabled": "false"})
    assert not [key for key in off if "egress" in key[1]]
    scaled = render(settings={"egress.autoscaling.enabled": "true"})
    assert scaled[("HorizontalPodAutoscaler", "aiplex-egress-hpa")]["spec"]["metrics"][0]["containerResource"]["container"] == "envoy"
    assert "replicas" not in scaled[("Deployment", "aiplex-egress")]["spec"]
    render(settings={"egress.replicas": 0}, error="egress")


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
    assert env(api)["AIPLEX_QUOTA_POLICY_HANDOVER"] == "10m"
    zone, = [t for t in spec["topologySpreadConstraints"] if t["topologyKey"] == "topology.kubernetes.io/zone"]
    assert zone["whenUnsatisfiable"] == "DoNotSchedule" and zone["minDomains"] == 3
    assert zone["matchLabelKeys"] == ["pod-template-hash"]
    host, = [t for t in spec["topologySpreadConstraints"] if t["topologyKey"] == "kubernetes.io/hostname"]
    assert host["whenUnsatisfiable"] == "ScheduleAnyway" and "minDomains" not in host
    assert spec["terminationGracePeriodSeconds"] > 55 + 10
    # The cluster autoscaler does not remove a node with an API pod on it.
    annotations = deployment["template"]["metadata"]["annotations"]
    assert annotations["cluster-autoscaler.kubernetes.io/safe-to-evict"] == "false"
    assert env(api)["GOMEMLIMIT"] == "3686MiB" and api["resources"]["limits"]["memory"] == "4Gi"
    assert env(api)["AIPLEX_DB_MAX_OPEN_CONNS"] == "25"
    opa = chart[("Deployment", "opa-ext-authz")]["spec"]
    # The HPA owns the replica count; one pod per zone at least.
    assert "replicas" not in opa and opa["strategy"]["rollingUpdate"]["maxUnavailable"] == 0
    assert chart[("HorizontalPodAutoscaler", "opa-ext-authz-hpa")]["spec"]["minReplicas"] == 3
    assert ("PodDisruptionBudget", "opa-ext-authz-pdb") in chart
    collector = chart[("Deployment", "otel-collector")]["spec"]
    assert collector["replicas"] >= 2 and ("PodDisruptionBudget", "otel-collector-pdb") in chart
    assert env(api)["AIPLEX_MAX_IN_FLIGHT"] == "512"
    assert env(api)["AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER"] == "5m"
    assert env(api)["AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER"] == "10m"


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
        ({"api.drainTimeout": "2m"}, "must exceed api.drainTimeout"),
        # A duration the chart cannot compare with the grace period.
        ({"api.drainTimeout": "1m30s"}, "api.drainTimeout (1m30s) must be whole seconds or minutes"),
        ({"api.drainTimeout": "1h"}, "api.drainTimeout"),
        ({"api.drainTimeout": "0s"}, "api.drainTimeout"),
        ({"api.env.AIPLEX_DRAIN_TIMEOUT": "90s"}, "set api.drainTimeout, not api.env.AIPLEX_DRAIN_TIMEOUT"),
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


def check_session_reconciliation():
    # A hung --apply run under concurrencyPolicy: Forbid would block every later run.
    assert not any(kind == "CronJob" for kind, _ in render())
    enabled = {"global.projectId": "acme-prod", "sessionReconciliation.enabled": "true",
               "sessionReconciliation.image": "registry.example.com/aiplex:reviewed",
               "sessionReconciliation.serviceAccountName": "session-operator"}

    def cronjob(settings=None, values=None):
        cron = render(settings={**enabled, **(settings or {})}, values=values)[("CronJob", "aiplex-session-reconciliation")]["spec"]
        job = cron["jobTemplate"]["spec"]
        return cron, job, job["template"]["spec"]

    cron, job, pod = cronjob()
    assert cron["concurrencyPolicy"] == "Forbid" and cron["startingDeadlineSeconds"] == 300
    assert job["activeDeadlineSeconds"] == 1800 and job["backoffLimit"] == 0
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}
    c = pod["containers"][0]
    assert c["securityContext"]["readOnlyRootFilesystem"] is True
    assert c["securityContext"]["allowPrivilegeEscalation"] is False
    assert c["securityContext"]["capabilities"]["drop"] == ["ALL"]
    assert c["resources"] == {"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"memory": "256Mi"}}
    tmp, = [m for m in c["volumeMounts"] if m["mountPath"] == "/tmp"]
    assert "emptyDir" in {v["name"]: v for v in pod["volumes"]}[tmp["name"]]
    # Overrides apply; an upgrade with --reuse-values that lacks the new keys keeps the safe defaults.
    cron, job, _ = cronjob({"sessionReconciliation.activeDeadlineSeconds": 3600, "sessionReconciliation.startingDeadlineSeconds": 10})
    assert job["activeDeadlineSeconds"] == 3600 and cron["startingDeadlineSeconds"] == 10
    keys = ("startingDeadlineSeconds", "activeDeadlineSeconds", "resources", "podSecurityContext", "securityContext")
    cron, job, pod = cronjob({f"sessionReconciliation.{key}": "null" for key in keys})
    assert cron["startingDeadlineSeconds"] == 300 and job["activeDeadlineSeconds"] == 1800
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}
    assert pod["containers"][0]["securityContext"]["readOnlyRootFilesystem"] is True
    assert pod["containers"][0]["resources"]["limits"] == {"memory": "256Mi"}
    for settings, error in [
        ({"sessionReconciliation.startingDeadlineSeconds": 5}, "startingDeadlineSeconds must be an integer of at least 10"),
        ({"sessionReconciliation.activeDeadlineSeconds": 0}, "activeDeadlineSeconds must be a positive integer"),
        ({"sessionReconciliation.activeDeadlineSeconds": -60}, "activeDeadlineSeconds must be a positive integer"),
        # The values schema rejects a non-map before the template check runs.
        ({"sessionReconciliation.resources": "lots"}, "sessionReconciliation.resources: Invalid type. Expected: object"),
    ]:
        render(settings={**enabled, **settings}, error=error)
    render(settings=enabled, values={"sessionReconciliation": {"activeDeadlineSeconds": "1800"}}, error="activeDeadlineSeconds")
HA = ("values-prod.yaml", "values-ha.yaml")
SHARED = {"api.storage.backend": "firestore", "global.projectId": "acme-prod"}
AUTHZ = {"authz.enabled": "true", "authz.jwt.issuer": "https://issuer.test", "authz.jwt.audience": "aiplex-api",
         "authz.jwt.jwksUrl": "https://issuer.test/keys", "authz.reportDenials": "false"}
DIGEST = "sha256:" + "ab" * 32


def check_concurrency():
    _, api = container(render(), "aiplex-api")
    settings = {"AIPLEX_MAX_IN_FLIGHT": "512", "AIPLEX_MAX_QUEUED": "256", "AIPLEX_ADMIN_MAX_IN_FLIGHT": "64",
                "AIPLEX_ADMIN_MAX_QUEUED": "64", "AIPLEX_QUEUE_TIMEOUT": "2s"}
    assert {k: env(api)[k] for k in settings} == settings
    # Each pod reports its own identity, so replicas never share a series.
    assert env(api)["OTEL_RESOURCE_ATTRIBUTES"] == "service.instance.id=$(AIPLEX_POD_NAME)"
    _, api = container(render(settings={"api.concurrency.maxInFlight": 64, "api.concurrency.maxQueued": 8,
                                         "api.concurrency.queueTimeout": "500ms"}), "aiplex-api")
    assert (env(api)["AIPLEX_MAX_IN_FLIGHT"], env(api)["AIPLEX_MAX_QUEUED"], env(api)["AIPLEX_QUEUE_TIMEOUT"]) == ("64", "8", "500ms")
    # 0 reserves nothing for operators; Helm reads this number as the float 1.048576e+06.
    _, api = container(render(values={"api": {"concurrency": {"adminMaxInFlight": 0, "maxInFlight": 1048576}}}), "aiplex-api")
    assert (env(api)["AIPLEX_ADMIN_MAX_IN_FLIGHT"], env(api)["AIPLEX_MAX_IN_FLIGHT"]) == ("0", "1048576")
    # The API owns the defaults: what the values do not set, or leave empty, is not passed.
    _, api = container(render(settings={"api.concurrency": "null", "api.storage.pool.maxIdleConns": "null",
                                         "api.storage.pool.connMaxLifetime": ""}), "aiplex-api")
    assert not (set(settings) | {"AIPLEX_DB_MAX_IDLE_CONNS", "AIPLEX_DB_CONN_MAX_LIFETIME"}) & set(env(api))
    assert env(api)["AIPLEX_DB_MAX_OPEN_CONNS"] == "25"
    _, api = container(render(settings={"api.storage.pool.maxIdleConns": 0}), "aiplex-api")
    assert env(api)["AIPLEX_DB_MAX_IDLE_CONNS"] == "0"
    for key, value in [("adminMaxInFlight", -1), ("adminMaxQueued", 0), ("maxInFlight", 0), ("maxInFlight", 1048577), ("maxInFlight", "many"), ("maxQueued", 0),
                       ("maxQueued", -1), ("queueTimeout", "0s"), ("queueTimeout", "61s"), ("queueTimeout", "2m"),
                       ("queueTimeout", "2h"), ("queueTimeout", "soon")]:
        render(values={"api": {"concurrency": {key: value}}}, error="api.concurrency." + key)
    render(settings={"api.env.AIPLEX_MAX_IN_FLIGHT": "10"}, error="api.env.AIPLEX_MAX_IN_FLIGHT")


def check_api_env():
    """An entry of api.env replaces the chart's own, or is refused because the chart checks the value."""
    everything = {"otel": {"enabled": True}, "global": {"projectId": "acme-prod"},
                  "api": {"goMemLimit": "900MiB", "requireAccessPoint": True, "requireRegisteredTenant": True,
                          "storage": {"backend": "postgres", "databaseUrlSecret": {"name": "db"}, "sqlitePath": "/data/a.db"},
                          "iap": {"enabled": True, "required": True, "audience": "/projects/1/a", "accessLevels": ["a"]},
                          "metricsTokenSecret": {"name": "m"}, "authHookTokenSecret": {"name": "h"}},
                  "denialIngest": {"tokenSecret": {"name": "d"}},
                  "usage": {"traceUrlTemplate": "https://trace.test/{trace_id}", "tagKeysAllowed": ["team"], "tagMaxValues": 5,
                            "otlp": {"maxRecordsPerRequest": 5, "maxBodyBytes": 5, "requestsPerSecond": 5, "recordsPerSecond": 5}}}
    own = env(container(render(values=everything), "aiplex-api")[1])
    checked = {name for name in own if name.startswith(("AIPLEX_DB_", "AIPLEX_MAX_IN", "AIPLEX_MAX_Q", "AIPLEX_ADMIN_", "AIPLEX_QUEUE_"))}
    checked |= {"AIPLEX_DRAIN_TIMEOUT", "GOMEMLIMIT", "PORT"}
    assert len(checked) == 12 and checked < set(own)
    for name in sorted(checked):
        render(values={**everything, "api": {**everything["api"], "env": {name: "1"}}}, error=f"api.env.{name}")
    free = {name: f"my {name}" for name in own if name not in checked}
    replaced = env(container(render(values={**everything, "api": {**everything["api"], "env": free}}), "aiplex-api")[1])
    # The pod's name is there only for the resource attributes, which api.env replaces.
    assert {**own, **free} == replaced


def check_numbers():
    """A number of a million or more in a values file reaches the API as an integer."""
    chart = render(values={"api": {"env": {"AIPLEX_MAX_MODEL_BODY_BYTES": 16777216, "CUSTOM_RATIO": 0.5}},
                           "usage": {"tagMaxValues": 1000000, "otlp": {"maxBodyBytes": 16777216}}})
    values = env(container(chart, "aiplex-api")[1])
    assert values["AIPLEX_MAX_MODEL_BODY_BYTES"] == values["AIPLEX_OTLP_MAX_BODY_BYTES"] == "16777216"
    assert (values["AIPLEX_TAG_MAX_VALUES"], values["CUSTOM_RATIO"]) == ("1000000", "0.5")


def commented_example(path, name):
    """The YAML between the BEGIN/END markers of a commented example."""
    lines = (CHART / path).read_text().splitlines()
    start = next(i for i, line in enumerate(lines) if f"BEGIN {name}" in line)
    end = next(i for i, line in enumerate(lines) if f"END {name}" in line)
    return yaml.safe_load("\n".join(line.split("# ", 1)[1] for line in lines[start + 1:end]))


def check_in_flight_autoscaling():
    example = commented_example("values-ha.yaml", "in-flight autoscaling example")
    metric, = example["extraMetrics"]
    assert metric["pods"]["metric"]["name"] == "aiplex_http_requests_in_flight"
    # The example is opt-in: the shipped overlay scales on CPU only.
    plain = render(HA, SHARED)[("HorizontalPodAutoscaler", "aiplex-api-hpa")]["spec"]
    assert [m["type"] for m in plain["metrics"]] == ["ContainerResource"]
    chart = render(HA, SHARED, values={"api": {"autoscaling": example}})
    metrics = chart[("HorizontalPodAutoscaler", "aiplex-api-hpa")]["spec"]["metrics"]
    assert [m["type"] for m in metrics] == ["ContainerResource", "Pods"]
    assert metrics[1] == metric
    target = int(metric["pods"]["target"]["averageValue"])
    _, api = container(chart, "aiplex-api")
    assert target < int(env(api)["AIPLEX_MAX_IN_FLIGHT"]), "scale out before a pod sheds"


def check_component_scaling():
    default = render()
    for name in ("opa-ext-authz", "aiplex-authz", "otel-collector"):
        assert ("HorizontalPodAutoscaler", f"{name}-hpa") not in default
    assert ("PodDisruptionBudget", "otel-collector-pdb") not in default
    assert default[("Deployment", "otel-collector")]["spec"]["replicas"] == 1
    single = render(settings={"opa.replicas": 1})
    assert ("PodDisruptionBudget", "opa-ext-authz-pdb") not in single
    assert "strategy" not in single[("Deployment", "opa-ext-authz")]["spec"]

    for name, prefix, container_name in [("opa-ext-authz", "opa", "opa"), ("aiplex-authz", "authz", "aiplex-authz")]:
        base = {**AUTHZ, f"{prefix}.replicas": 1}
        fixed = render(settings={**base, f"{prefix}.replicas": 3})
        spec = fixed[("Deployment", name)]["spec"]
        assert spec["replicas"] == 3 and spec["strategy"]["rollingUpdate"] == {"maxUnavailable": 0, "maxSurge": 1}
        assert {t["topologyKey"] for t in spec["template"]["spec"]["topologySpreadConstraints"]} == {
            "topology.kubernetes.io/zone", "kubernetes.io/hostname"}
        assert fixed[("PodDisruptionBudget", f"{name}-pdb")]["spec"] == {
            "maxUnavailable": 1, "selector": {"matchLabels": {"app.kubernetes.io/name": name}}}
        scaled = render(settings={**base, f"{prefix}.autoscaling.enabled": "true", f"{prefix}.autoscaling.minReplicas": 2,
                                  f"{prefix}.autoscaling.maxReplicas": 5, f"{prefix}.autoscaling.targetCPUUtilizationPercentage": 65})
        assert "replicas" not in scaled[("Deployment", name)]["spec"]
        assert ("PodDisruptionBudget", f"{name}-pdb") in scaled
        hpa = scaled[("HorizontalPodAutoscaler", f"{name}-hpa")]["spec"]
        assert hpa["scaleTargetRef"] == {"apiVersion": "apps/v1", "kind": "Deployment", "name": name}
        assert (hpa["minReplicas"], hpa["maxReplicas"]) == (2, 5)
        assert hpa["metrics"] == [{"type": "ContainerResource", "containerResource": {
            "name": "cpu", "container": container_name, "target": {"type": "Utilization", "averageUtilization": 65}}}]
        assert hpa["behavior"]["scaleDown"]["stabilizationWindowSeconds"] == 300
        on = {**base, f"{prefix}.autoscaling.enabled": "true"}
        for key, value, error in [
            ("autoscaling.minReplicas", 1, "autoscaling.minReplicas must be an integer of at least 2"),
            ("autoscaling.maxReplicas", 1, "autoscaling.maxReplicas must be an integer at least as large"),
            ("autoscaling.targetCPUUtilizationPercentage", 0, "autoscaling.targetCPUUtilizationPercentage must be a positive integer"),
            ("resources.requests.cpu", "0m", "autoscaling needs a positive CPU request"),
        ]:
            render(settings={**on, f"{prefix}.{key}": value}, error=f"{prefix}.{error}")

    two = render(settings={"otel.replicas": 2})
    collector = two[("Deployment", "otel-collector")]["spec"]
    assert collector["replicas"] == 2 and collector["strategy"]["rollingUpdate"]["maxUnavailable"] == 0
    assert len(collector["template"]["spec"]["topologySpreadConstraints"]) == 2
    assert ("PodDisruptionBudget", "otel-collector-pdb") in two
    render(settings={"otel.replicas": 0}, error="otel.replicas")

    ha = render(HA, {**SHARED, **AUTHZ})
    assert ha[("HorizontalPodAutoscaler", "aiplex-authz-hpa")]["spec"]["minReplicas"] == 3
    assert ("PodDisruptionBudget", "aiplex-authz-pdb") in ha


def check_image_digests():
    default = render()
    images = {name: container(default, name)[1]["image"] for name in
              ("aiplex-api", "aiplex-console", "opa-ext-authz", "otel-collector")}
    # Third-party images ship pinned by digest; the tag is not part of the reference.
    assert images["opa-ext-authz"].startswith("openpolicyagent/opa@sha256:")
    assert images["otel-collector"].startswith("otel/opentelemetry-collector-contrib@sha256:")
    version = yaml.safe_load((CHART / "Chart.yaml").read_text())["appVersion"]
    assert images["aiplex-api"] == f"us-central1-docker.pkg.dev/my-gcp-project/aiplex/aiplex-api:{version}"
    settings = {**AUTHZ}
    for prefix in ("api", "console", "authz", "opa", "otel"):
        settings[f"{prefix}.image.digest"] = DIGEST
        settings[f"{prefix}.image.tag"] = "ignored"
    pinned = render(settings={**settings, "api.image.repository": "registry.test/aiplex-api"})
    for name in ("aiplex-api", "aiplex-console", "aiplex-authz", "opa-ext-authz", "otel-collector"):
        image = container(pinned, name)[1]["image"]
        assert image.endswith("@" + DIGEST) and "ignored" not in image, image
    assert container(pinned, "aiplex-api")[1]["image"] == "registry.test/aiplex-api@" + DIGEST
    tagged = render(settings={"api.image.tag": "1.2.3", "otel.image.digest": "", "otel.image.tag": "0.1.0"})
    assert container(tagged, "aiplex-api")[1]["image"].endswith("/aiplex-api:1.2.3")
    assert container(tagged, "otel-collector")[1]["image"] == "otel/opentelemetry-collector-contrib:0.1.0"
    for prefix in ("api", "console", "authz", "opa", "otel"):
        for bad in ("sha256:abc", "sha512:" + "ab" * 64, "latest", DIGEST.upper().replace("SHA256", "sha256")):
            render(settings={**AUTHZ, f"{prefix}.image.digest": bad}, error=f"{prefix}.image.digest")
    render(settings={"api.image.repository": "registry.test/aiplex-api@" + DIGEST}, error="api.image.repository")
    render(settings={"opa.image.digest": "", "opa.image.tag": ""}, error="opa.image.tag")


def check_schema():
    """values.schema.json rejects unknown keys where the chart owns the section."""
    for settings, key in [
        ({"api.replcas": 3}, "replcas"),
        ({"opaa.enabled": "true"}, "opaa"),
        ({"opa.autoscalling.enabled": "true"}, "autoscalling"),
        ({"api.concurrency.maxInflight": 10}, "maxInflight"),
        ({"otel.image.digets": DIGEST}, "digets"),
        ({"api.storage.pool.maxOpenConnections": 5}, "maxOpenConnections"),
        ({"sessionReconciliation.backofLimit": 1}, "backofLimit"),
        ({"gateway.envoy.client.idleTimout": "1s"}, "idleTimout"),
        ({"egress.identityHeadr": "x"}, "identityHeadr"),
        ({"egress.envoy.maxHeap": 1}, "maxHeap"),
    ]:
        render(settings=settings, error=f"Additional property {key} is not allowed")
    for settings, key in [({"api.replicas": "two"}, "api.replicas"), ({"otel.protocol": "http"}, "otel.protocol"),
                          ({"api.autoscaling.extraMetrics": "cpu"}, "api.autoscaling.extraMetrics")]:
        render(settings=settings, error=key)
    # Subchart sections, global and pass-through maps stay open.
    render(settings={"hydra.anything.nested": "x", "global.imagePullSecrets[0]": "regcred",
                     "api.nodeSelector.pool": "ai", "api.podAnnotations.a": "b", "api.env.CUSTOM": "1"})
    # The session reconciliation keys the CronJob takes.
    render(values={"sessionReconciliation": {
        "startingDeadlineSeconds": 600, "activeDeadlineSeconds": 3600, "backoffLimit": 0,
        "resources": {"requests": {"cpu": "50m"}}, "podSecurityContext": {"runAsNonRoot": True},
        "securityContext": {"readOnlyRootFilesystem": True}}})
    render(values={"sessionReconciliation": {"backoffLimit": "zero"}}, error="sessionReconciliation.backoffLimit")
    # Kubernetes refuses an annotation that is not a string.
    render(values={"api": {"podAnnotations": {"example.com/keep": False}}}, error="Invalid type. Expected: string")
    # Every shipped overlay and example passes the schema.
    for files in [("values-dev.yaml",), ("values-portable.yaml",), HA, ("values-portable.yaml", "../istio-anvil.yaml")]:
        render(files, SHARED if files == HA else None)


def main():
    check_defaults()
    check_overlays()
    check_ha()
    check_envoy_gateway()
    check_guards()
    check_session_reconciliation()
    check_concurrency()
    check_api_env()
    check_numbers()
    check_in_flight_autoscaling()
    check_component_scaling()
    check_image_digests()
    check_schema()
    print("Chart overlay and high-availability checks passed.")


if __name__ == "__main__":
    main()
