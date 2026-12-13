"""Local PostgreSQL fixture and release checks for kind-api.sh only."""

import http.client
import json
import os
from pathlib import Path
import re
import secrets
import select
import subprocess
import sys

CONTEXT = os.environ.get("AIPLEX_KIND_CONTEXT", "")
NS = "aiplex-system"
KUBE = ["kubectl", "--context", CONTEXT, "-n", NS]


def postgres():
    # Pod admission needs the default account even with token automount disabled.
    # The controller creates it asynchronously after the namespace appears.
    subprocess.run([*KUBE, "wait", "--for=create", "serviceaccount/default", "--timeout=60s"], check=True)
    # Generate credentials for this disposable database only. Keep them off argv and logs.
    password = secrets.token_hex(24)
    secret = {"apiVersion": "v1", "kind": "Secret", "metadata": {"name": "aiplex-postgres"},
              "stringData": {"password": password, "url": f"postgres://postgres:{password}@postgres:5432/postgres?sslmode=disable"}}
    pod = {
        "apiVersion": "v1", "kind": "Pod", "metadata": {"name": "postgres", "labels": {"app": "postgres"}},
        "spec": {
            "automountServiceAccountToken": False,
            "containers": [{
                "name": "postgres", "image": "postgres:17",
                "env": [{"name": "POSTGRES_PASSWORD", "valueFrom": {
                    "secretKeyRef": {"name": "aiplex-postgres", "key": "password"}}}],
                # The entrypoint uses a temporary Unix-only server during init.
                "readinessProbe": {"exec": {"command": ["pg_isready", "-h", "127.0.0.1", "-U", "postgres"]},
                                   "periodSeconds": 2},
            }],
        },
    }
    for resource in (secret, pod):
        subprocess.run([*KUBE, "create", "-f", "-"], input=json.dumps(resource), text=True, check=True)
    subprocess.run([*KUBE, "expose", "pod", "postgres", "--port=5432"], check=True)
    subprocess.run([*KUBE, "wait", "--for=condition=Ready", "pod/postgres", "--timeout=120s"], check=True)


def probe(pod):
    args = [*KUBE, "port-forward", "--address", "127.0.0.1", "pod/" + pod, ":8080"]
    with subprocess.Popen(args, stdout=subprocess.PIPE, text=True) as forward:
        try:
            if not select.select([forward.stdout], [], [], 20)[0]:
                sys.exit(f"{pod} timed out starting port-forward")
            line = forward.stdout.readline()
            match = re.search(r"Forwarding from 127[.]0[.]0[.]1:([0-9]+)", line)
            if not match:
                sys.exit(f"{pod} port-forward failed: {line}")
            for path, expected in [("/healthz", 200), ("/readyz", 200), ("/ap/payments/mcp", 401)]:
                conn = http.client.HTTPConnection("127.0.0.1", int(match[1]), timeout=5)
                conn.request("GET", path)
                status = conn.getresponse().status
                conn.close()
                if status != expected:
                    sys.exit(f"{pod} {path} returned {status}, expected {expected}")
                print(f"{pod} {path} returned {status}")
        finally:
            forward.terminate()


def verify(revision, chart, image, group, state_file):
    release, = json.loads(subprocess.check_output([
        "helm", "list", "--kube-context", CONTEXT, "-n", NS, "--filter", "^aiplex$", "-o", "json"]))
    if (str(release["revision"]), release["chart"], release["status"]) != (revision, chart, "deployed"):
        sys.exit(f"Expected {chart} at revision {revision}, got {release}")
    items = json.loads(subprocess.check_output(
        [*KUBE, "get", "pods", "-l", "app.kubernetes.io/name=aiplex-api", "-o", "json"]))["items"]
    pods = [p for p in items if not p["metadata"].get("deletionTimestamp")]
    if len(pods) != 2:
        sys.exit(f"Expected two API replicas, found {len(pods)}")
    for pod in pods:
        api, = [c for c in pod["spec"]["containers"] if c["name"] == "aiplex-api"]
        env = {e["name"]: e.get("value") for e in api["env"]}
        if api["image"] != image or env.get("AIPLEX_REQUIRE_ACCESS_POINT") != "true":
            sys.exit(f"Incorrect image or access-point enforcement on {pod['metadata']['name']}")
        projection, = [v["projected"] for v in pod["spec"]["volumes"] if v["name"] == "aiplex-anvil"]
        if not any(s.get("serviceAccountToken", {}).get("audience") == "anvil-payments" for s in projection["sources"]):
            sys.exit(f"Missing Anvil token audience on {pod['metadata']['name']}")
        probe(pod["metadata"]["name"])

    # Each server startup writes this binding. Rollback must restore its previous
    # group while advancing the existing revision, without resetting the database.
    sql = "SELECT payload_json FROM legacy_entities WHERE kind='role_binding' AND id='aiplex-bootstrap-admin'"
    row = json.loads(subprocess.check_output(
        [*KUBE, "exec", "postgres", "--", "psql", "-XAt", "-U", "postgres", "-c", sql]))
    path = Path(state_file)
    previous = 0 if revision == "1" else int(path.read_text())
    if row["group"] != group or row["role"] != "admin" or row["revision"] <= previous:
        sys.exit(f"Expected {group} binding newer than {previous}, got {row['group']} at {row['revision']}")
    path.write_text(str(row["revision"]))
    print(f"{chart} release {revision}, persisted {group} binding revision {row['revision']}")


if __name__ == "__main__":
    if not re.fullmatch("kind-aiplex-[0-9a-f]{16}", CONTEXT) or not os.environ.get("KUBECONFIG"):
        sys.exit("Run tools/qualification/kind-api.sh to create a disposable cluster.")
    if sys.argv[1:] == ["postgres"]:
        postgres()
    elif len(sys.argv) == 7 and sys.argv[1] == "verify":
        verify(*sys.argv[2:])
    else:
        sys.exit("Expected postgres or verify arguments from kind-api.sh.")
