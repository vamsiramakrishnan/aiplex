"""Enterprise acceptance. Local by default. Only --live can contact a deployment."""
import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parents[2]
SCALE = "TestQuotaPlexScale4kConcurrentPrincipalsSub5msP99"
SQL = ("TestSQLiteResilience", "TestSQLiteResilienceCancelBehindWriter",
       "TestSQLiteResiliencePanicReturnsConnection", "TestSQLiteResilienceWriterReservation",
       "TestSQLiteQuotaReplay")
# Keep one inventory for the actual release runner and the traceability report.
# These are the decisions each journey observes, not exhaustive test coverage.
JOURNEYS = {
    "TestVoiceLiveSessionThroughAccessPoint": ("voice.session", "budget.refusal"),
    "TestEnterpriseQualificationDelegatedOAuthIsolationAndRefresh": ("identity.federation", "session.refresh"),
    "TestEnterpriseQualificationGroupIsolationAndRestart": ("identity.membership", "quota.capacity"),
    "TestEnterpriseQualificationBAICPoolSpilloverSelfServiceTopUpAndFinOps": (
        "budget.grant", "budget.refusal", "usage.reconcile",
    ),
    "TestEnterpriseQualificationExtProcAll6WiresAndDisconnectSafety": ("edge.forward", "stream.disconnect"),
    "TestEnterpriseQualificationScaleAndBulkOverrides": ("budget.batch", "quota.capacity"),
    "TestResilienceProviderRecovery": ("routing.retry", "spend.settle", "budget.refusal", "usage.reconcile"),
    "TestRoutingQuotaDenialIsFinalByDefault": ("routing.retry", "budget.refusal"),
    "TestConnectWriteCodex": ("onboarding.files",),
    "TestConnectTokenHelperUsesTheSelectedContext": ("onboarding.context", "onboarding.files"),
    "TestDevTryJoinsOneLocalCallToItsLedgerRecord": ("onboarding.team", "usage.reconcile"),
    "TestSharedRequestBudgetAcrossModelToolAndAgent": ("quota.capacity", "budget.refusal", "usage.reconcile"),
    "TestManagedDelegationSharesDeveloperBudget": ("agent.delegation", "quota.capacity"),
    "TestMCPTaskVerification": ("task.verification", "budget.refusal", "usage.reconcile"),
    "TestMCPCodeAndSDKFollowAccessPoint": ("tools.compose", "tools.discovery", "tools.dispatch"),
    "TestMCPConnectionsCallThroughGatewayAndPolicyDenial": ("tools.dispatch", "policy.decision"),
    "TestPersistentRestartPreservesSeededResourceEdits": ("onboarding.team", "recovery.configuration"),
    "TestUsageLedgerPricesSummaryUnknownVersusZero": ("usage.reconcile",),
    "TestFleetRolloutEvidenceEndToEnd": ("fleet.rollout",),
}
STACK = tuple(JOURNEYS)


def local_env():
    env = {k: v for k, v in os.environ.items()
           if not k.startswith(("AIPLEX_", "GOOGLE_", "OTEL_", "E2E_", "AWS_", "AZURE_"))
           and k != "GOCACHEPROG" and not k.lower().endswith("_proxy")}
    env.update(GOPROXY="off", GONOPROXY="none", GOTOOLCHAIN="local", GOWORK="off",
               GOENV="off", GOFLAGS="", NO_PROXY="*", GOSUMDB="off",
               AIPLEX_REQUIRE_BILLING_COMPARE="1")
    return env


def verify(events, required):
    passed = []
    for event in events:
        action, test = event.get("Action"), event.get("Test", "")
        if action in {"skip", "fail", "build-fail"}:
            raise ValueError(f"{action} {test}")
        if action == "pass" and test and "/" not in test:
            passed.append(test)
    missing = sorted(set(required) - set(passed))
    if missing or len(set(passed)) != len(passed) or not passed:
        raise ValueError(f"missing or duplicate passes {missing}")
    return passed


def go_suite(package, selector, required, env, *flags):
    command = ["go", "test", "-json", "-count=1", "-mod=readonly", "-timeout=6m",
               *flags, "-run", selector, package]
    result = subprocess.run(command, cwd=ROOT, env=env, capture_output=True, text=True, timeout=540)
    events = [json.loads(line) for line in result.stdout.splitlines()]
    try:
        passed = verify(events, required)
        result.check_returncode()
    except (ValueError, subprocess.CalledProcessError):
        print(result.stderr[-2000:], file=sys.stderr)
        print("".join(e.get("Output", "") for e in events)[-4000:], file=sys.stderr)
        raise
    for event in events:
        if event.get("Test") == SCALE and "p99=" in event.get("Output", ""):
            print(event["Output"].strip(), flush=True)
    print("PASS", *passed, flush=True)
    return passed


def digest(binary):
    h = hashlib.sha256()
    with binary.open("rb") as stream:
        for block in iter(lambda: stream.read(1 << 20), b""):
            h.update(block)
    return h.hexdigest()


def exercise_stack(env, runs):
    """All repetitions count. A later success never clears an earlier failure."""
    outcomes = []
    for _ in range(runs):
        try:
            passed = go_suite("./tests/e2e",
                              "^(" + "|".join(STACK) + ")$",
                              STACK, env, "-tags=e2e")
            outcomes.append("pass")
        except (ValueError, subprocess.SubprocessError) as exc:
            outcomes.append(str(exc))
    if "pass" not in outcomes or len(set(outcomes)) != 1:
        print(json.dumps({"evidence": "local-mock", "runs": outcomes,
                          "inconsistent": "pass" in outcomes}), flush=True)
        raise ValueError("enterprise stack did not pass every run")
    return passed


def local(args):
    env = local_env()
    report = {"evidence": "local-mock", "live": False, "passed": []}
    if args.artifact:
        binary = args.artifact.resolve(strict=True)
        if not binary.is_file() or not os.access(binary, os.X_OK):
            raise ValueError("expected an executable unified binary")
        report["binary_sha256"] = digest(binary)
        env["E2E_UNIFIED_BINARY"] = str(binary)

    failures = []
    if not args.artifact:
        # Keep the dedicated, unloaded latency proof separate from release artifacts.
        # A failed timing check must not hide functional results.
        try:
            report["passed"] += go_suite("./pkg/quotaplex", "^" + SCALE + "$", [SCALE],
                                         dict(env, AIPLEX_STRICT_SCALE_SLA="1"), "-race=false")
        except (ValueError, subprocess.SubprocessError) as exc:
            failures.append(str(exc))
        if args.perf:
            if failures:
                raise ValueError(failures)
            return report
        try:
            report["passed"] += go_suite("./internal/registry/sqlstore",
                                         "^TestSQLite(Resilience|QuotaReplay)", SQL, env)
        except (ValueError, subprocess.SubprocessError) as exc:
            failures.append(str(exc))
        result = subprocess.run([sys.executable, "-B", "-m", "unittest", "discover",
                                 "-s", "tools/qualification", "-p", "test_*.py"], cwd=ROOT, env=env)
        if result.returncode:
            failures.append("qualification runner unit tests failed")

    report["passed"] += exercise_stack(env, args.repeat or 1)
    report["stack_runs"] = args.repeat or 1
    if args.artifact and digest(binary) != report["binary_sha256"]:
        raise ValueError("binary changed during qualification")
    if failures:
        raise ValueError(failures)
    return report


def probe(url, access_point, token):
    target = urlsplit(url)
    if (target.scheme != "https" or not target.hostname or target.username is not None
            or target.path not in ("", "/") or target.query or target.fragment
            or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}", access_point)
            or not re.fullmatch(r"[!-~]{1,16384}", token)):
        raise ValueError("expected HTTPS origin, access point and bearer credential")
    paths = ["/readyz", "/api/v1/me/budgets", f"/ap/{access_point}/v1/models"]
    for path in paths:
        # Explicit HTTPS connections do not follow redirects, retry or use proxy settings.
        conn = http.client.HTTPSConnection(target.hostname, target.port, timeout=10)
        try:
            headers = {} if path == "/readyz" else {"Authorization": "Bearer " + token}
            conn.request("GET", path, headers=headers)
            response = conn.getresponse()
            raw = response.read((1 << 20) + 1)
            if response.status != 200 or len(raw) > 1 << 20:
                raise ValueError("expected bounded HTTP 200 response")
            body = json.loads(raw)
            if not isinstance(body, dict):
                raise ValueError("expected object")
            if path == paths[0]:
                valid = body.get("status") == "ok"
            elif path == paths[1]:
                principal = body.get("principal_id")
                valid = isinstance(principal, str) and principal.strip() and isinstance(body.get("budgets"), list)
            else:
                models = body.get("data")
                valid = isinstance(models, list) and models and all(
                    isinstance(m, dict) and isinstance(m.get("id"), str) and m["id"].strip()
                    for m in models)
            if not valid:
                raise ValueError("unexpected response shape")
        finally:
            conn.close()
    return {"evidence": "live-read-only", "gets": 3, "model_calls": 0,
            "passed": ["readiness", "caller budget response", "model list response"]}


def main():
    # Imported here: version-skew.sh imports this module as a package, without this directory on sys.path.
    import live
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument("--hermetic", action="store_true", help="run all local checks using cached Go modules")
    modes.add_argument("--artifact", type=Path, help="run the loopback E2Es on an existing unified binary")
    modes.add_argument("--perf", action="store_true", help="run only the strict 4,000-principal performance check")
    modes.add_argument("--plan", action="store_true", help="show the local cases without running them")
    modes.add_argument("--live", action="store_true", help="three HTTPS GETs, or the --phase named; requires AIPLEX_URL, AIPLEX_ACCESS_POINT and AIPLEX_TOKEN or AIPLEX_TOKEN_FILE")
    parser.add_argument("--repeat", type=int, choices=range(1, 11), help="repeat the entire --artifact stack, fail on any error")
    phase = parser.add_argument_group("live phases (docs/production-qualification.md)")
    phase.add_argument("--phase", choices=live.PHASES, help="run one bounded live phase instead of the three GETs")
    phase.add_argument("--evidence", type=Path, help="run file that the priced phase writes and later phases read")
    phase.add_argument("--approve-model-calls", type=int, help=f"priced: must be {live.MODEL_CALLS}; at most two reach the provider")
    phase.add_argument("--provider", type=Path, help="reconcile: normalized provider evidence, one JSON object per attempt")
    phase.add_argument("--request-id", help="coverage: X-Aiplex-Request-Id of a turn sent by the managed client")
    phase.add_argument("--host", action="append", help="coverage: governed host to try directly (repeatable)")
    phase.add_argument("--blocked-status", type=int, action="append", help="coverage: HTTP status of the corporate proxy's block page (repeatable)")
    args = parser.parse_args()
    if args.repeat and not args.artifact:
        parser.error("--repeat requires --artifact")
    phase_args = ("phase", "evidence", "approve_model_calls", "provider", "request_id", "host", "blocked_status")
    if not args.live and any(getattr(args, name) for name in phase_args):
        parser.error("live phase options require --live")
    if args.plan:
        return {"evidence": "plan-only", "local": [SCALE, *SQL, *STACK],
                "live": ["three read-only probes", *live.PHASES]}
    if args.live and args.phase:
        try:
            result = live.run(args)
            if result.get("ready") is False:
                # Every gap at once, each with its fix, before the reason line.
                print(json.dumps(result, indent=2, sort_keys=True))
                sys.exit(f"Live {args.phase} failed: " + ",".join(result["failed"]))
            return result
        except live.Failure as failure:
            sys.exit(f"Live {args.phase} failed: {failure}")
        except Exception:
            # Even malformed credentials, URLs and response diagnostics must stay private.
            sys.exit(f"Live {args.phase} failed. Check HTTPS origin, access point, credentials and response schema.")
    if args.live or (not any(vars(args).values()) and os.getenv("AIPLEX_QUALIFY_LIVE") == "1"):
        try:
            path = os.getenv("AIPLEX_TOKEN_FILE")
            token = Path(path).read_text().rstrip("\r\n") if path else os.environ["AIPLEX_TOKEN"]
            return probe(os.environ["AIPLEX_URL"], os.environ["AIPLEX_ACCESS_POINT"], token)
        except Exception:
            # Even malformed credentials, URLs and response diagnostics must stay private.
            sys.exit("Live probe failed. Check HTTPS origin, access point, credentials and response schema.")
    return local(args)


if __name__ == "__main__":
    try:
        print(json.dumps(main(), sort_keys=True))
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        sys.exit(f"Local qualification failed: {error}")
