"""Prove an existing Go assertion catches each deliberately broken invariant.

Run after priming the Go module cache. Overlays change one compiler input per
run. The source checkout, module files and test files stay untouched.
"""

import argparse
from dataclasses import dataclass
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


ROOT = Path(__file__).resolve().parents[2]


@dataclass(frozen=True)
class Mutation:
    name: str
    source: str
    before: str
    after: str
    test: str
    assertion: str
    test_package: str = ""

    @property
    def package(self):
        return self.test_package or Path(self.source).parent.as_posix()


CASES = (
    Mutation(
        "spend-verification-reserve", "pkg/quotaplex/task_budget.go",
        "work.Limit -= b.VerifyReserve", "work.Limit -= 0",
        "TestTaskBudgetReservesVerificationAcrossEngines",
        "work spent protected verification capacity",
    ),
    Mutation(
        "expire-entire-deployment", "internal/apiserver/quota.go",
        "e.IssuedAt.After(now) || !e.ExpiresAt.After(e.IssuedAt)",
        "e.IssuedAt.After(now) || !e.ExpiresAt.After(now) || !e.ExpiresAt.After(e.IssuedAt)",
        "TestExpiredAttestationIsBindingLocalAtRestart", "one expired binding stopped restart",
    ),
    Mutation(
        "reopen-quarantined-binding", "internal/api/quota_host_quarantine.go",
        "old.Reason != accounting.RequireFallback || reason == accounting.RequireFallback",
        "old.Reason != accounting.RequireFallback && reason != accounting.RequireFallback",
        "TestBAICOverrunUsesFullLimitsAcrossReplicasAndFencesOldHolds",
        "later weaker evidence cleared quarantine",
    ),
    Mutation(
        "split-model-aliases", "pkg/budgets/budgets.go",
        "facts.PrincipalID, facts.ModelProvider, facts.CanonicalModel)",
        "facts.PrincipalID, facts.ModelProvider, facts.Model)",
        "TestScopeKeyUsesVerifiedModel", "alias changed counter",
    ),
    Mutation(
        "cross-tenant-admission", "pkg/quotaplex/enforcement.go",
        "decision.TenantID != b.demand.Context.TenantID || decision.AttemptID != b.demand.AttemptID",
        "decision.AttemptID != b.demand.AttemptID",
        "TestBoundAdmissionControllerRejectsCrossTenantDecision",
        "cross-tenant admission callback accepted",
    ),
    Mutation(
        "ignore-group-source", "pkg/accesspolicy/eval.go",
        'want.Source == "" || have.Source == want.Source', "have.ID == want.ID",
        "TestSourceQualifiedGroupsAndFailClosedUnknownGroups",
        "expected source mismatch not to deny caller from different provider",
    ),
    Mutation(
        "merge-principal-counters", "pkg/quotaplex/budget_draw.go",
        "parts[n] = d.ScopeKey", 'parts[n] = ""',
        "TestBudgetDrawSharedCounterAcrossTierUpgradeAndPrincipalIsolation",
        "bob isolation broken",
    ),
    Mutation(
        "ignore-held-budget", "pkg/quotaplex/engine.go",
        "if available < limit.Demand {", "if available+state.Held < limit.Demand {",
        "TestDrawTokensSumMetersAndDenyNamesBudget",
        "reservation must count held tokens and name the budget",
    ),
    Mutation(
        "fallback-on-denial", "pkg/routing/policy.go",
        "return e.Fallback && e.QuotaFallback", "return e.Fallback",
        "TestDefaultsRetryOnlyNotExecutedSignals",
        "a quota denial must be final by default",
    ),
    Mutation(
        "repeat-settlement", "pkg/quotaplex/lifecycle.go",
        "if done {", "if done && now.IsZero() {",
        "TestLifecycleActualOverrunIsDebtRatherThanDiscardedUsage",
        "settlement replay was not idempotent",
    ),
    Mutation(
        "forget-unreported-call", "pkg/accounting/unreported.go",
        "u.calls[key] = r", "delete(u.calls, key)",
        "TestCallsThatEndDuringAnOutageAreBooked",
        "warnings in two passes", "internal/apiserver",
    ),
    Mutation(
        "count-unknown-as-zero", "pkg/usageledger/summary.go",
        "s.TokensUnknown[name]++", "s.Tokens[name] += 0",
        "TestSummaryKeepsUnknownDistinctAndSumsExactly",
        "token sums must skip, and count, unknown counters",
    ),
    Mutation(
        "stale-sandbox-parent", "internal/sandboxplex/policy.go",
        "(l.ParentGeneration == 0 || l.ParentGeneration == parent.Generation) &&",
        "",
        "TestSandboxSchedulerContract",
        "reserve child-attempt returned 200, want 403",
        test_package="internal/apiserver",
    ),
    Mutation(
        "unaccounted-sandbox-storage", "internal/sandboxplex/policy.go",
        "c.storage += l.StorageMiB", "c.storage += 0",
        "TestSandboxSchedulerContract",
        "reserve extra returned 200, want 429",
        test_package="internal/apiserver",
    ),
    Mutation(
        "restore-corrupt-backup", "internal/harness/apply.go",
        "if sum(orig) != f.SHA256Before {", "if false {",
        "TestConnectCorruptBackupCannotReplaceClientSettings", "bad backup accepted for restore",
    ),
    Mutation(
        "drop-retry-milliseconds", "internal/api/access_point_routing.go",
        '"Retry-After", "Retry-After-Ms", "X-Should-Retry"', '"Retry-After", "X-Should-Retry"',
        "TestRoutedModelOversizedOverloadPreservesRetryHint", "expected bounded error preserving provider delay",
    ),
    Mutation(
        "accept-stale-resolver", "pkg/quotaplex/outbox.go",
        "if resolver != nil {", "if false {",
        "TestRecoveryResolverTakeoverFencesStaleEvidence", "stale result became durable",
    ),
    Mutation(
        "settlement-replaces-failure", "pkg/modelapi/exchange.go",
        "\t_ = x.run.finish(execution.Result{StatusCode: x.response.StatusCode, ResponseComplete: true, "
        "Rejected: x.g.rejectedBeforeProcessing(x.response.StatusCode)})\n",
        "\tif err := x.run.finish(execution.Result{StatusCode: x.response.StatusCode, ResponseComplete: true, "
        "Rejected: x.g.rejectedBeforeProcessing(x.response.StatusCode)}); err != nil {\n"
        "\t\tx.endBroken(x.faultOf(err))\n\t}\n",
        "TestProviderErrorUnderQuotaFallsOver", "upstream response could not be acknowledged", "internal/api",
    ),
    Mutation(
        "ignore-stream-flush", "pkg/modelapi/bridge/stream.go",
        "return flushWriter(w)", "return nil",
        "TestBridgeStopsAfterFailedDelivery", "bridge lost first delivery failure",
    ),
    Mutation(
        "reuse-prior-dictation-turn", "cmd/aiplex-cli/voice_session.go",
        'event.Type == "input" && s.capturedAfterTurn',
        'event.Type == "input" && !s.finishing && s.capturedAfterTurn',
        "TestVoiceSecondTranscriptAfterFinish", "previous turn still authorized Finish after new input",
    ),
    Mutation(
        "forget-oauth-cleanup", "internal/connections/delegated_session_store.go",
        "if waits || s.retire(ctx, tenant, key, r) != nil {",
        "if waits || s.retire(ctx, tenant, key, r) != nil && len(r.Cleanup) > 1 {",
        "TestOAuthVaultBlocksRefreshUntilCleanupRecovers",
        "expected a redacted, retryable failure",
    ),
    Mutation(
        "serve-ended-session", "pkg/identityplex/oauth_broker.go",
        "if current == version {", "if current == version || version != \"\" {",
        "TestDelegatedSignOutStopsEveryReplica", "served a session that another replica had ended",
        test_package="internal/secrets",
    ),
    Mutation(
        "share-operator-lane", "internal/api/route_policy.go",
        "case r.Access == RoutePublic, r.Access == RouteAuthenticated:", "case r.Access == RoutePublic:",
        "TestEveryRouteRunsInItsLane", "runs in the admin lane, want self_service",
        test_package="internal/apiserver",
    ),
    Mutation(
        "end-shared-fetch-with-first-caller", "pkg/flight/flight.go",
        "context.WithTimeout(context.WithoutCancel(ctx), limit)", "context.WithTimeout(ctx, limit)",
        "TestFetchBelongsToAllItsCallers", "the caller that stayed got",
    ),
    Mutation(
        "forget-refused-alert", "pkg/alerts/conditions.go",
        "rec.Conditions[cond.key()] = state\n",
        "rec.Conditions[cond.key()] = conditionRecord{AcceptedAt: time.Now().UTC()}\n",
        "TestConditionsRefusedAlertsAreOfferedUntilTheReceiverIsFixed",
        "requests in four hours to a receiver that answers 401",
    ),
    Mutation(
        "loosen-shared-rate-limit", "internal/api/ratelimit.go",
        "l.raise(key, shared)\n\treturn shared\n", "l.raise(key, shared)\n\treturn own\n",
        "TestRateLimitHoldsAcrossReplicas", "the replicas do not share the limit",
    ),
    Mutation(
        "hide-old-versions-under-fresh-head", "internal/secrets/reconcile.go",
        "if gap && displaced.After(s.cutoff)", "if !gap && displaced.After(s.cutoff)",
        "TestSessionReconcileFrequentRefreshCannotMaskBacklog",
        "fresh head hid historical versions",
    ),
    Mutation(
        "accept-expired-membership", "pkg/contracts/context.go",
        "!s.ExpiresAt.After(now)", "s.ExpiresAt.Before(now)",
        "TestMembershipBindingAndExpiry", "invalid snapshot accepted",
    ),
    Mutation(
        "ignore-single-cleanup-error", "internal/deploy/engine.go",
        "if err := errors.Join(cleanupErrors...); err != nil {",
        "if err := errors.Join(cleanupErrors...); err != nil && len(cleanupErrors) > 1 {",
        "TestFailedCleanupDoesNotReportTermination", "failed deletion reported success",
    ),
    Mutation(
        "renamed-sandbox-unit", "pkg/sandboxplex/types.go",
        'json:"storage_mib,omitempty"', 'json:"storage_bytes,omitempty"',
        "TestSandboxSchedulerContract",
        "reserve child-attempt returned 400, want 403",
        test_package="internal/apiserver",
    ),
    Mutation(
        "accept-stale-catalog", "internal/mcpclient/client.go",
        "program.Catalog != result.Catalog", "result.Catalog == \"\"",
        "TestCatalogConsistency", "stale view reached dispatch",
    ),
    Mutation(
        "lock-agent-for-refusals", "pkg/trust/tally.go",
        "failed := r.Status == usageledger.StatusError && ResourceFailure(r.ErrorClass)",
        "failed := r.Status != usageledger.StatusOK",
        "TestOnlyFailuresOfAnAgentCountAgainstIt", "before {", "internal/api",
    ),
    Mutation(
        "share-agent-tasks", "internal/api/connected_execution.go",
        "if a.TaskID == \"\" {",
        "if a.TaskID != \"\" {",
        "TestTaskBelongsToItsFirstCallerOnEveryWay", "of alice's task",
    ),
    Mutation(
        "hide-models-of-a-batch", "pkg/modelapi/gateway.go",
        "return m.Models\n",
        "return nil\n",
        "TestBatchAsksAgainForTheModelsOfItsFile", "a batch without the right to a model",
    ),
    Mutation(
        "share-model-resources", "internal/api/connected_execution.go",
        "owned.Owner != o {",
        "owned.TenantID != o.TenantID {",
        "TestResourceStaysWithItsFirstOwner", "bob took the response",
    ),
    Mutation(
        "send-token-to-batch-provider", "pkg/modelapi/provider_extended_serve.go",
        "!ok || string(value) == \"null\"",
        "!ok || string(value) != \"\"",
        "TestBatchAnswersNameTheGatewayForResults", "wrong batch in the answer",
    ),
    Mutation(
        "show-entries-of-a-deleted-namespace", "pkg/memplex/service.go",
        "if !belongs {",
        "if !belongs && e.Key == \"\" {",
        "TestEntriesLeftByAnEarlierReleaseAreNotRead", "a note left behind",
    ),
    Mutation(
        "mask-names-in-memory-values", "pkg/memplex/screen.go",
        "sent[end] == ':' {",
        "sent[end] == 'x' {",
        "TestRulesSeeAllOfAValueAndChangeOnlyItsStrings", "was stored as",
    ),
    Mutation(
        "take-any-digits-for-a-card", "pkg/hooks/redact.go",
        "{cardNumber, \"[CREDIT_CARD]\", luhn}",
        "{`\\b\\d(?:[ \\-]?\\d){12,18}\\b`, \"[CREDIT_CARD]\", luhn}",
        "TestOrdinaryNumbersAreNoCards", " became ",
    ),
    Mutation(
        "adopt-unowned-a2a-id", "pkg/a2aprotocol/rpc.go",
        'name != "id" && strings.EqualFold(name, "id")', 'name == "" && strings.EqualFold(name, "id")',
        "TestTaskIDSpelledTwiceHasOneReading", "agent reads task",
    ),
)


def overlay(case, directory):
    source = ROOT / case.source
    text = source.read_text(encoding="utf-8")
    if text.count(case.before) != 1 or case.before == case.after:
        raise ValueError(f"stale mutation in {case.source}, expected one unique edit")
    changed = directory / source.name
    changed.write_text(text.replace(case.before, case.after), encoding="utf-8")
    manifest = directory / "overlay.json"
    manifest.write_text(json.dumps({"Replace": {str(source): str(changed)}}), encoding="utf-8")
    return manifest


def verify(case, result, *, mutated):
    # A failed build, skipped test or unrelated failure must never earn credit.
    events = [json.loads(line) for line in result.stdout.splitlines()]
    if not all(isinstance(e, dict) and "Action" in e for e in events):
        raise ValueError("invalid go test events")
    actions = [e["Action"] for e in events if e.get("Test") == case.test]
    failures = [e.get("Test") for e in events if e["Action"] == "fail"]
    package = "github.com/vamsiramakrishnan/aiplex/" + case.package
    normal_run = (
        events and events[0]["Action"] == "start"
        and all(e.get("Package") == package and not e.get("FailedBuild") for e in events)
        and all(e.get("Test") in (case.test, None) for e in events)
        and actions.count("run") == 1 and "skip" not in actions
        and not events[-1].get("Test")
    )
    if (normal_run and result.returncode == 0 and not failures
            and actions[-1] == events[-1]["Action"] == "pass"):
        if mutated:
            raise ValueError("survived, the test passed on changed code")
        return
    output = "".join(e.get("Output", "") for e in events if e.get("Test") == case.test)
    if (normal_run and mutated and result.returncode == 1
            and failures == [case.test, None] and events[-1]["Action"] == "fail"
            and case.assertion in output and "panic:" not in output):
        return
    detail = result.stderr or "".join(e.get("Output", "") for e in events)
    problem = "missing expected assertion failure" if mutated else "baseline did not pass"
    raise ValueError(f"{problem} in {case.test}\n{detail[-1200:]}")


def run(case, manifest=None):
    cmd = ["go", "test", "-json", "-count=1", "-mod=readonly", "-timeout=30s", "-run", f"^{case.test}$"]
    if manifest:
        cmd.append(f"-overlay={manifest}")
    cmd.append(f"./{case.package}")
    env = dict(os.environ, GOFLAGS="", GOENV="off", GOWORK="off", GOTOOLCHAIN="local",
               GOPROXY="off", GONOPROXY="none", GOSUMDB="off", GOTELEMETRY="off")
    result = subprocess.run(cmd, cwd=ROOT, env=env, capture_output=True, text=True, timeout=180)
    verify(case, result, mutated=manifest is not None)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--only", choices=[case.name for case in CASES])
    args = parser.parse_args()
    cases = [case for case in CASES if not args.only or case.name == args.only]
    caught = 0
    for case in cases:
        try:
            with tempfile.TemporaryDirectory() as tmp:
                manifest = overlay(case, Path(tmp))
                run(case)
                run(case, manifest)
        except (OSError, ValueError, subprocess.TimeoutExpired) as exc:
            print(f"FAIL {case.name} {exc}", file=sys.stderr, flush=True)
        else:
            caught += 1
            print(f"CAUGHT {case.name} by {case.test}", flush=True)
    print(f"{caught}/{len(cases)} mutations caught by their expected assertions")
    return 0 if cases and caught == len(cases) else 1


if __name__ == "__main__":
    sys.exit(main())
