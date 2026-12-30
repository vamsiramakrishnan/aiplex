#!/usr/bin/env python3
"""Pinned, local-only cross-version acceptance for shadow inspection.

Requires Go from go.mod, Node/npm, httpx and jsonschema. Does not call a
provider, publish, push, or modify either release's SDK source.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import platform
import sqlite3
import subprocess
import sys
import tempfile
from datetime import datetime, timezone
from importlib.metadata import version as package_version
from pathlib import Path

import httpx
from jsonschema import Draft202012Validator

ROOT = Path(__file__).resolve().parents[2]
HERE = Path(__file__).resolve().parent
RELEASES = {
    "v2.3.3": "f07a75f6794c3faf4c0fec4361d9aedcc000240f",
    "v2.4.0": "47b1a9a384b84eefdf5b36452a38ec87aabec15f",
}

OPERATIONS = {
    "preview": ("/api/v1/inspection/preview", "get", "200"),
    "records": ("/api/v1/usage/records", "get", "200"),
    "record": ("/api/v1/usage/records/{id}", "get", "200"),
    "explanation": ("/api/v1/usage/requests/{id}/explanation", "get", "200"),
    "productivity": ("/api/v1/usage/productivity", "post", "201"),
}


def run(args, *, cwd=ROOT, env=None, capture=False):
    try:
        return subprocess.run([str(x) for x in args], cwd=cwd, env=env, text=True,
                              check=True, capture_output=capture)
    except subprocess.CalledProcessError as error:
        if capture:
            print(error.stdout, file=sys.stderr)
            print(error.stderr, file=sys.stderr)
        raise


def pointer(*parts):
    return "#/" + "/".join(p.replace("~", "~0").replace("/", "~1") for p in parts)


def clients(config_path):
    cfg = json.loads(Path(config_path).read_text())
    manifest = json.loads(Path(os.environ["AIPLEX_SHADOW_MANIFEST"]).read_text())
    results = []
    for version, release in manifest["releases"].items():
        env = {**os.environ, "PYTHONPATH": str(Path(release["path"], "sdk/python/src"))}
        calls = {
            "go": [release["go"], config_path],
            "python": [sys.executable, HERE / "python_client.py", config_path],
            "typescript": ["node", HERE / "typescript_client.mjs", config_path, release["path"]],
        }
        for language, command in calls.items():
            result = run(command, env=env, capture=True)
            print(f"{version} {result.stdout.strip()}")
            results.append({"sdk": version, "language": language, "operations": 5, "passed": True})
    stage = Path(cfg["evidence"])
    (stage / "clients.json").write_text(json.dumps(results, indent=2))
    validate(stage, manifest)


def enforcing_responses(stage, cfg):
    """Exercise the opt-in view before the listening test handler stops."""
    headers = {"X-AIPlex-Inspection-View": "enforcing"}
    with httpx.Client(base_url=cfg["url"], headers=headers, trust_env=False) as client:
        for name, (path, method, status) in OPERATIONS.items():
            if method == "post":
                res = client.post(path, json={"harness": "codex", "tool_calls_accepted": 1})
            else:
                path = path.format(id=cfg["request_id" if name == "explanation" else "record_id"])
                res = client.get(path, params={"surface": "surface"} if name == "preview" else {})
            assert res.status_code == int(status), res.text
            assert "x-aiplex-inspection-view" in res.headers["vary"].lower()
            assert "compat-shadow/" not in res.text and '"shadow"' not in res.text
            if name != "productivity":
                assert "pii/mask" in res.text
            if name == "record":
                record = res.json()
                original = json.loads((stage / "record.json").read_text())
                hooks = original["hooks"]
                hooks["results"] = [r for r in hooks["results"] if not r.get("shadow")]
                assert record == original, "filter changed enforcement, attribution or accounting"
            (stage / (name + "-enforcing.json")).write_bytes(res.content)
        # Isolate the closed-object check from the old unknown-cost schema defect.
        res = client.get("/api/v1/usage/records", params={"cost_basis": "settled"})
        assert res.status_code == 200 and any(r["id"] == cfg["record_id"] for r in res.json()["records"])
        assert "compat-shadow/" not in res.text
        (stage / "settled-enforcing.json").write_bytes(res.content)


def validate(stage, manifest):
    cfg = json.loads((stage / "config.json").read_text())
    cases, results = [], []
    views = [""]
    if cfg["server"] == "candidate":
        enforcing_responses(stage, cfg)
        views.append("-enforcing")
    if cfg["scenario"] == "enabled":
        # The productivity handler does not run hooks. This probe is synthetic.
        synthetic = json.loads((stage / "productivity.json").read_text())
        synthetic["hooks"] = json.loads((stage / "record.json").read_text())["hooks"]
        (stage / "productivity-synthetic.json").write_text(json.dumps(synthetic))
    for version, schema in manifest["schemas"].items():
        doc = json.loads(Path(schema["file"]).read_text())
        def check(name, operation, shadow=False, unknown=False):
            path, method, status = OPERATIONS[operation]
            ref = pointer("paths", path, method, "responses", status, "content", "application/json", "schema")
            file = stage / (name + ".json")
            item = {"name": f"{version}:{name}", "schema": schema["file"], "ref": ref,
                    "file": str(file), "expected": not (shadow or unknown),
                    "expectShadowFailure": shadow, "expectUnknownCostFailure": unknown}
            cases.append(item)
            errors = list(Draft202012Validator({**doc, "$ref":ref}).iter_errors(json.loads(file.read_text())))
            extra = [e for e in errors if e.validator == "additionalProperties"
                     and set(e.instance) - e.schema["properties"].keys() in ({"shadow"}, {"shadow_hooks"})]
            scale = [e for e in errors if e.validator == "required" and e.message == "'scale' is a required property"
                     and list(e.absolute_path)[-1:] == ["cost"] and e.instance == {"basis":"unknown"}]
            assert (bool(extra), bool(scale), len(errors)) == (shadow, unknown, len(extra)+len(scale)), (item, [e.message for e in errors])
            results.append({"case":item["name"], "valid":not errors,
                            "errors":[{"path":list(e.absolute_path), "message":e.message} for e in errors]})

        for view in views:
            for name in OPERATIONS:
                shadow = (version == "v2.3.3" and cfg["server"] != "v2.3.3" and not view and (
                    cfg["scenario"] == "enabled" and name != "productivity"
                    or cfg["scenario"] == "disabled-history" and name in {"records", "explanation"}
                ))
                check(name+view, name, shadow, version in RELEASES and name in {"records", "productivity"})
            if view:
                check("settled-enforcing", "records")
        if cfg["scenario"] == "enabled":
            check("productivity-synthetic", "productivity", version=="v2.3.3", version in RELEASES)
    (stage / "validator-cases.json").write_text(json.dumps(cases,indent=2))
    (stage / "jsonschema.json").write_text(json.dumps(results,indent=2))
    ajv = run(["node",HERE/"validate.mjs",stage/"validator-cases.json"],capture=True)
    (stage / "ajv.json").write_text(ajv.stdout)
    print(f"strict validators: jsonschema and Ajv matched {len(cases)} expected outcomes each")


def build_release_clients(version, path, evidence):
    sha = run(["git", "rev-parse", "HEAD"], cwd=path, capture=True).stdout.strip()
    assert sha == RELEASES[version], (version, sha, RELEASES[version])
    if run(["git", "status", "--porcelain"], cwd=path, capture=True).stdout:
        raise RuntimeError(f"release checkout must be clean: {path}")
    run(["npm", "ci", "--ignore-scripts"], cwd=path / "sdk/typescript")
    run(["npm", "run", "build"], cwd=path / "sdk/typescript")
    binary = evidence / ("go-" + version)
    with tempfile.TemporaryDirectory(prefix="aiplex-shadow-go-") as tmp:
        module = "github.com/vamsiramakrishnan/aiplex"
        (Path(tmp) / "go.mod").write_text(
            f"module shadowacceptance\n\ngo 1.26.12\n\nrequire {module} v0.0.0\n"
            f"replace {module} => {json.dumps(str(path))}\n"
        )
        run(["go", "build", "-mod=mod", "-tags=shadowcompat", "-o", binary,
             HERE / "go_client.go"], cwd=tmp)
    return {"path": str(path), "sha": sha, "go": str(binary)}


def run_server(path, name, evidence, env, *, negative_control=False):
    command = ["go", "test", "-tags=e2e,shadowcompat", "./internal/api",
               "-run", f"^{name}$", "-count=1", "-v"]
    result = subprocess.run(command, cwd=path, env=env, text=True, capture_output=True)
    output = result.stdout + result.stderr
    (evidence / (env["AIPLEX_SHADOW_PHASE"] + ".log")).write_text(output)
    print(output, flush=True)
    if negative_control:
        assert result.returncode != 0 and "silently promoted shadow" in output, output
    else:
        result.check_returncode()
        assert f"--- PASS: {name} " in output, output


def verify_rollback(evidence):
    original = json.loads((evidence / "upgrade-enabled/record.json").read_text())
    with sqlite3.connect(evidence / "upgrade-rollback.sqlite") as database:
        row = database.execute("SELECT record_json FROM usage_ledger_records WHERE id=?",
                               (original["id"],)).fetchone()
    stored = json.loads(row[0])
    page = json.loads((evidence / "reupgrade-disabled-history/records.json").read_text())
    returned = next(r for r in page["records"] if r["id"] == original["id"])
    assert any(result.get("shadow") for result in original["hooks"]["results"])
    for key in ["usage", "hooks", "requests", "principal_id", "status"]:
        assert original[key] == stored[key] == returned[key], key
    # Compare authoritative fixed-point fields separately from decimal presentation.
    for field in ["basis", "currency", "amount", "scale"]:
        assert original["cost"][field] == stored["cost"][field] == returned["cost"][field]
    (evidence / "rollback-preservation.json").write_text(json.dumps({
        "record_id": original["id"], "accounting_and_shadow_metadata_preserved": True,
    }, indent=2))


def matrix(args, evidence, paths, copied):
    target = "v2.4.0" if args.expect_old_writer_unsafe else "candidate"
    current = paths.get(target, ROOT)
    manifest = {
        "releases": {tag: build_release_clients(tag, path, evidence) for tag, path in paths.items()},
        "schemas": {},
        "policy_clock": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "toolchain": {
            "go": run(["go", "version"], capture=True).stdout.strip(),
            "node": run(["node", "--version"], capture=True).stdout.strip(),
            "python": platform.python_version(), "httpx": package_version("httpx"),
            "jsonschema": package_version("jsonschema"),
            "ajv": json.loads((HERE / "package.json").read_text())["devDependencies"]["ajv"],
        },
        "server": {
            "target": target,
            "commit": run(["git", "rev-parse", "HEAD"], cwd=current, capture=True).stdout.strip(),
            "status": run(["git", "status", "--porcelain"], cwd=current, capture=True).stdout,
        },
    }
    paths[target] = current
    for version, path in paths.items():
        file = path / "schemas/control-plane/openapi.json"
        manifest["schemas"][version] = {
            "file": str(file), "sha256": hashlib.sha256(file.read_bytes()).hexdigest(),
        }
    run(["npm", "ci", "--ignore-scripts"], cwd=HERE)
    manifest_path = evidence / "manifest.json"
    manifest_path.write_text(json.dumps(manifest, indent=2))

    for server in (paths["v2.3.3"], current):
        if server == ROOT:
            continue
        tests = ["shadow_cross_version_test.go"]
        if server == current:
            tests.append("shadow_old_writer_test.go")
        for name in tests:
            destination = server / "internal/api" / name
            with destination.open("xb") as out:
                copied.append(destination)
                out.write((ROOT / "internal/api" / name).read_bytes())

    env = {
        **os.environ,
        "AIPLEX_SHADOW_EVIDENCE": str(evidence),
        "AIPLEX_SHADOW_DATABASE": str(evidence / "upgrade-rollback.sqlite"),
        "AIPLEX_SHADOW_CLOCK": manifest["policy_clock"],
        "AIPLEX_SHADOW_DRIVER": str(Path(__file__).resolve()),
        "AIPLEX_SHADOW_MANIFEST": str(manifest_path),
        "AIPLEX_SHADOW_OLD_GO": manifest["releases"]["v2.3.3"]["go"],
    }
    for version, phase in [("v2.3.3", "baseline"), (target, "upgrade"),
                           ("v2.3.3", "rollback"), (target, "reupgrade")]:
        env.update(AIPLEX_SHADOW_SERVER=version, AIPLEX_SHADOW_PHASE=phase)
        run_server(paths[version], "TestShadowCrossVersion", evidence, env)
    verify_rollback(evidence)
    env["AIPLEX_SHADOW_PHASE"] = "old-writer"
    run_server(current, "TestShadowOldWriterCannotPromotePolicy", evidence, env,
               negative_control=args.expect_old_writer_unsafe)
    print(f"Acceptance evidence: {evidence}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--clients", type=Path, help=argparse.SUPPRESS)
    parser.add_argument("--old-checkout", type=Path, help="clean v2.3.3 checkout")
    parser.add_argument("--new-checkout", type=Path, help="clean v2.4.0 checkout")
    parser.add_argument("--evidence", type=Path)
    parser.add_argument("--expect-old-writer-unsafe", action="store_true",
                        help="run the negative control against unpatched v2.4.0")
    args = parser.parse_args()
    if not __debug__ or os.getenv("PYTHONOPTIMIZE"):
        parser.error("Python assertions must be enabled")
    if args.clients:
        clients(args.clients)
        return
    if not args.evidence:
        parser.error("--evidence is required")
    evidence = args.evidence.resolve()
    evidence.mkdir(parents=True, exist_ok=False)
    paths = {"v2.3.3": args.old_checkout, "v2.4.0": args.new_checkout}
    created, copied = [], []
    try:
        for tag, checkout in paths.items():
            if checkout is None:
                checkout = evidence / tag
                run(["git", "worktree", "add", "--detach", checkout, RELEASES[tag]])
                created.append(checkout)
            paths[tag] = checkout.resolve()
        matrix(args, evidence, paths, copied)
    finally:
        for file in copied:
            file.unlink(missing_ok=True)
        for checkout in created:
            run(["git", "worktree", "remove", checkout])


if __name__ == "__main__":
    main()
