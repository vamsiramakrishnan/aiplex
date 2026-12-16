#!/usr/bin/env python3
"""Verify API scaling, availability and optional dependencies on rendered resources."""

from pathlib import Path
import subprocess

import yaml


RENDER = Path(__file__).with_name("render-chart.sh")
POSTGRES = {
    "api.storage.backend": "postgres",
    "api.storage.databaseUrlSecret.name": "database",
}
HPA = "HorizontalPodAutoscaler"
PDB = "PodDisruptionBudget"


def render(settings, error=None):
    args = ["bash", str(RENDER)]
    for key, value in settings.items():
        args.extend(["--set", f"{key}={value}"])
    result = subprocess.run(args, capture_output=True, text=True)
    if error:
        assert result.returncode and error in result.stderr, (settings, error, result.stderr)
        return
    assert result.returncode == 0, result.stderr
    return {r["kind"]: r for r in yaml.safe_load_all(result.stdout)
            if r and r["metadata"]["name"] in {"aiplex-api", "aiplex-api-pdb", "aiplex-api-hpa"}}


def environment(chart):
    container, = chart["Deployment"]["spec"]["template"]["spec"]["containers"]
    env = {entry["name"]: entry.get("value") for entry in container["env"]}
    assert len(env) == len(container["env"]), "duplicate API environment variable"
    return env


def check_availability(chart):
    deployment = chart["Deployment"]["spec"]
    selector = {"matchLabels": deployment["template"]["metadata"]["labels"]}
    assert deployment["strategy"]["rollingUpdate"] == {"maxUnavailable": 0, "maxSurge": 1}
    spread = deployment["template"]["spec"]["topologySpreadConstraints"]
    assert {s["topologyKey"] for s in spread} == {"kubernetes.io/hostname", "topology.kubernetes.io/zone"}
    assert all(s["labelSelector"] == selector and s["whenUnsatisfiable"] == "ScheduleAnyway"
               and s["maxSkew"] == 1 for s in spread)
    assert chart[PDB]["apiVersion"] == "policy/v1"
    assert chart[PDB]["spec"] == {"maxUnavailable": 1, "selector": selector}
    assert chart["Service"]["spec"]["ports"][0]["appProtocol"] == "http"


def check_baic_verifier():
    ref = "api.baicProcessVerifier"
    variable = "AIPLEX_BAIC_PROCESS_VERIFIER_FILE"
    pins = {ref + ".name": "aiplex-baic-v1", ref + ".key": "pins.json"}
    gke = {"api.storage.backend": "firestore", "global.projectId": "fleet"}
    assert variable not in environment(render({}))
    for storage in (gke, POSTGRES):
        chart = render({**storage, **pins})
        assert PDB not in chart and HPA not in chart
        assert environment(chart)[variable] == "/etc/aiplex/baic/verifier.json"
        pod = chart["Deployment"]["spec"]["template"]["spec"]
        assert {"name": "aiplex-baic", "configMap": {
            "name": "aiplex-baic-v1", "optional": False,
            "items": [{"key": "pins.json", "path": "verifier.json"}],
        }} in pod["volumes"]
        assert {"name": "aiplex-baic", "mountPath": "/etc/aiplex/baic",
                "readOnly": True} in pod["containers"][0]["volumeMounts"]
    check_availability(render({**gke, **pins, "api.autoscaling.enabled": "true"}))
    render({**gke, ref: "false"}, ref)
    render({**gke, ref + ".name": "pins"}, ref)
    render({**gke, ref + ".key": "pins.json"}, ref)
    for attr, value in [("name", "../bad"), ("key", ""), ("key", "..data"),
                        ("key", "bad/name"), ("optional", "true")]:
        render({**gke, **pins, f"{ref}.{attr}": value}, ref)
    for backend in ("auto", "memory", "sqlite"):
        render({**pins, "api.storage.backend": backend}, "api.storage.backend")
    for key in (variable, "AIPLEX_STORAGE_BACKEND", "GCP_PROJECT"):
        render({**gke, **pins, "api.env." + key: "override"}, key)
    volume = {**gke, **pins, "api.extraVolumes[0].configMap.name": "other"}
    render({**volume, "api.extraVolumes[0].name": "aiplex-baic"}, "reserved for process verification")
    for path in ("/etc/aiplex", "/etc/aiplex/baic", "/etc/aiplex/baic/verifier.json"):
        render({**volume, "api.extraVolumes[0].name": "other", "api.extraVolumeMounts[0].name": "other",
                "api.extraVolumeMounts[0].mountPath": path}, "must not overlap /etc/aiplex/baic")


def main():
    check_baic_verifier()
    default = render({})
    assert HPA not in default and PDB not in default
    assert default["Deployment"]["spec"]["replicas"] == 2
    assert "strategy" not in default["Deployment"]["spec"]
    assert "topologySpreadConstraints" not in default["Deployment"]["spec"]["template"]["spec"]
    assert render({"api.autoscaling": "null", "api.availability": "null", "api.env": "null"}) == default

    fixed = render({"api.availability.enabled": "true", "api.replicas": 3,
                    "api.storage.backend": "firestore", "global.projectId": "fleet"})
    check_availability(fixed)
    assert fixed["Deployment"]["spec"]["replicas"] == 3 and HPA not in fixed

    settings = {**POSTGRES, "api.autoscaling.enabled": "true", "global.projectId": "",
                "otel.enabled": "false", "gateway.enabled": "false"}
    autoscaled = render({**settings, "api.autoscaling.minReplicas": 3, "api.autoscaling.maxReplicas": 6,
                         "api.autoscaling.targetCPUUtilizationPercentage": 65})
    check_availability(autoscaled)
    assert "replicas" not in autoscaled["Deployment"]["spec"]
    assert autoscaled[HPA]["apiVersion"] == "autoscaling/v2"
    spec = autoscaled[HPA]["spec"]
    assert spec["scaleTargetRef"] == {"apiVersion": "apps/v1", "kind": "Deployment", "name": "aiplex-api"}
    assert (spec["minReplicas"], spec["maxReplicas"]) == (3, 6)
    assert spec["metrics"] == [{"type": "ContainerResource", "containerResource": {
        "name": "cpu", "container": "aiplex-api", "target": {"type": "Utilization", "averageUtilization": 65},
    }}]
    assert spec["behavior"]["scaleDown"]["stabilizationWindowSeconds"] == 300
    assert "iam.gke.io/gcp-service-account" not in autoscaled["ServiceAccount"]["metadata"].get("annotations", {})
    env = environment(autoscaled)
    assert "GCP_PROJECT" not in env
    for service in ("HYDRA", "KRATOS"):
        assert env[f"{service}_ADMIN_URL"] == env[f"{service}_PUBLIC_URL"] == ""
    url = "https://sso.example.org"
    external = render({**settings, "api.env.HYDRA_PUBLIC_URL": url})
    assert environment(external)["HYDRA_PUBLIC_URL"] == url

    for backend in ("auto", "sqlite", "memory"):
        render({**settings, "api.storage.backend": backend}, "api.storage.backend")
    for key, value in [
        ("api.storage.databaseUrlSecret.name", ""), ("api.env.AIPLEX_STORAGE_BACKEND", "memory"),
        ("api.autoscaling.minReplicas", 1), ("api.autoscaling.maxReplicas", 1),
        ("api.autoscaling.targetCPUUtilizationPercentage", 0), ("api.resources.requests.cpu", "0m"),
    ]:
        render({**settings, key: value}, key)
    render({**POSTGRES, "api.availability.enabled": "true", "api.replicas": 1}, "api.replicas")
    render({**settings, "api.storage.backend": "firestore"}, "global.projectId")
    print("API availability and scaling chart checks passed.")


if __name__ == "__main__":
    main()
