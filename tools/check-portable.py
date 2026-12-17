#!/usr/bin/env python3
"""Check the release package, including the exact values shipped in the guide."""

import json
from pathlib import Path
import subprocess
import tempfile

import yaml

ROOT = Path(__file__).resolve().parents[1]


def check_session_reconciliation(render, identity):
    image = "registry.example.com/aiplex:tested"

    def check(*, project="example-project", error=None, **settings):
        options = dict(enabled=True, image=image, serviceAccountName="session-operator")
        options.update(settings)
        objects = render("--set", identity, "--set-string", "global.projectId=" + project,
                         "--set-json", "sessionReconciliation=" + json.dumps(options), error=error)
        if error:
            return
        assert sorted(i["kind"] for i in objects) == ["CronJob", "Deployment", "PodDisruptionBudget", "Service", "ServiceAccount"]
        spec, = [i["spec"] for i in objects if i["kind"] == "CronJob"]
        assert spec["concurrencyPolicy"] == "Forbid" and spec["timeZone"] == "Etc/UTC"
        assert spec["schedule"] == settings.get("schedule", "17 2 * * *")
        job = spec["jobTemplate"]["spec"]
        pod = job["template"]["spec"]
        assert job["backoffLimit"] == 0 and pod["restartPolicy"] == "Never"
        assert pod["serviceAccountName"] == "session-operator" and not pod["automountServiceAccountToken"]
        cli, = pod["containers"]
        # No credentials reach the job: the only volume is a scratch emptyDir at /tmp.
        assert [v["name"] for v in pod.get("volumes", []) if set(v) != {"name", "emptyDir"}] == []
        assert [m["mountPath"] for m in cli.get("volumeMounts", [])] in ([], ["/tmp"])
        assert "env" not in cli and "envFrom" not in cli
        assert cli["image"] == image and cli["command"] == ["/aiplex"]
        args = ["identity", "reconcile-sessions", "--project", project, "-o", "json"]
        if settings.get("apply"):
            args.extend(["--apply", "--max-destroy", str(settings["maxDestroy"])])
        assert cli["args"] == args

    check()
    check(apply=True, maxDestroy=1, schedule="30 3 * * *")
    check(apply=True, maxDestroy=10000)
    for project in ("", "my-gcp-project", "--apply"):
        check(project=project, error="global.projectId")
    for name in ("", "default", "aiplex-api"):
        check(serviceAccountName=name, error="sessionReconciliation.serviceAccountName")
    check(image="", error="sessionReconciliation.image")
    check(schedule=" ", error="sessionReconciliation.schedule")
    check(enabled="false", error="sessionReconciliation.enabled")
    check(apply="false", maxDestroy=1, error="sessionReconciliation.apply")
    check(maxDestroy=1, error="sessionReconciliation.maxDestroy")
    check(apply=True, error="sessionReconciliation.maxDestroy")
    for limit in (-1, 0, 1.5, 10001, "1", True):
        check(apply=True, maxDestroy=limit, error="sessionReconciliation.maxDestroy")


def main():
    with tempfile.TemporaryDirectory() as tmp:
        subprocess.run(["bash", ROOT / "tools/render-chart.sh", "--package", tmp], check=True)
        chart, = Path(tmp).glob("*.tgz")
        command = ["helm", "template", "aiplex", chart, "--kube-version", "1.32.0"]
        example = ["-f", ROOT / "deploy/helm/istio-anvil.yaml"]

        def render(*args, error=None):
            result = subprocess.run([*command, *args], text=True, capture_output=True)
            if error:
                assert result.returncode and error in result.stderr, result.stderr
                return
            assert result.returncode == 0, result.stderr
            objects = [item for item in yaml.safe_load_all(result.stdout) if item]
            assert all(o["metadata"]["namespace"] == "aiplex-system" for o in objects)
            return objects

        render(error="JWT_ISSUER")
        identity = "api.env.JWT_ISSUER=https://id.example,api.env.JWT_AUDIENCE=api,api.env.JWT_JWKS_URL=https://id.example/keys"
        plain = render("--set", identity)
        assert sorted(i["kind"] for i in plain) == ["Deployment", "PodDisruptionBudget", "Service", "ServiceAccount"]
        # Delete the new map at merge time to model an older chart's reused values.
        assert render("--set", identity, "--set", "sessionReconciliation=null") == plain
        check_session_reconciliation(render, identity)
        gke = render("--set", identity, "--set", "global.projectId=fleet,api.storage.backend=firestore",
                     "--set", "api.baicProcessVerifier.name=aiplex-baic-v1,api.baicProcessVerifier.key=verifier.json")
        pod = next(i["spec"]["template"]["spec"] for i in gke if i["kind"] == "Deployment")
        env = {item["name"]: item for item in pod["containers"][0]["env"]}
        assert env["AIPLEX_STORAGE_BACKEND"]["value"] == "firestore" and "AIPLEX_DATABASE_URL" not in env
        assert env["AIPLEX_BAIC_PROCESS_VERIFIER_FILE"]["value"] == "/etc/aiplex/baic/verifier.json"
        objs = render(*example)
        kinds = [obj["kind"] for obj in objs]
        assert kinds.count("Deployment") == kinds.count("HTTPRoute") == 1
        assert "HorizontalPodAutoscaler" in kinds and "PeerAuthentication" in kinds
        pod = next(i["spec"]["template"]["spec"] for i in objs if i["kind"] == "Deployment")
        assert pod["automountServiceAccountToken"] is False
        api, = pod["containers"]
        assert api["image"].startswith("ghcr.io/vamsiramakrishnan/aiplex-api:")
        env = {item["name"]: item for item in api["env"]}
        assert env["AIPLEX_DATABASE_URL"]["valueFrom"]["secretKeyRef"] == {"name": "aiplex-postgres", "key": "url"}
        assert env["AIPLEX_REQUIRE_ACCESS_POINT"]["value"] == "true"
        maps = {i["metadata"]["name"]: i["data"] for i in objs if i["kind"] == "ConfigMap"}
        admin, = json.loads(maps["aiplex-bootstrap"]["roles.json"])["role_bindings"]
        assert admin == dict(id="aiplex-bootstrap-admin", group="aiplex-operators",
                             provider="https://login.example.com", pool_id="aiplex-users", role="admin")
        assert "aiplex-anvil" in maps
        for conflict in ("api.env.IDENTITY_WORKFORCE=false", "api.env.AIPLEX_ROLE_BINDINGS_FILE=/path",
                         "api.bootstrapAdminGroup=*", "api.env.AIPLEX_IDENTITY_PROVIDERS_FILE=/path"):
            render(*example, "--set", conflict, error="api.bootstrapAdminGroup")
        render(*example, "--set", "hydra.enabled=true", error="excludes Ory")
        print("Portable package and Istio/Anvil example passed.")


if __name__ == "__main__":
    main()
