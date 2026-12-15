#!/usr/bin/env python3
"""Check the release package, including the exact values shipped in the guide."""

import json
from pathlib import Path
import subprocess
import tempfile

import yaml

ROOT = Path(__file__).resolve().parents[1]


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
