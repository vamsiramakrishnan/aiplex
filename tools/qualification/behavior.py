"""Run the required evidence for each user outcome in docs/behavior-contracts.md."""

from collections import defaultdict
import subprocess
import sys

from enterprise import ROOT, go_suite, local_env


# Each outcome needs a witness at the boundary where the decision is made.
# Group by package at execution time so the gateway builds only once.
CONTRACTS = {
    "session.refresh": {
        "pkg/identityplex": (
            "TestOAuthBrokerRefreshFailures", "TestOAuthConcurrentFailureAndRecovery",
            "TestOAuthCancelledWaiterPreservesRotation", "TestOAuthInteractiveLoginWinsLateRefresh",
            "TestOAuthRevokeWinsLateRotation", "TestOAuthDisconnectedClientRetainsRotatedGrant",
            "TestOAuthConcurrentSessionPolicyChallenge",
        ),
    },
    "session.storage": {
        "internal/connections": (
            "TestOAuthVaultRetiresOnlyCommittedPredecessors",
            "TestOAuthVaultConcurrentWritesLeaveOneActiveVersion",
            "TestOAuthVaultDeleteRetriesAfterCommittedTombstone",
        ),
        "internal/secrets": (
            "TestVersionPolicyRejectsPreexistingMismatchBeforePayload",
            "TestVersionPolicyAndNumberedSDKResponse",
        ),
    },
    "budget.authority": {
        "internal/apiserver": ("TestBudgetAdjusterNamedGrants", "TestBudgetAdjusterBootstrap"),
    },
    "budget.grant": {
        "internal/api": (
            "TestGrantContractBlankKey", "TestGrantContractReplacementAndRevocation",
            "TestGrantContractCapacityRetiresOnlyExpiredKeyedEntries",
            "TestGrantContractLostCommitReplyAcrossReplicas",
            "TestGrantContractStaleCreateAfterConcurrentRevocation",
            "TestKeyedTopUpCannotRestoreRemovedGrantAcrossSQLiteRestart",
            "TestTopUpRetryAcrossConcurrentRequestsAndExpiration",
            "TestGrantCannotReturnThroughAnotherWriter",
        ),
    },
    "budget.edit": {
        "cmd/aiplex-cli": (
            "TestInlineOverridePreservesGrantsAndOtherSelectors",
            "TestInlineAdjustmentDoesNotRetryWithANewerRevision",
        ),
        "internal/api": ("TestBulkBudgetAdjustmentProtectsGrantsAndWindowPins",),
    },
    "budget.batch": {
        "internal/api": (
            "TestBulkAdjustmentFencesInFlightRetriesBeforeMutatingRows",
            "TestBulkBudgetAdjustmentRetryAfterReset",
            "TestBulkAdjust20000ItemsCapsStoredRunAndReturnsFullResponse",
            "TestBulkBudgetAdjustmentTopUpSubChunkRetryAccounting",
        ),
    },
    "budget.refusal": {
        "internal/api": (
            "TestErrorContractMatchesControlPlaneFixture",
            "TestBudgetReservationShortfallUsesDenyingWindow",
            "TestBudgetParentExhaustionBlocksChildrenWithoutNamingTheParent",
            "TestMeBudgetBAICTierUsesModelFilters",
            "TestQuotaBudgetExhaustedProtocolNativeNonRetryable429",
            "TestAccessPoint429TopUpURLInNativeBodyAndMCPHeaders",
            "TestUnmarkedProvider429KeepsOriginalBody",
            "TestRoutedBAICToVertexQuotaDeniedFallbackWithHooks",
        ),
        "pkg/egresscallout/extproc": (
            "TestRateLimitIsNotBudgetExhaustion",
            "TestLegacyQuotaCapRemainsFinalWithoutOfferingCredit",
        ),
        "sdk/aiplex": ("TestSharedErrorFixtureClassifiesRefusals",),
    },
    "spend.reserve": {
        "internal/api": ("TestBAICCombinedTokenBounds",),
        "pkg/quotaplex": (
            "TestTokenBoundGroupsMaximizeEachCurrencyAndSettleActualUsage",
            "TestTokenBoundGroupsDominateAllFeasibleSplits",
            "TestTokenBoundGroupsRejectUnsupportedEvidence",
        ),
    },
    "spend.settle": {
        "pkg/quotaplex": ("FuzzQuotaSettlementHistory", "TestBoundReceiptRequiresExactOutboxEvidence"),
        "pkg/accounting": ("TestTerminalReceiptUsesDurablePricingDecision",),
        "internal/api": ("TestQuotaHostUnknownWorkRetainsExposureAndBlocksNextDispatch",),
    },
    "spend.overrun": {
        "internal/api": (
            "TestBAICOverrunUsesFullLimitsAcrossReplicasAndFencesOldHolds",
            "TestQuotaHostPartialInputOverrunQuarantinesWithoutInventingTerminalUsage",
            "TestQuotaHostModelVersionDriftIsDurableAndQuarantinesNextCall",
        ),
        "internal/apiserver": ("TestProviderOverrunFallbackRequiresIndependentEvidence",),
    },
    "spend.renew": {
        "internal/api": (
            "TestQuotaHostProviderRenewalFencesOnlyChangedTenant",
            "TestSimulationBAICRequiresExplicitAliasAndBothActiveVersionPins",
        ),
        "internal/apiserver": (
            "TestExpiredAttestationIsBindingLocalAtRestart",
            "TestUnchangedUnknownWarningIsThrottledWithoutHidingMovement",
            "TestProviderLimitTenantDigestsAreIsolatedAndCanonical",
        ),
    },
}


def plan():
    docs = (ROOT / "docs/behavior-contracts.md").read_text(encoding="utf-8")
    documented = [line.split("`")[1] for line in docs.splitlines() if line.startswith("### `")]
    if sorted(documented) != sorted(CONTRACTS):
        raise ValueError("each documented contract must have exactly one evidence group")
    packages = defaultdict(dict)
    for outcome, checks in CONTRACTS.items():
        if not checks:
            raise ValueError(f"{outcome} has no evidence")
        for package, tests in checks.items():
            if not tests or len(set(tests)) != len(tests):
                raise ValueError(f"{outcome}: empty or duplicate checks for {package}")
            for test in tests:
                packages[package].setdefault(test, []).append(outcome)
    return packages


def main():
    env = local_env()
    failed = False
    for package, tests in plan().items():
        selector = "^(" + "|".join(tests) + ")$"
        try:
            go_suite("./" + package, selector, tests, env)
        except (ValueError, OSError, subprocess.SubprocessError) as exc:
            outcomes = sorted({label for labels in tests.values() for label in labels})
            print(f"{package} could not verify {', '.join(outcomes)}: {exc}", file=sys.stderr)
            failed = True
    return int(failed)


if __name__ == "__main__":
    sys.exit(main())
