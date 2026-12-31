"""Run the required evidence for each user outcome in docs/behavior-contracts.md."""

import argparse
from collections import defaultdict
import json
import os
import re
import subprocess
import sys

import enterprise
from enterprise import ROOT, local_env, verify
import mutate


# Each outcome needs a witness at the boundary where the decision is made.
# Group by package at execution time so the gateway builds only once.
CONTRACTS = {
    "voice.native": {
        "pkg/mdm": ("TestHubVoiceSettings", "TestHubVoiceRedaction", "TestHubEnterpriseEnrollment"),
        "cmd/aiplex-cli": (
            "TestDoctorNativeVoiceOffline", "TestMDMExportPreservesActivationStepsAndRoutingBoundary",
            "TestMDMHubEnterprisePolicy",
        ),
        "pkg/clientplex": ("TestCloudCodePAProtocolAndAntigravityDelegatedOAuth",),
        "internal/harness": ("TestAntigravityWriteReportsMCPOnlyBeforeAnyDiff",),
    },
    "voice.session": {
        "cmd/aiplex-cli": (
            "TestVoicePinnedModel", "TestVoicePrivatePage", "TestVoicePromptRequiresReview",
            "TestVoiceTurnOrdering", "TestVoiceDisconnectStopsUpstream", "TestVoiceRefusal",
            "TestVoiceContinuousDictation", "TestVoiceSecondTranscriptAfterFinish",
            "TestVoiceCancelDuringGatewayUpgrade",
            "TestVoiceSetupAndAudio", "TestVoiceReplyEvents", "TestVoiceReplyRefusesInvalidFrames",
        ),
        "pkg/modelapi": ("TestGeminiLiveFrameAccounting", "TestRealtimeBinaryMessagesRemainOpaque", "TestUsageFormatConformance"),
    },
    "session.refresh": {
        "pkg/identityplex": (
            "TestOAuthBrokerRefreshFailures", "TestOAuthConcurrentFailureAndRecovery",
            "TestOAuthCancelledWaiterPreservesRotation", "TestOAuthInteractiveLoginWinsLateRefresh",
            "TestOAuthRevokeWinsLateRotation", "TestOAuthDisconnectedClientRetainsRotatedGrant",
            "TestOAuthConcurrentSessionPolicyChallenge",
            "TestOAuthStableGrantAvoidsVersionChurn", "TestOAuthLocalAccessRespectsRevocationAcrossBrokers",
            "TestOAuthLocalAccessPersistsGrantChanges", "TestOAuthLocalAccessInvalidation",
            "TestOAuthLocalAccessBounds", "TestOAuthLocalAccessClockChanges",
            "TestOAuthLocalAccessConcurrentReplacement",
            "TestRenewalAheadOfExpiry", "TestRenewalStopsWithoutCalls", "TestRenewalFailureKeepsTheToken",
            "TestRenewalsAreBounded", "TestCloseWaitsForARunningExchange",
            "TestReplicasTakeTurnsWithARefreshToken", "TestReplicasTakeTurnsAfterARefusal",
            "TestReplicasShareAStableRefreshToken",
            "TestClaimOfALostReplicaRunsOut", "TestExchangeAfterALongWaitIsNotCutOff",
            "TestClaimWithoutAnAnswerIsReleased", "TestFailedExchangeLetsTheNextReplicaAsk",
            "TestRefreshedSessionIsKeptUntilItIsStored", "TestPlainStoreGetsTheRefreshedSessionLater",
            "TestKeptSessionOutlivesItsToken", "TestKeptSessionDoesNotComeBack", "TestManyKeptSessions",
            "TestKeptSessionStaysClaimedWhileNoClaimCanBeWritten", "TestReplacedSessionIsNotWrittenAgain",
            "TestSessionWithTheSameRefreshTokenIsNotKept", "TestSessionsThatAreNotStoredAreCounted",
            "TestKeptSessionsAreLogged",
            "TestOAuthUnstoredSessionBounds", "TestCloseStoresWhatIsLeft", "TestCloseEndsTheWaitForAClaim",
            "TestFailingTokenEndpointIsLeftAlone", "TestPauseBelongsToOneSession", "TestPlainStorePauses",
            "TestRenewalObeysThePause", "TestOAuthSessionWithoutRefreshTokenExpires",
        ),
        "internal/connections": (
            "TestOAuthVaultRotatedGrantDisprovesARefusal", "TestSharedStoreClaim", "TestSharedStoreEndSession",
            "TestOAuthVaultRefusalBeforeTheResultOfAnotherReplica",
        ),
    },
    "session.record": {
        "pkg/identityplex": (
            "TestRenewalRefusalEndsTheSessionOnEveryReplica", "TestCallAfterASignOutIgnoresAnEarlierRead",
            "TestCallAfterASignInIgnoresAnEarlierRead", "TestOAuthSharedRefusalThatCannotBeChecked",
        ),
        "internal/connections": ("TestDelegatedSessionFleet",),
        "internal/secrets": ("TestDelegatedSignOutStopsEveryReplica", "TestDelegatedRefusalReasonIsKept"),
    },
    "session.storage": {
        "pkg/identityplex": (
            "TestSignOutKeepsTheGrantUntilItIsRevoked", "TestSignOutThatCannotBeStored", "TestSignInDuringARevocationSurvives",
            "TestSignOutDuringARefreshRevokesTheNewToken", "TestSignOutDoesNotWaitLongForALostReplica",
            "TestSignOutWaitsForAKeptSession", "TestSignInWhileASignOutWaitsSurvives",
            "TestRevocationAnswers", "TestRevocationNamesTheRightToken", "TestPlainStoreSharesEveryRefresh",
        ),
        "internal/api": ("TestIncompleteSignOutSaysWhatIsLeft",),
        "internal/connections": (
            "TestOAuthVaultRetiresOnlyCommittedPredecessors",
            "TestOAuthVaultConcurrentSignInsLeaveOneSession",
            "TestOAuthVaultRefreshThatLosesLeavesNoGrant", "TestOAuthVaultVersionsAreNeverReused",
            "TestOAuthVaultRepeatedSignOutFinishesCleanup",
            "TestSharedStoreSignOut", "TestSharedStoreSignOutDuringARefresh",
            "TestOAuthVaultSignOutFindsTheGrant", "TestOAuthVaultSignInReplacesAWaitingGrant",
            "TestOAuthVaultOutdatedRefreshDestroysNothing", "TestOAuthVaultMarkerHidesNoGrant",
            "TestOAuthVaultSignInDuringASignOutSurvives", "TestOAuthVaultSignOutFinishesAfterItsCaller",
            "TestOAuthVaultLateResultLeavesTheGrantOfASignOut", "TestOAuthVaultSignOutLeavesAResultInProgress",
            "TestOAuthVaultUnrecordedResultsGoWithTheGrant",
        ),
        "internal/secrets": (
            "TestVersionPolicyAndNumberedSDKResponse",
            "TestDelegatedSignInRepairsAStorageMismatch", "TestDelegatedSessionsReadNoMetadataAfterARestart",
        ),
    },
    "session.recovery": {
        "internal/connections": (
            "TestOAuthVaultBlocksRefreshUntilCleanupRecovers",
            "TestOAuthVaultUnrecordedSignInsAreRemovedLater", "TestOAuthVaultRotatedGrantSurvivesARecordOutage",
            "TestOAuthVaultSignInRepairsAnUnreadableRecord", "TestOAuthVaultRefreshLeavesASignInInProgress",
            "TestOAuthVaultSignInInProgress", "TestOAuthVaultRefusalDuringASignIn",
            "TestOAuthVaultCallFindsAnUnrecordedSignIn",
            "TestOAuthVaultRemembersWhatItCouldNotDestroy", "TestOAuthVaultCleanupListIsBounded",
            "TestOAuthVaultMovedSessionAfterARollback", "TestOAuthVaultMovedSessionWhileItsFirstSecretIsGone",
            "TestOAuthVaultLateWriteToTheFirstSecret",
        ),
        "internal/secrets": (
            "TestSessionReconcileUpgradeAndRestart",
            "TestSessionReconcileFrequentRefreshCannotMaskBacklog",
            "TestSessionReconcileRejectsAmbiguousHistory",
            "TestSessionReconcilePendingAndUncertainWrites", "TestDelegatedSessionEndedDuringARollback",
        ),
        "cmd/aiplex-cli": (
            "TestReconcileSessionsCLIRequiresExplicitScopeAndLimit",
            "TestReconcileSessionsCLIReportsAggregateCounts",
            "TestReconcileSessionsCLIPreservesPartialReport",
            "TestReconcileSessionsCLIPassesCancellation",
        ),
    },
    "tools.lifetime": {
        "pkg/toolauth": (
            "TestToolOAuthSecretDeadlines", "TestToolOAuthVerifierCleanup",
            "TestToolOAuthAmbiguousGrantWrite",
        ),
        "internal/secrets": ("TestEphemeralToolSessionVersion",),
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
            "TestInterruptedBulkRunIsFinishedByTheSameRequest", "TestBulkRunWithTwoWritersAppliesEachRowOnce",
            "TestFinishedBulkRunRespectsWhatIsStored", "TestBulkRowsForOneScope",
            "TestBulkBudgetAdjustmentRetryAfterReset",
            "TestBulkAdjust20000ItemsCapsStoredRunAndReturnsFullResponse",
            "TestBulkBudgetAdjustmentTopUpSubChunkRetryAccounting",
        ),
    },
    "budget.refusal": {
        "internal/api": (
            "TestErrorContractMatchesControlPlaneFixture",
            "TestBudgetReservationShortfallUsesDenyingWindow",
            "TestBudgetRefusalNamesWhatIsOnlyReserved",
            "TestBudgetParentExhaustionBlocksChildrenWithoutNamingTheParent",
            "TestMeBudgetBAICTierUsesModelFilters",
            "TestQuotaBudgetExhaustedProtocolNativeNonRetryable429",
            "TestAccessPoint429TopUpURLInNativeBodyAndMCPHeaders",
            "TestUnmarkedProvider429KeepsOriginalBody",
            "TestRoutedBAICToVertexQuotaDeniedFallbackWithHooks",
            "TestReplacedPolicyAsksForARetry",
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
        "pkg/quotaplex": (
            "FuzzQuotaSettlementHistory", "TestBoundReceiptRequiresExactOutboxEvidence",
            "TestLifecycleActualOverrunIsDebtRatherThanDiscardedUsage",
        ),
        "pkg/accounting": ("TestTerminalReceiptUsesDurablePricingDecision",),
        "internal/api": (
            "TestQuotaHostUnknownWorkRetainsExposureAndBlocksNextDispatch",
            "TestStrictProfileProviderRejectionReleasesHold",
        ),
        "pkg/modelapi": ("TestServerErrorIsFreeOnlyWhereDocumented",),
    },
    "spend.estimate": {
        "pkg/quotaplex": (
            "TestProvisionalUsageTakesTheBestKnownQuantity", "TestProvisionalSettlementIsFinal",
            "TestEstimateFromTheDispatchIsKeptUnlessReplaced",
            "TestCallEndedByTheProviderIsBookedWithoutAWait",
        ),
        "pkg/accounting": ("FuzzCallEndings",),
        "internal/api": ("TestInlineImageIsNoTextInAnEstimate",),
        "pkg/modelapi": ("TestLeaseReceivesTheSizeOfTheGeneratedText", "TestLeaseReceivesTheSizeOfACompleteAnswer"),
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
        "pkg/quotaplex": ("TestHandoverKeepsTheReplacedPolicyInForce", "TestHandoverEnds"),
        "internal/api": (
            "TestQuotaHostProviderRenewalFencesOnlyChangedTenant",
            "TestSimulationBAICRequiresExplicitAliasAndBothActiveVersionPins",
            "TestReplicaServesDuringAHandover",
        ),
        "internal/apiserver": (
            "TestExpiredAttestationIsBindingLocalAtRestart",
            "TestUnknownAttemptsAreLoggedOnceAnHour",
            "TestProviderLimitTenantDigestsAreIsolatedAndCanonical",
        ),
    },
    "onboarding.context": {
        "cmd/aiplex-cli": (
            "TestOnboardingContextOverrideLastsOneCommand",
            "TestOnboardingKeepsSelectedContext", "TestConnectRejectsStaleSelectionAcrossActions",
            "TestConnectDiscoveryPreservesOneShotContextAndDoesNotRefresh",
        ),
        "pkg/cliconfig": (
            "TestEnterpriseConfigFallback", "TestContextChangesUnderOneCommandOverride",
            "TestReplacePrivateFileRepairsPermissionsAndCleansFailedWrites",
        ),
        "pkg/identitydiscover": ("TestDiscoverGoogleIAPAndOIDC",),
    },
    "onboarding.files": {
        "cmd/aiplex-cli": (
            "TestIntegrationManifestsParse", "TestInstructionCommandsExist", "TestMDMExportBrowserPolicyFlags",
        ),
        "internal/harness": (
            "TestConnectInterruptedUndoAndRetry", "TestConnectCorruptBackupCannotReplaceClientSettings",
            "TestConnectPreflightIncludesUnchangedFiles", "TestConnectV150BackupUpgrade",
            "TestConnectUndoCannotSkipDamagedLatestBackup",
            "TestApplyRefusesStalePreviewBeforeWritingAnyFile", "TestApplyUndoRefusesFileEditedAfterPreview",
            "TestAntigravityWritesOnlyTheStdioServerAndKeepsOtherServers",
            "TestTelemetryToAIPlexNeverWritesTheTokenToAFile",
        ),
        "pkg/harnessfragment": (
            "TestGeminiCLISettings", "TestClaudeCodeSettingsKeyOrderAndHelper", "TestExportLinePreservesLiteralValues",
        ),
        "pkg/clientplex": ("TestClaudeGatewayServerUsesADCAndSecretReferences",),
    },
    "onboarding.team": {
        "cmd/aiplex-cli": ("TestConsoleProxyForwardsAPIButNotAccessPoints", "TestConsoleProxyForwardsOnlyTheAgentCard"),
        "internal/orgconfig": (
            "TestStarterYAMLValidatesAndRendersMultiTenantBranchyard",
            "TestValidateRejectsCrossTenantCollisionsAndInvalidFields",
        ),
        "internal/devstack": (
            "TestSeedRestartPreservesUserSettings", "TestSeedRestartRejectsIncompatibleModelSurface",
        ),
        "internal/gcpsetup": (
            "TestDeployGrantsNoBroadRoles", "TestDeployGuardDetectsViolations",
            "TestEveryTerraformResourceTypeHasRequirements", "TestDeployerRoleFileIsCurrent",
        ),
        "internal/config": ("TestDevelopmentRequiresLoopbackBind",),
    },
    "tenant.lifecycle": {
        "pkg/tenants": (
            "TestLifecycleSQLiteReplicasAndRestartKeepRevisionFence",
            "TestLifecycleUsesFreshReadsAndFencesReactivation",
            "TestLifecycleProofCannotChangeTenantOrIssuer",
        ),
        "internal/apiserver": (
            "TestCrossTenantIdentifiersBehaveLikeMissingOnes",
            "TestAccessPointReadsAreFilteredForOrdinaryCallers", "TestRunsRequireScopesAndHideOtherTenants",
        ),
        "pkg/contracts": (
            "TestRequestContextValidation", "TestMembershipBindingAndExpiry",
        ),
    },
    "identity.federation": {
        "internal/auth": (
            "TestFederatedTokenAuthenticatesAsBoundAgent", "TestFederatedTokenFailuresFailClosed",
            "TestUserFederationWorkspaceVerifiedMetadataPoolIDAndOIDCFailClosed",
        ),
        "pkg/agentfederation": (
            "TestBranchyardTokenThroughEngine", "TestLifetimeLimitIsBranchyardOnly",
        ),
        "pkg/agentidentity": ("TestNativeIdentityPinsPoolOwnerAndSubject",),
        "pkg/internal/tokencheck": ("TestUnverifiedSignatureFailsClosed",),
        "pkg/userfederation": (
            "TestDuplicateIssuerAudienceRejected", "TestAlgorithmKeyMatrixThroughEngine",
        ),
        "internal/connections": ("TestDelegatedOAuthCrossTenantIsolationAndFailClosed",),
    },
    "identity.membership": {
        "pkg/directory": (
            "TestEntraGraphFailuresAreNeverPartial", "TestCloudIdentityTransitiveSearch",
        ),
        "pkg/membership": (
            "TestDirectoryExpansionIsCompleteBoundedAndCycleAware",
            "TestCacheDoesNotRenewStaleDirectoryEvidenceOrServeOnSourceFailure",
            "TestCacheRevocationFencesInflightReadAndRequiresNewObservation",
        ),
        "pkg/identityplex": ("TestMembershipBrokerCachingInvalidationAndFailClosed",),
        "internal/auth": ("TestFederatedIdentityQuotaMembershipAndFailClosedBoundaries",),
    },
    "policy.decision": {
        "pkg/accesspolicy": (
            "TestSourceQualifiedGroupsAndFailClosedUnknownGroups", "TestMonotonicScopeNarrowingAndAuditMode",
        ),
        "pkg/elevation": (
            "TestApproveAuthzSelfApprovalJustificationAndExpiry",
            "TestDenyRevokeFindActiveApprovedAndConsumeGrant",
            "TestUnacknowledgedExpiryWriteStillRefusesApproval",
        ),
        "internal/api": ("TestStepUpCohesion_ManagedDelegationAndMultiStepElevation",),
    },
    "policy.content": {
        "pkg/hooks": (
            "TestDenyRuleCannotBeHiddenByAMask", "TestCRLFFramedStreamsAreInspectedAndRedacted",
            "TestGeminiStreamSecretSplitAcrossChunks", "TestResponsesStreamRedactionLeavesNoCopy",
            "TestOrdinaryNumbersAreNoCards", "TestCardNumbersAreFoundAsTheyAreWritten",
        ),
        "pkg/memplex": ("TestRulesSeeAllOfAValueAndChangeOnlyItsStrings",),
        "internal/api": (
            "TestHookPolicyDryRunNeverRecords", "TestRoutedModelRunsRequestHooksOnce",
            "TestDefaultMemoryRulesRefuseSecretsAndMaskPersonalData",
            "TestReplacingShadowPolicyRequiresExplicitMode", "TestLegacyEnforcingHookPolicyWritesStillWork",
            "TestShadowPreservesTokenAndMoneyAdmission", "TestEnforcingInspectionView",
            "TestImplicitHookModeRequiresCheckedRevision", "TestImplicitHookModeLookupFailure",
        ),
    },
    "batch.models": {
        "pkg/modelapi": (
            "TestEveryModelOfABatchIsAuthorized", "TestBatchFileNamesItsModels", "TestBatchUploadHasOneFile",
            "TestBatchAsksAgainForTheModelsOfItsFile", "TestVertexBatchJobNeedsItsModel",
            "TestBatchLinesAreSearchedOnce", "TestBatchFileCheckIsInterrupted",
            "TestUploadNeedsItsTemporaryFile",
        ),
        "pkg/accesspolicy": ("TestNoApprovalOfABatchFileIsLost",),
        "internal/api": (
            "TestBatchNeedsTheRightsForEachOfItsModels", "TestBatchOfAFileAsksForItsModelsAgain",
            "TestBatchNeedsOneApprovalForItsModels", "TestApprovalNamesTheModelsOfABatch",
            "TestUploadLeavesTheApprovalOfItsModelsToTheBatch", "TestApprovalOfAnUploadIsForItsModels",
        ),
        "cmd/aiplex-cli": ("TestApprovalDetailShowsTheJustification",),
    },
    "agent.protocol": {
        "pkg/a2aprotocol": (
            "FuzzParseRequest", "FuzzTaskStreamChunking", "TestParseRequestValidAndRejections",
            "TestTaskIDSpelledTwiceHasOneReading",
        ),
        "internal/api": (
            "TestA2ATaskOwnerSurvivesRestart", "TestA2AGateway_JSONRPCValidationAndTaskOwnership",
        ),
    },
    "agent.delegation": {
        "pkg/a2aprotocol": (
            "TestValidateTaskStreamBoundsAndTermination", "TestBuildAccessPointCardDeterministicAndClean",
        ),
        "pkg/cloudagents": (
            "TestAgentReauthorizesAfterCredentialsWithoutQuota", "TestNativeProviderRequestsAndStreaming",
        ),
        "internal/api": (
            "TestManagedDelegationPinnedChildrenAndPartialFailure",
            "TestManagedDelegationRootAndTenantCompeteInOneAdmission",
            "TestDelegationChainRejectsStoredCycle",
        ),
        "sdk/aiplex": ("TestInvokeAgentStreamsTheReplyAsItArrives",),
    },
    "tools.discovery": {
        "internal/catalog": (
            "TestAggregatorListsATemplateOnce", "TestOfficialMCPSource_UnconfiguredDoesNotFetchRemote",
        ),
        "pkg/mcpdiscover": (
            "TestListToolsPaginates", "TestListToolsSendsHeadersToOriginOnly",
        ),
        "pkg/mcpregistry": (
            "TestGetRefusesWrongIdentityRedirectsAndBadContent",
            "TestPlanMapsDeclaredCredentialsToReferences",
        ),
        "internal/mcpserve": (
            "TestServeShutdownCancelsActiveUpstream", "TestServeRejectsPipelinedOversizedMessage",
        ),
    },
    "tools.dispatch": {
        "pkg/toolauth": (
            "TestOAuthRuntimeConcurrentCallbackUsesOneDurableClaim",
            "TestOAuthRuntimeRefreshRotationIsFencedAcrossReplicas",
        ),
        "pkg/toolcredential": (
            "TestStaticCredentialsAreSentExactlyAndOnlyToTheResourceOrigin",
            "TestSecretReferencesAreTenantScopedAndFailClosed",
        ),
        "pkg/toolpolicy": (
            "TestDefaultDenyWithAllowRules", "TestUnknownGroupsAreNotEmpty",
        ),
        "pkg/toolexec": (
            "TestToolCallRechecksAdmissionBeforeEveryCredentialAndDispatch",
            "TestToolListPreservesTypedAuthorizationFailure",
            "TestGatewayBindsValidatedBytesAndAcknowledgesBeforeForwarding",
        ),
    },
    "tools.compose": {
        "cmd/aiplex-cli": (
            "TestMCPCodePinsCallerAcrossDiscoveryAndExecution", "TestReadProgramRejectsAmbiguousInput",
        ),
        "internal/api": (
            "TestMCPCodeModeGovernedCall", "TestMCPCodeModePinsIdentityAndConfiguration",
            "TestMCPCodeModeRefusesPartialAggregate", "TestMCPCodeModeRechecksBeforeDispatch",
            "TestMCPCodeModeRequiresBothTransports", "TestMCPCodeModeRejectsIncompleteUpstreamResults",
        ),
        "internal/mcpclient": ("TestCatalogConsistency", "TestRejectIncomplete", "TestNoRetriesOrDisclosure"),
        "internal/mcpsdk": (
            "TestPublishKeepsLastCompleteGeneration", "TestPublishRejectsForeignFiles",
            "TestRenderIsDeterministic", "TestAliasesAreDistinctAndUnambiguous",
        ),
        "internal/mcpserve": ("TestCodeProtocol", "TestCodeBusyAndCancellation"),
        "pkg/mcpcode": (
            "TestProgramComposition", "TestProgramPreflight", "TestProgramCallLimit",
            "TestProgramStopsAfterFailure", "TestProgramIntermediateGrowth",
            "TestProgramCancelledDuringDispatch", "FuzzProgramDispatch",
        ),
    },
    "catalog.publish": {
        "internal/api": ("TestAccessPointMCPSkillsResourceReadLedgerAndQuota",),
        "pkg/agentplex": ("TestAgentPlexDelegateConnectionAuthzTransitiveCyclesAndFork",),
        "pkg/skillsplex": (
            "TestServiceLifecycleImmutabilitySharingForkAndLargeBundle",
            "TestConcurrentPublishVersionRaceSafety", "TestSkillBundleDigestContractVectorsV1",
        ),
        "pkg/sharing": ("TestAuthorizeFailClosedDelegationGuardPinsAndTrust",),
        "pkg/marketplace": (
            "TestCatalogTenantIsolationVisibilityGrantsAndDelegation",
            "TestAnalyticsAuthoritativeVsReportedCostsLatenciesAndVersionDeltas",
        ),
        "pkg/trust": (
            "TestUnknownIsNeverZeroManagedOnlyAndDigestReset",
            "TestAutoQuarantineOperatorClearAttestationAndEndToEndSkillsPolicy",
        ),
    },
    "trust.quarantine": {
        "pkg/trust": (
            "TestOnePersonDoesNotDecideTheTier", "TestAutomaticQuarantinesOf220",
            "TestFailuresOfOnePersonEarnNothing", "TestOneDecisionOpensAnAgent",
            "TestQuarantineDuringAClear",
        ),
        "internal/api": (
            "TestOneCallerChangesNothingForOthers", "TestOnlyFailuresOfAnAgentCountAgainstIt", "TestRecordsTellWhoFailed",
            "TestOperatorsQuarantineAndFreeEveryKind", "TestConnectionAndSharedAgentWithOneID",
            "TestNestedRefusalDoesNotCountOn220",
        ),
    },
    "workspace.evidence": {
        "pkg/memplex": (
            "TestNamespaceLifecycleDefaultsValidationCASAndCleanup", "TestNobodyReadsWhatIsGoneOrSomebodyElses",
            "TestRequestsUnderWayWhenANamespaceChangesHands", "TestADeleteIsFinishedOrCanBeRepeated",
            "TestADeleteHoldsNobodyUp", "TestEntriesLeftByAnEarlierReleaseAreNotRead",
            "TestEntryKeysHooksDigestCapacityTTLAndConcurrency",
            "TestZeroExistenceOracleSharingACLsAndDelegationGuards",
        ),
        "pkg/attestation": (
            "TestUnsignedPostureSubmissionStaysUnverified", "TestCrossTenantIsolationAndVisibilityFilters",
        ),
        "internal/api": ("TestRunsList_HasUnknownEffectsFilter",),
    },
    "request.ownership": {
        "internal/api": (
            "TestA2AGatewayOwnershipBeforeDispatch", "TestRequiredAccessPointPreservesAdmittedWebSocketSession",
            "TestTaskBelongsToItsFirstCallerOnEveryWay", "TestTaskOwnerThatCannotBeStored",
            "TestCallersKeepWhatTheyMadeWhenASurfaceIsSaved", "TestOwnersAreSharedWithTheLastRelease",
            "TestResourceStaysWithItsFirstOwner", "TestRoutedFollowUpFindsItsBackendAfterTheSurfaceIsSaved",
            "TestRefusedCallTakesNoTask", "TestSharedAgentTaskGoesToTheFirstAnswer",
        ),
        "pkg/a2aprotocol": ("TestTaskKeepsItsFirstOwner", "TestTaskOfTwoCallersAtTheSameTime", "TestAgentReadsTheCheckedTask"),
        "pkg/modelapi": (
            "TestStatefulResourcesAndHistoryArePrincipalScoped", "TestResponsesWebSocketAuthorizesEachResponseCreate",
            "TestWebSocketAdaptersBoundCompletedResponseMaps", "TestHostAdmissionRecheckedAfterWebSocketCredentialsWithoutQuota",
        ),
    },
    "batch.settlement": {
        "internal/api": ("TestManagedMessageBatchWaitsForConfirmedSettlement", "TestBatchRejectionsFollowTheNotProcessedRule"),
        "pkg/accounting": ("TestAccountingBatchCreationRetainsExposureUntilResults",),
        "pkg/quotaplex": ("TestAcceptedBatchEndsOnlyWithItsResults",),
        "pkg/modelapi": (
            "TestOpenAIBatchMalformedFileBlocksSettlementUntilCorrected", "TestBatchRejectsConflictingUsage",
            "TestAnthropicMessageBatchSettlesOnceFromCompleteResults", "TestGeminiBatchRequiresFailureEvidence",
            "TestBatchAnswersNameTheGatewayForResults",
        ),
        "internal/apiserver": ("TestBatchResultsAreFetchedThroughTheCallersRoute",),
    },
    "routing.retry": {
        "internal/api": (
            "TestRoutedModelCache", "TestRoutedModelNeverRetriesServerErrorsByDefault",
            "TestRoutedModelNeverRetriesAfterFirstStreamedByte",
            "TestRoutedModelOversizedOverloadPreservesRetryHint",
            "TestRoutedModelSkipsBackendsTheCallerIsNotGranted", "TestRoutedModelHonoursRetryAfterCap",
        ),
        "pkg/routing": ("TestDefaultsRetryOnlyNotExecutedSignals", "TestDeliveryFailuresNeverReplay"),
        "pkg/retry": ("TestDoSingleAttemptByDefault", "TestDoPermanentStopsAndUnwraps", "TestParseRetryAfter"),
        "pkg/modelapi": (
            "TestHostAdmissionRecheckedAfterCredentialsAcrossHTTPTransports",
            "TestHostAdmissionRecheckedBeforeCachedDeliveryWithoutQuota",
        ),
    },
    "routing.health": {
        "internal/api": (
            "TestRoutedModelOverloadCancelledProbeAndRecovery",
            "TestRoutedModelCommittedStreamFailureProtectsNextCaller",
            "TestRoutedModelFailedDeliveryStopsAtFirstFrame",
            "TestRoutedModelDownstreamDisconnectIsNeutralWithoutLedger",
            "TestFailedCallUnderQuota", "TestProviderErrorUnderQuotaFallsOver",
            "TestAbortKeepsLedgerAndBreaker",
            "TestOneBackendBreakerOpensRefusesAndCloses", "TestOneBackendBreakerRefusesBeforeQuota",
            "TestOneBackendBreakerIgnoresWhatIsNoProviderFailure", "TestRoutedBreakerSkipsOpenBackendAndSaysWhenToRetry",
            "TestOneBackendBreakerProbeStreams", "TestOneBackendBreakerSessionHead",
            "TestBreakerCountsAnOpenedSession",
        ),
        "pkg/modelapi": ("TestOpenedSessionIsReported",),
        "pkg/providerlimits": (
            "TestHalfOpenAdmitsExactlyOneProbeUnderConcurrency", "TestUnansweredProbeIsReleasedOrExpires",
        ),
        "pkg/routing": (
            "TestAffinityInterrogateBreakerFailoverAndHalfOpenRecoveryWithFakeClock",
            "TestBreakerLifecycleWithBackoff", "TestBreakerConcurrentProbe", "TestBreakerProbeEndedWithoutAnswerFreesTheProbe",
            "TestBreakerAcceptProbe", "TestBreakerAcceptsOnlyTheProbeWithSuccess", "TestBreakerSessions",
        ),
    },
    "upstream.failure": {
        "internal/api": (
            "TestUpstreamFailureLogLine", "TestNamedLimit", "TestLedgerClassesForUpstreamFailures",
            "TestUpstreamErrorBodiesPerWire", "TestGoneCallerIsNoUpstreamFailure",
            "TestPrimitiveNotSentReleasesHold", "TestA2AErrorHasNoURL",
            "TestNotSentCountsAllAttempts", "TestCutProviderErrorFallsOver", "TestRefusedSession",
            "TestToolDispatchOutcomeAcrossSurfacesSDKAndLedger",
        ),
        "pkg/modelapi": (
            "TestTransportFailureSurvivesUnresolvedLease", "TestProviderErrorRelayedUnderLease",
            "TestCutBodyIsNotTooLarge", "TestSessionDialFailureIsReported",
            "TestRefusedAnswerSurvivesUnresolvedLease",
        ),
        "pkg/toolexec": ("TestToolTimeoutIs504WithDispatch", "TestStoppedTryIsNoUpstreamFailure"),
        "pkg/execution": ("TestDispatchTracePhases", "TestBodyKeepsItsFailure", "TestUpstreamRefusalMapping"),
        "pkg/endpointpolicy": (
            "TestLimitsDefaultsLegacyAndNamed", "TestStreamingClientWaitsForSlowHeaders",
            "TestPingDetectsDeadConnection", "TestConnectLimitCoversDNSAndAllAddresses",
        ),
    },
    "stream.completion": {
        "internal/api": (
            "TestRecoverAbortsStartedResponse", "TestCompleteAnswerWithoutUsage",
            "TestBridgeEventWithoutTranslation", "TestSharedAgentRefusesCutChildAnswer",
            "TestHalfClosedCallerSeesNoSuccess",
        ),
        "pkg/accounting": ("TestFinishCompleteWithoutUsage", "TestFinalReportWithoutAMeteredFigure"),
        "pkg/modelapi": (
            "TestSSEFrameStorageBounds", "TestSSEFieldOwnership", "TestSSEDecodedPayloadContracts",
            "TestSSEReaderBoundsFramesTogetherWithRetainedTerminalTail",
            "TestStreamTerminalEvidence", "TestBedrockStreamTerminalEvidence",
            "TestMediaStreamTerminalEvidence", "TestSpeechOptionalSentinelPreserved",
            "TestBrokenStreamEndsWithEventAndAbort", "TestBrokenStreamBeforeFirstByteHasStatus",
            "TestStreamCutAnywhere",
            "TestAdvisoryCleanEndStaysClean", "TestDroppedSessionCloseCode",
            "TestIncompleteUsageReport", "TestTimeLimitEndsStream",
        ),
        "pkg/modelapi/bridge": (
            "TestBridgeStopsAfterFailedDelivery", "TestBridgeErrorFramePerWire",
            "TestBridgeUnaryAndSSEStreamingResponsesAndErrorPassthrough",
            "TestAnthropicUsageCacheCreationTTLSumUnaryAndStream",
        ),
        "pkg/execution": (
            "TestResultRejectsContradictoryEvidence", "TestResultPreservesOrthogonalEvidence",
            "TestNormalEndAfterTheLimit",
        ),
    },
    "stream.disconnect": {
        "internal/api": (
            "TestBridgeTerminalDeliveryFailurePreservesUsage",
            "TestBridgeAbortedStreamWithDoneWithholdsTranslation",
            "TestUsageLedgerModelStreamClientDisconnect", "TestFailedWriteMeansThatTheCallerLeft",
            "TestManagedRealtimeDisconnectRetainsResponseHold", "TestVoiceSecondsAfterTheCallerHungUp",
        ),
        "pkg/modelapi": (
            "TestStreamBackpressureAndDisconnect", "TestUsageOfAFinishedAnswerIsKept",
            "TestUnfinishedSessionResponseIsSettled", "TestInterruptedSessionTellsWhatIsKnown",
            "TestSessionEventsWithoutAResponse",
        ),
        "pkg/toolexec": ("TestCallerThatLeftGetsNoAnswer",),
        "pkg/cloudagents": ("TestControlledAgentCloseOrCancelledReadRetainsUnknownExposure",),
        "pkg/sse": ("TestDecoderIncompleteEnd", "TestDecoderCRLFSplitAcrossChunks", "TestDecoderBoundsFail"),
        "pkg/execution": (
            "TestRunCleanupPreservesClaimBoundaryAfterCancellation",
            "TestRunFailedTerminalAcknowledgementIsNotReplacedByCleanup",
            "TestRunSaysThatTheCallerHasLeft",
        ),
        "pkg/enforcement": (
            "TestCancellationAfterFinalAdmissionReleasesWithDeadline",
            "TestConcurrentCompleteCannotSettleAfterAbortStarts",
        ),
    },
    "edge.forward": {
        "cmd/aiplex-egress-extproc": ("TestDaemonStartupHealthGRPCAndGracefulShutdown",),
        "pkg/egresscallout": (
            "TestExtractUsageFromResponseUnknownVsZero",
            "TestSettlePartialUsageMergeTransientRetryAndUsageConflict",
        ),
        "pkg/egresscallout/extproc": (
            "TestServerAllSixWiresTransformAndSSEEndToEnd",
            "TestScopeInvariantsSingleHopNoFailoverNoCacheInjectionNoOAuthProxying",
        ),
        "pkg/envoylite": (
            "TestEgressProxyBootstrapDefaultsAndProtobufValidation",
            "TestEgressProxyWithIAPOverridesAndDockerCompose",
        ),
        "pkg/networking": ("TestExecutableNetworkingPlans",),
        "pkg/endpointpolicy": ("TestPinnedOriginRedirectAndMetadata",),
    },
    "edge.enrollment": {
        "cmd/aiplex-broker-enroll": (
            "TestIssueFleetEnrollmentViaLoopbackKMS", "TestInvalidInputLeavesNoCredential",
        ),
        "cmd/aiplex-broker": (
            "TestBrokerPrivateEdgeMTLS", "TestLargeChunkedResponseOverUnixpacket",
        ),
        "pkg/processproof": (
            "TestEnrollmentTrustAndLifetime", "TestEgressJSONWireBinding",
        ),
        "pkg/processproof/agentkey": (
            "TestAgentSignsOnceWithEnrolledKey", "TestAgentTimeoutAndCancellation",
        ),
        "pkg/processproof/broker": ("TestPinnedRouteAndStreaming",),
        "pkg/processproof/gcp": ("TestIssueWithCloudKMS",),
        "pkg/processproof/linuxpeer": ("TestSendRejectsOversizedChallengeAndRequest",),
    },
    "fleet.rollout": {
        "pkg/mdm": ("TestFleetEnrollmentUpgradeRollbackAndDrift",),
        "pkg/fleet": (
            "TestDeriveDeviceStates", "TestRollbackGateEmptyRingsNotMet",
        ),
        "internal/api": (
            "TestFleetRecreateDuringClaimCleanupWithFewerRings",
            "TestFleetRecreateDuringClaimCleanup", "TestFleetConcurrentResumeObservesPause",
            "TestFleetCreateRetryStopsAtLaterRevision",
            "TestFleetLostActivationReplyAfterRingRetirement",
            "TestFleetDriftFollowsActualReceiptsAndRolloutDirection",
            "TestFleetConcurrentReceiptsOneDevice", "TestFleetReceiptContentionBound",
        ),
    },
    "sandbox.release": {
        "internal/sandboxplex": (
            "TestReceiptReplayAfterLostReplyAndClockSkew", "TestNoRefundWhenReceiptCannotCommit",
            "TestSQLiteRecoveryAndFinalSlot", "TestSQLiteRecoveryAndFinalMiB",
            "TestPinnedReservationRacesParentRenewal",
        ),
        "internal/apiserver": ("TestSandboxSchedulerContract",),
    },
    "task.verification": {
        "internal/mcpclient": ("TestTaskRefusalPreservesStatusAndRedactsProvider",),
        "pkg/quotaplex": (
            "TestTaskBudgetRequiresTwoFiniteAllowances", "TestTaskBudgetReservesVerificationAcrossEngines",
            "TestTaskSnapshotTracksDecisionsAndDebt", "TestTaskSnapshotRejectsMismatchedRecords",
        ),
        "internal/registry/sqlstore": ("TestSQLiteTaskVerificationReserve",),
        "pkg/mcpcode": (
            "TestTaskContractPinsOnlyDependencies", "TestTaskChecksBothProgramsBeforeDispatch",
            "TestTaskRequiresFreshEvidence", "TestTaskPhaseLimitsAndFailures", "TestTaskSpecMoney",
        ),
        "internal/api": (
            "TestMCPTaskConcurrentReplayAndOwnerScope", "TestMCPTaskRequiresVerifiedPath",
            "TestMCPTaskInterruptedOwnerCannotReopen", "TestMCPTaskDispatchUsesOneAdmissionPerRead",
            "TestMCPTaskDispatchStopsBeforeUntrackedRead", "TestMCPTaskDispatchDoesNotRetryLostReply",
            "TestMCPTaskDispatchRequiresCompleteResult", "TestMCPTaskChecksCredentialAgainBeforeVerification",
        ),
        "cmd/aiplex-cli": (
            "TestMCPTaskInvalidInputStaysOffline", "TestMCPTaskReceiptAndExitStatus",
            "TestMCPTaskNeverDowngradesOrReplays",
        ),
    },
    "quota.capacity": {
        "internal/api": ("TestQuotaHostAdmissionSnapshotIsolation",),
        "internal/apiserver": ("TestQuotaScheduledFlowPrecedenceAndOverlap",),
        "internal/registry/sqlstore": ("TestQuotaLaneKeepsOrderAndBoundsBatches", "TestQuotaLanesDoNotWaitForAnotherTenant"),
        "pkg/accounting": ("TestFinishSaysWhoEndedTheCall",),
        "pkg/toolexec": ("TestLeaseHearsWhoEndedTheCall",),
        "pkg/budgets": (
            "TestScopeKeyUsesVerifiedModel", "TestCounterScopeValidationDrawsAndTreeConsistency",
        ),
        "pkg/quotaplex": (
            "TestEngineAdmissionChecksAreAtomicAndRatesAreNotRefunded",
            "TestBoundAdmissionControllerRejectsCrossTenantDecision",
            "TestBudgetDrawSharedCounterAcrossTierUpgradeAndPrincipalIsolation",
            "TestDrawTokensSumMetersAndDenyNamesBudget",
            "TestRateRetryWaitsForEveryMatchingBucket",
            "TestCalendarPeriodsPreserveCivilBoundariesAcrossDST",
            "TestLoanExpiryAndLateAbortCannotReviveExpiredCredit",
            "TestSharedConcurrencyConcurrentCompletionReleasesOnce",
            "TestCallEndedByTheProviderGivesItsPlaceBackOnce", "TestCallGivenUpHereKeepsItsPlace",
            "TestLateReportOfAnEndedCallGivesItsPlaceBack", "TestEndedCallsShareAPlace",
            "TestLastNestedCallGivesThePlaceOfAnEndedCallBack", "TestPlacesAreTakenByCallsThatMayRun",
            "TestRecoveryGivesAPlaceBackThatAnEarlierReleaseKept",
            "TestAtomicSchedulerQuotaDenialDoesNotSpendFairnessOrPoolCredits",
            "TestFairQueueUsesWeightsForServiceRatherThanRequestCount",
        ),
    },
    "rate.caller": {
        "internal/api": (
            "TestRateLimitHoldsAcrossReplicas", "TestRateLimitHoldsWithoutTheSharedCounter",
            "TestRateLimitSharedCounterCannotLoosenTheLimit", "TestRateLimitTracksABoundedNumberOfCallers",
            "TestRateLimitLeavesOutCallbacksSettlementsAndSignIn",
        ),
        "internal/apiserver": ("TestARequestOverTheRateLimitReachesNoStore",),
        "internal/registry/sqlstore": ("TestSQLiteCallerRateLimitHoldsAcrossReplicas",),
    },
    "recovery.settlement": {
        "pkg/quotaplex": (
            "TestRecoveryResolverTakeoverFencesStaleEvidence",
            "TestRecoveryAttemptRequiresMatchingTerminalIndex",
            "TestUnpricedWorkerRestartAcrossUpgrade",
            "TestRecoveryTimesStartAfterStorageWait",
            "TestCompleteTerminalKeepsEvidenceWhenItCannotSettle",
            "TestTerminalSettlementSurvivesALostCommitReply",
            "TestCallsOfALostReplicaBecomeUnknown", "TestLateReportReplacesAnAssumption",
        ),
        "pkg/accounting": (
            "TestAccountingLostDispatchAcknowledgementRetainsExposure",
            "TestAccountingTerminalOutboxRetryAndReplayDoNotDoubleCharge",
            "TestStoreLearnsLaterHowACallEnded",
        ),
        "internal/apiserver": ("TestCallsThatEndDuringAnOutageAreBooked",),
        "internal/registry/sqlstore": (
            "TestSQLiteResilience", "TestSQLiteQuotaReplay",
            "TestSQLiteLegacyBaselineUpgrade", "TestSQLiteMigrationRollbackAndRetry",
            "TestSQLiteResolverRecoveryAfterPartialEnqueue",
        ),
    },
    "capacity.lanes": {
        "internal/apiserver": (
            "TestEveryRouteRunsInItsLane", "TestCallerShareLeavesRoomForOthers",
            "TestUnfinishedBodiesOfOneCallerBlockNobodyElse", "TestRunningCallsLeaveRoomForTheirSettlements",
            "TestOpenBodiesShareTheLimit", "TestOpenBodiesCountForGatewayCallsOnly",
            "TestBodiesThatDoNotFitAreRefused", "TestRefusalWaitsOnlyForABodyThatComes",
        ),
        "internal/api": ("TestBodyWaitAnswers408ForAStalledBody", "TestBodyWaitAllowsSlowUploads"),
    },
    "capacity.fetch": {
        "pkg/flight": (
            "TestFetchBelongsToAllItsCallers", "TestFetchEndsAfterItsLimit",
            "TestNothingIsFetchedThatArrivedMeanwhile", "TestPanicInAFetchIsAnError", "TestForget",
        ),
        "internal/api": (
            "TestCallerThatLeavesDoesNotEndTheReadOfOthers", "TestDiscountEditIsSeenBesideARunningRead",
        ),
        "pkg/toolcredential": ("TestOneRequestPerExpiredCredential",),
        "cmd/aiplex-cli": ("TestProxyTokenCacheFetchesOncePerExpiry",),
    },
    "recovery.copy": {
        "internal/registry/sqlstore": (
            "TestMigrateStoreRefusalsLeaveTheTargetAlone", "TestMigrateStoreFullAndConfigScope",
            "TestEveryQuotaKindIsADecisionOrLeftBehind", "TestMigrateStoreConfigScopeCarriesQuotaDecisions",
        ),
        "internal/apiserver": ("TestExportBundleAccountsForEverythingStored",),
        "cmd/aiplex-cli": (
            "TestExportNamesWhatTheBundleHoldsAndWhatNot", "TestInterruptedImportLeavesTheAccessPointClosed",
        ),
    },
    "recovery.configuration": {
        "cmd/aiplex-cli": (
            "TestYAMLExportPreservesJSONTypesAndOrder", "TestApplyRetainsFullWidthYAMLRevision",
            "TestListWatchStopsOnCancellation",
            "TestListWatchStopsOnClosedOutput",
        ),
        "internal/registry": (
            "TestConfigurationDependencyGenerationRejectsValidationRaces",
            "TestConfigurationConcurrentCASHasOneWinner",
            "TestFirestoreQuotaTransactionsStageWritesAndRetryFreshState",
        ),
        "internal/registry/sqlstore": ("TestSQLiteConfigurationOverflowAndLegacyCreateOnly",),
        "pkg/resources": ("TestResourcePagesAreScopedOrderedAndTombstoneSafe",),
        "pkg/pagination": (
            "TestWalkRejectsCyclesBeforeVisitingDuplicatePage", "TestWalkBudgetsAndCancellation",
        ),
    },
    "recovery.modules": {
        "pkg/modules": (
            "TestFailedConsumerCleanupRetainsTransitiveDependencies",
            "TestReadinessSlowModuleDoesNotDisableIndependentHealthyModule",
            "TestReadinessRequiredDependenciesPropagateWithoutDisablingOptionalConsumers",
        ),
        "internal/apiserver": (
            "TestDrainOnShutdownRefusesNewAdmissionsAndFinishesInFlightCall",
            "TestDrainTimeoutExitsNonZeroAndLogsOpenAttempts",
            "TestExternalModuleStartupAndReadiness",
            "TestQuotaStartupLifecycleOwnsWorkerBeyondStartupDeadline",
            "TestServerClosesWithinOneDeadline",
        ),
        "internal/models": ("TestRuntimeValidate_TapeRequiresDurable",),
        "pkg/capability": ("TestRoundTripSubresourcesAndVersions",),
    },
    "deployment.apply": {
        "pkg/deployment": (
            "TestExecutionNeedsExactApprovalAndJournalPreventsReplay",
            "TestUnknownOutcomeIsJournaledAndNeverReexecuted", "TestPlanOnlyAnvilDeployNeverClaimsApplied",
        ),
        "internal/deploy": (
            "TestCanceledApplyPersistsFailureAndCleanupInventory",
            "TestFailedCleanupDoesNotReportTermination", "TestDeployPersistenceFailureDoesNotPublishSuccess",
        ),
    },
    "governance.apply": {
        "pkg/governance": (
            "TestConcurrentApplyClaimsOneExternalAction", "TestReceiptPersistenceFailurePreservesNoReplay",
            "TestApplyFeatureGatesAndProviderDrift",
        ),
        "pkg/governance/aws": ("TestWorkloadLifecycleNativeContracts",),
        "pkg/governance/entra": (
            "TestApprovedSidecarOBOValidatesTenantUserAndBlueprintBeforeExchange",
        ),
        "pkg/governance/google": ("TestRegistryStaleFingerprintDoesNotWrite",),
        "pkg/nativeapi": ("TestClientNeverFollowsRedirectsOrRetries",),
    },
    "audit.record": {
        "internal/api": (
            "TestAuditLogWaitsForTheEventsOfChangesOnly", "TestAuditRecordsAMutationWhoseCallerLeft",
            "TestAuditWriterStoresTogetherWhatWaits", "TestAuditWriterKeepsEventsWhileTheStoreIsAway",
            "TestAuditWriterDropsOnlyTheEventThatIsRejected", "TestAuditWriterBoundsItsBacklog",
        ),
    },
    "audit.export": {
        "pkg/audit": ("TestExportNDJSONStatusTrailersAndFailures",),
        "pkg/receipts": (
            "TestVerifyNDJSONAuditStreamValidAndTamperDetection", "TestTopUpDecisionReceiptSignAndVerify",
        ),
        "internal/registry/sqlstore": (
            "TestSQLiteAuditConcurrentAppendsPreserveContiguousChain",
            "TestSQLiteAuditLegacyRowsUpgradeCoexistsWithChainedAppends",
        ),
    },
    "usage.reconcile": {
        "pkg/pricecatalog": (
            "TestResolveContractDiscount", "TestImportedPriceLeavesTwelveHourWritesUnknown",
        ),
        "pkg/pricecatalog/gen": ("TestConflictingDuplicatesAreLeftOutAndOutputIsDeterministic",),
        "pkg/pricecatalog/genmodelsdev": ("TestExactNumberRefusesInexactLiterals",),
        "pkg/pricesync": (
            "TestSyncPlansExactContractPricesAndListsTheRest", "TestMoneyAndRationalConversionIsExact",
        ),
        "pkg/billingreconcile": ("TestCompare", "TestCompareNet"),
        "pkg/roster": ("TestSeatValidationAndActiveWindows",),
        "pkg/usageledger": (
            "TestSummaryKeepsUnknownDistinctAndSumsExactly",
            "TestBackfillNeverTouchesReportedOrSettledCosts",
        ),
        "internal/api": (
            "TestFinOpsManagedUsageCaptureDiscountsAndUnknownCost",
            "TestFinOpsExportCSVJSONLNeutralizationTruncationAndSeats",
            "TestUsageSummaryIncludeZeroUsageSeats",
        ),
    },
    "routing.simulate": {
        "internal/api": (
            "TestSimulationAgreesWithAdmission", "TestSimulationAgreesWithRouteFailover",
            "TestAdmissionRefusesOnlyWhereSimulationsLook",
        ),
    },
    "alerts.delivery": {
        "pkg/alerts": (
            "TestConditionsReachAWebhookOnceForAllReplicasAndRestarts",
            "TestConditionsRefusedAlertsAreOfferedUntilTheReceiverIsFixed",
            "TestConditionsDeadReplicaIsReplacedAndTheAlertStays",
            "TestConditionsAttemptsShareAnAlertAndOccurrencesDoNot", "TestConditionsRecreatedWebhookGetsWhatStands",
            "TestDispatcherReadsTheWebhookBeforeEveryAttempt",
            "TestDispatcherRetriesUntilAcceptedWithOneEventID", "TestDispatcherDoesNotRepeatARefusalAndLogsIt",
            "TestDispatcherSlowWebhookDelaysOnlyItself", "TestDispatcherLogsNeverHoldTheURLOrTheSecret",
        ),
        "internal/api": ("TestAWorseQuotaStateIsAnotherAlert",),
    },
    "observability.signals": {
        "pkg/otlpingest": (
            "TestOTLPMissingTokensRemainNil", "TestMapMetricsProductivityMetricsAndMetadataOnly",
        ),
        "pkg/telemetry": (
            "TestAgentExchangeTokensAreCountedOnlyWhenKnown", "TestOTLPAndTagCountersAreBounded",
        ),
        "pkg/alerts": (
            "TestGovernanceEventsAndContentFreeValidation",
            "TestDeduplicatingSinkWindowBoundsAndConcurrency", "TestWebhookValidationAndDelivery",
        ),
        "pkg/errorcode": ("TestRefuseKeepsHTTPErrorBody",),
    },
}


# Each wrapper is covered at the boundary that actually makes the decision.
# Mapping a whole consumer package to a wrapper would overstate coverage.
CONSUMERS = {
    "cmd/aiplex-api": ("recovery.modules", "internal/apiserver"),
    "console": ("onboarding.team", "cmd/aiplex-cli"),
    "internal/exportbundle": ("recovery.copy", "internal/apiserver"),
    "pkg/sandboxplex": ("sandbox.release", "internal/apiserver"),
    "internal/registry/sqlstore/internal/postgresqueries": ("quota.capacity", "internal/registry/sqlstore"),
    "internal/registry/sqlstore/internal/sqlitequeries": ("recovery.settlement", "internal/registry/sqlstore"),
}

# References to independent checks. Validating their presence does not run them.
# A missing CI job is an explicit gap with an action for the deployment owner.
BOUNDARIES = {
    "console": ("budget.grant", "console", "console/src/__tests__/budgetAdjustments.test.tsx"),
    "cmd/aiplex-cli/voice": ("voice.session", "sdk-contracts", "tools/voice/audio.test.mjs"),
    "pkg/mdm": ("voice.native", "workstation-enrollment", "pkg/mdm/voice_test.go"),
    "pkg/cliconfig": ("onboarding.context", "workstation-enrollment", "pkg/cliconfig/config_test.go"),
    "authz": ("policy.decision", "authz", "authz/tests/scope_vectors.rs"),
    "policies": ("policy.decision", "opa", "policies/aiplex_authz_test.rego"),
    "schemas": ("recovery.configuration", "contracts", "schemas/check.py"),
    "contracts/skill-bundle-digest": ("catalog.publish", "test", "pkg/skillsplex/contract_vectors_test.go"),
    "formal/stateright": ("quota.capacity", "stateright", "formal/stateright/src/linearizability.rs"),
    "sdk/python": ("budget.refusal", "sdk-contracts", "sdk/python/tests/test_error_fixture.py"),
    "sdk/typescript": ("budget.refusal", "sdk-contracts", "sdk/typescript/test/errors.test.ts"),
    "sdk/aiplex": ("budget.refusal", "test", "sdk/aiplex/error_fixture_test.go"),
    "schemas/control-plane": ("budget.refusal", "sdk-contracts", "tools/qualification/cross_client.py"),
    "integrations/claude-code": ("onboarding.files", "test", "cmd/aiplex-cli/integrations_test.go"),
    "integrations/gemini-cli": ("onboarding.files", "test", "cmd/aiplex-cli/integrations_test.go"),
    "integrations/chrome-enterprise": ("fleet.rollout", None, "Run policy_bridge.test.mjs and verify a managed browser."),
    "deploy/helm": ("deployment.apply", "helm", "tools/qualification/kind-api.sh"),
    "deploy/terraform": ("onboarding.team", "test", "internal/gcpsetup/terraform_test.go"),
    "deploy/iam": ("onboarding.team", "test", "internal/gcpsetup/terraform_test.go"),
    "deploy/k8s": ("recovery.modules", "test", "tests/deploy_drain_test.go"),
    "deploy/observability": ("observability.signals", "test", "tests/prometheus_rules_test.go"),
    "deploy/ory": ("identity.federation", None, "Verify sign-in and revocation with the deployed issuer."),
    "deploy/cloudbuild": ("deployment.apply", None, "Verify the actual build and its published image digest."),
    "deploy/ci-tools": ("deployment.apply", None, "Verify the runner image before using it in a build."),
    "docs-site": ("onboarding.context", "docs-site", "docs-site/scripts/gen-cli-reference.mjs"),
    "install.sh": ("onboarding.files", "release-config", "tools/test_packaging.py"),
    "setup.sh": ("onboarding.team", None, "Check setup on a fresh workstation."),
    "docker-compose.yml": ("onboarding.team", None, "Verify the selected services can start and recover."),
    "internal/registry/sqlstore": ("quota.capacity", "sql-contracts", "internal/registry/sqlstore/quota_contention_test.go"),
    "internal/registry": ("recovery.settlement", "firestore", "internal/registry/quota_emulator_integration_test.go"),
    "pkg/envoylite": ("edge.forward", "envoy-ingress", "pkg/envoylite/proxy_integration_test.go"),
    "deploy/helm/aiplex": ("edge.forward", "istio", "tools/qualification/istio/check.sh"),
    "tests/e2e": ("recovery.configuration", "sdk-contracts", "tools/qualification/version-skew.sh"),
}


def production_packages():
    # Inspect source, including build-tagged files, without Go or network access.
    # Do not assume a newly introduced runtime package lives under pkg/.
    excluded = {"tests", "tools", "examples", "brand", "docs", "docs-site", "bin", "build", "dist",
                "internal/testutil", "authz/target", "console/dist", "console/build", "formal/stateright/target"}
    for directory, children, files in os.walk(ROOT):
        relative = os.path.relpath(directory, ROOT).replace(os.sep, "/")
        prefix = "" if relative == "." else relative + "/"
        children[:] = [d for d in children if not d.startswith((".", "_"))
                       and d not in {"node_modules", "testdata", "vendor"} and prefix + d not in excluded]
        if any(f.endswith(".go") and not f.endswith("_test.go") for f in files):
            yield relative


def requirements(docs):
    section = docs.partition("## Product requirements\n")[2].split("\n## ", 1)[0]
    result, owners = {}, {}
    for line in section.splitlines():
        if not line.startswith("| `"):
            continue
        key, outcome, failure, refs = (value.strip() for value in line.strip("|").split("|"))
        key = key.strip("`")
        ids = [value.strip().strip("`") for value in refs.split(",")]
        if not all((key, outcome, failure)) or key in result:
            raise ValueError(f"empty or duplicate requirement {key}")
        for name in ids:
            if name not in CONTRACTS or name in owners:
                raise ValueError(f"unknown or duplicate contract {name} in requirement {key}")
            owners[name] = key
        result[key] = {"outcome": outcome, "failure": failure, "contracts": ids}
    if missing := sorted(CONTRACTS.keys() - owners.keys()):
        raise ValueError(f"contracts without a product requirement: {missing}")
    return result


def boundary_checks():
    workflow = (ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8").partition("\njobs:\n")[2]
    jobs = set(re.findall(r"^  ([a-z0-9-]+):$", workflow, re.MULTILINE))
    for area in ("sdk", "deploy", "integrations", "contracts", "formal"):
        for path in (ROOT / area).iterdir():
            if path.is_dir() and not path.name.startswith((".", "_")) and path.relative_to(ROOT).as_posix() not in BOUNDARIES:
                raise ValueError(f"unmapped boundary {area}/{path.name}")
    result = {}
    for area, (contract, job, proof) in BOUNDARIES.items():
        if contract not in CONTRACTS or not (ROOT / area).exists() or not proof:
            raise ValueError(f"invalid boundary mapping for {area}")
        if job and (job not in jobs or not (ROOT / proof).is_file()):
            raise ValueError(f"missing CI job or witness for {area}: {job} {proof}")
        result[area] = {"contract": contract, "ci_job": job, "witness" if job else "unverified": proof}
    return result


def trace(packages):
    docs = (ROOT / "docs/behavior-contracts.md").read_text(encoding="utf-8")
    titles = re.findall(r"^### `([^`]+)` (.+)$", docs, re.MULTILINE)
    if sorted(name for name, _ in titles) != sorted(CONTRACTS):
        raise ValueError("each documented contract must have exactly one evidence group")
    goals = requirements(docs)
    production = set(production_packages())
    if stale := sorted(CONSUMERS.keys() - production):
        raise ValueError(f"stale consumer mappings: {stale}")
    for package, (name, consumer) in CONSUMERS.items():
        if consumer not in CONTRACTS.get(name, {}):
            raise ValueError(f"{package}: missing witness in {consumer} for {name}")
    required = production - CONSUMERS.keys()
    if required != packages.keys():
        raise ValueError(f"uncovered packages {sorted(required - packages.keys())}, "
                         f"stale packages {sorted(packages.keys() - required)}")
    faults = {}
    for case in mutate.CASES:
        outcomes = packages.get(case.package, {}).get(case.test)
        if not outcomes or case.name in faults:
            raise ValueError(f"mutation {case.name} needs a unique contract witness: {case.package}.{case.test}")
        faults[case.name] = {"contracts": outcomes, "package": case.package, "test": case.test}
    if not enterprise.JOURNEYS or tuple(enterprise.JOURNEYS) != enterprise.STACK:
        raise ValueError("release runner and journey inventory disagree")
    for test, contracts in enterprise.JOURNEYS.items():
        if not contracts or set(contracts) - CONTRACTS.keys() or len(set(contracts)) != len(contracts):
            raise ValueError(f"missing or invalid contract for release journey {test}")
    for key, goal in goals.items():
        labels = set(goal["contracts"])
        goal["journeys"] = [test for test, ids in enterprise.JOURNEYS.items() if labels.intersection(ids)]
        goal["mutations"] = [case for case, fault in faults.items() if labels.intersection(fault["contracts"])]
        if not goal["journeys"] or not goal["mutations"]:
            raise ValueError(f"{key}: each product requirement needs a release journey and a targeted mutation")
    return {
        "evidence": "plan-only", "requirements": goals,
        "contracts": {name: {"title": title, "tests": CONTRACTS[name]} for name, title in titles},
        "consumers": {p: {"contract": name, "tested_in": pkg} for p, (name, pkg) in CONSUMERS.items()},
        "mutations": faults, "release_journeys": enterprise.JOURNEYS, "boundaries": boundary_checks(),
    }


def plan(*, report=False):
    packages = defaultdict(dict)
    for outcome, checks in CONTRACTS.items():
        if not checks:
            raise ValueError(f"documented contract {outcome} has no evidence")
        for package, tests in checks.items():
            if not tests or len(set(tests)) != len(tests):
                raise ValueError(f"{outcome}: empty or duplicate checks for {package}")
            for test in tests:
                packages[package].setdefault(test, []).append(outcome)
    mapping = trace(packages)
    return mapping if report else packages


def verify_packages(events, packages):
    # The same test name can legitimately occur in two packages. A pass in
    # one cannot satisfy a missing check in the other.
    grouped = defaultdict(list)
    for event in events:
        grouped[event.get("Package")].append(event)
    failures = []
    for package, tests in packages.items():
        records = grouped.pop("github.com/vamsiramakrishnan/aiplex/" + package, [])
        try:
            verify(records, tests)
            if sum(not e.get("Test") and e["Action"] == "pass" for e in records) != 1:
                raise ValueError("expected one completed package")
        except ValueError as exc:
            outcomes = sorted({label for labels in tests.values() for label in labels})
            detail = "".join(e.get("Output", "") for e in records)[-2400:]
            failures.append(f"{package} ({', '.join(outcomes)}): {exc}\n{detail}")
    if grouped:
        output = "".join(e.get("Output", "") for group in grouped.values() for e in group)
        failures.append(f"unexpected package events {list(grouped)}\n{output[-3000:]}")
    if failures:
        raise ValueError("\n".join(failures))


def main():
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--trace", action="store_true", help="print the validated requirement and evidence plan as JSON without running tests")
    args = parser.parse_args()
    try:
        if args.trace:
            print(json.dumps(plan(report=True), indent=2))
            return 0
        packages = plan()
    except (OSError, ValueError) as exc:
        print(f"Invalid behavior plan: {exc}", file=sys.stderr)
        return 1
    names = sorted({test for tests in packages.values() for test in tests})
    selector = "^(" + "|".join(names) + ")$"
    # One build graph lets Go share dependencies and schedule independent tests.
    command = ["go", "test", "-json", "-count=1", "-mod=readonly", "-timeout=6m",
               "-run", selector, *("./" + name for name in sorted(packages))]
    result = subprocess.run(command, cwd=ROOT, env=local_env(), capture_output=True, text=True, timeout=540)
    try:
        verify_packages((json.loads(line) for line in result.stdout.splitlines()), packages)
        result.check_returncode()
    except (ValueError, subprocess.CalledProcessError) as exc:
        print(result.stderr[-3000:], str(exc)[:16000], file=sys.stderr)
        return 1
    print(f"PASS {len(CONTRACTS)} contracts, {len(packages)} packages, "
          f"{sum(map(len, packages.values()))} required tests")
    return 0


if __name__ == "__main__":
    sys.exit(main())
