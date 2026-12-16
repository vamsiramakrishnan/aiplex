"""Run the required evidence for each user outcome in docs/behavior-contracts.md."""

from collections import defaultdict
import json
import subprocess
import sys

from enterprise import ROOT, local_env, verify


# Each outcome needs a witness at the boundary where the decision is made.
# Group by package at execution time so the gateway builds only once.
CONTRACTS = {
    "voice.native": {
        "pkg/mdm": ("TestHubVoiceSettings", "TestHubVoiceRedaction"),
        "cmd/aiplex-cli": ("TestDoctorNativeVoiceOffline", "TestMDMExportPreservesActivationStepsAndRoutingBoundary"),
        "pkg/clientplex": ("TestCloudCodePAProtocolAndAntigravityDelegatedOAuth",),
        "internal/harness": ("TestAntigravityWriteReportsMCPOnlyBeforeAnyDiff",),
    },
    "voice.session": {
        "cmd/aiplex-cli": (
            "TestVoicePinnedModel", "TestVoicePrivatePage", "TestVoicePromptRequiresReview",
            "TestVoiceTurnOrdering", "TestVoiceDisconnectStopsUpstream", "TestVoiceRefusal",
            "TestVoiceContinuousDictation", "TestVoiceCancelDuringGatewayUpgrade",
            "TestVoiceSetupAndAudio", "TestVoiceReplyEvents", "TestVoiceReplyRefusesInvalidFrames",
        ),
        "pkg/modelapi": ("TestGeminiLiveFrameAccounting", "TestRealtimeBinaryMessagesRemainOpaque"),
    },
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
    "session.recovery": {
        "pkg/identityplex": ("TestOAuthRefreshUsesGuardedReadOnlyBeforeExchange",),
        "internal/connections": (
            "TestOAuthVaultBlocksRefreshUntilCleanupRecovers",
            "TestOAuthVaultRefreshChecksOnlyBoundSessions",
            "TestOAuthVaultRepeatedSignOutAcceptsScheduledPredecessor",
        ),
        "internal/secrets": (
            "TestSessionRepairPinsCommittedSuccessor",
            "TestSessionReconcileUpgradeAndRestart",
            "TestSessionReconcileFrequentRefreshCannotMaskBacklog",
            "TestSessionReconcileRejectsAmbiguousHistory",
            "TestSessionReconcilePendingAndUncertainWrites",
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
    "onboarding.context": {
        "cmd/aiplex-cli": (
            "TestOnboardingContextOverrideLastsOneCommand",
            "TestOnboardingKeepsSelectedContext", "TestConnectRejectsStaleSelectionAcrossActions",
            "TestConnectDiscoveryPreservesOneShotContextAndDoesNotRefresh",
        ),
        "internal/cliconfig": ("TestEnterpriseConfigFallback",),
        "pkg/cliconfig": (
            "TestContextChangesUnderOneCommandOverride",
            "TestReplacePrivateFileRepairsPermissionsAndCleansFailedWrites",
        ),
        "pkg/identitydiscover": ("TestDiscoverGoogleIAPAndOIDC",),
    },
    "onboarding.files": {
        "internal/harness": (
            "TestConnectInterruptedUndoAndRetry", "TestConnectCorruptBackupCannotReplaceClientSettings",
            "TestConnectPreflightIncludesUnchangedFiles", "TestConnectV150BackupUpgrade",
            "TestConnectUndoCannotSkipDamagedLatestBackup",
            "TestApplyRefusesStalePreviewBeforeWritingAnyFile", "TestApplyUndoRefusesFileEditedAfterPreview",
            "TestAntigravityWritesOnlyTheStdioServerAndKeepsOtherServers",
            "TestTelemetryToAIPlexNeverWritesTheTokenToAFile",
        ),
        "internal/harness/fragment": ("TestGeminiCLISettings",),
        "pkg/harnessfragment": (
            "TestClaudeCodeSettingsKeyOrderAndHelper", "TestExportLinePreservesLiteralValues",
        ),
        "pkg/clientplex": ("TestClaudeGatewayServerUsesADCAndSecretReferences",),
    },
    "onboarding.team": {
        "internal/orgconfig": (
            "TestStarterYAMLValidatesAndRendersMultiTenantBranchyard",
            "TestValidateRejectsCrossTenantCollisionsAndInvalidFields",
        ),
        "internal/devstack": (
            "TestSeedRestartPreservesUserSettings", "TestSeedRestartRejectsIncompatibleModelSurface",
        ),
        "internal/gcpsetup": (
            "TestDeployGrantsNoBroadRoles", "TestDeployGuardDetectsViolations",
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
        "pkg/policy": (
            "TestSnapshotsImmutableAndTenantIsolated", "TestConcurrentPublishCAS",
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
        ),
        "internal/api": (
            "TestHookPolicyDryRunNeverRecords", "TestRoutedModelRunsRequestHooksOnce",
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
    "catalog.publish": {
        "pkg/agentplex": ("TestAgentPlexDelegateConnectionAuthzTransitiveCyclesAndFork",),
        "pkg/skillsplex": (
            "TestServiceLifecycleImmutabilitySharingForkAndLargeBundle",
            "TestConcurrentPublishVersionRaceSafety",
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
    "workspace.evidence": {
        "pkg/memplex": (
            "TestNamespaceLifecycleDefaultsValidationCASAndCleanup",
            "TestEntryKeysHooksDigestCapacityTTLAndConcurrency",
            "TestZeroExistenceOracleSharingACLsAndDelegationGuards",
        ),
        "pkg/attestation": (
            "TestUnsignedPostureSubmissionStaysUnverified", "TestCrossTenantIsolationAndVisibilityFilters",
        ),
        "internal/api": ("TestRunsList_HasUnknownEffectsFilter",),
    },
    "routing.retry": {
        "internal/api": (
            "TestRoutedModelCache", "TestRoutedModelNeverRetriesServerErrorsByDefault",
            "TestRoutedModelNeverRetriesAfterFirstStreamedByte",
            "TestRoutedModelOversizedOverloadPreservesRetryHint",
            "TestRoutedModelSkipsBackendsTheCallerIsNotGranted", "TestRoutedModelHonoursRetryAfterCap",
        ),
        "pkg/routing": ("TestDefaultsRetryOnlyNotExecutedSignals", "TestDeliveryFailuresNeverReplay"),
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
        ),
        "pkg/providerlimits": (
            "TestHalfOpenAdmitsExactlyOneProbeUnderConcurrency", "TestUnansweredProbeIsReleasedOrExpires",
        ),
        "pkg/routing": ("TestAffinityInterrogateBreakerFailoverAndHalfOpenRecoveryWithFakeClock",),
    },
    "stream.completion": {
        "pkg/modelapi": (
            "TestStreamTerminalEvidence", "TestBedrockStreamTerminalEvidence",
            "TestMediaStreamTerminalEvidence", "TestSpeechOptionalSentinelPreserved",
        ),
        "pkg/modelapi/bridge": (
            "TestBridgeStopsAfterFailedDelivery",
            "TestBridgeUnaryAndSSEStreamingResponsesAndErrorPassthrough",
            "TestAnthropicUsageCacheCreationTTLSumUnaryAndStream",
        ),
        "pkg/execution": (
            "TestResultRejectsContradictoryEvidence", "TestResultPreservesOrthogonalEvidence",
        ),
    },
    "stream.disconnect": {
        "internal/api": (
            "TestBridgeTerminalDeliveryFailurePreservesUsage",
            "TestBridgeAbortedStreamWithDoneWithholdsTranslation",
        ),
        "pkg/modelapi": ("TestStreamBackpressureAndDisconnect",),
        "pkg/execution": (
            "TestRunCleanupPreservesClaimBoundaryAfterCancellation",
            "TestRunFailedTerminalAcknowledgementIsNotReplacedByCleanup",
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
    "quota.capacity": {
        "pkg/budgets": (
            "TestScopeKeyUsesVerifiedModel", "TestCounterScopeValidationDrawsAndTreeConsistency",
        ),
        "pkg/quotaplex": (
            "TestEngineAdmissionChecksAreAtomicAndRatesAreNotRefunded",
            "TestRateRetryWaitsForEveryMatchingBucket",
            "TestCalendarPeriodsPreserveCivilBoundariesAcrossDST",
            "TestLoanExpiryAndLateAbortCannotReviveExpiredCredit",
            "TestSharedConcurrencyConcurrentCompletionReleasesOnce",
            "TestAtomicSchedulerQuotaDenialDoesNotSpendFairnessOrPoolCredits",
            "TestFairQueueUsesWeightsForServiceRatherThanRequestCount",
        ),
    },
    "recovery.settlement": {
        "pkg/quotaplex": (
            "TestRecoveryResolverTakeoverFencesStaleEvidence",
            "TestRecoveryAttemptRequiresMatchingTerminalIndex",
            "TestUnpricedWorkerRestartAcrossUpgrade",
            "TestRecoveryLeasesStartAfterStorageWait",
        ),
        "pkg/accounting": (
            "TestAccountingLostDispatchAcknowledgementRetainsExposure",
            "TestAccountingTerminalOutboxRetryAndReplayDoNotDoubleCharge",
        ),
        "internal/registry/sqlstore": (
            "TestSQLiteResilience", "TestSQLiteQuotaReplay",
            "TestSQLiteLegacyBaselineUpgrade", "TestSQLiteMigrationRollbackAndRetry",
            "TestSQLiteResolverRecoveryAfterPartialEnqueue",
        ),
    },
    "recovery.configuration": {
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
            "TestExternalModuleStartupAndReadiness",
            "TestQuotaStartupLifecycleOwnsWorkerBeyondStartupDeadline",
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


# These packages contain an entry point, generated SQL or wire types. Exercise
# them through the consumer that makes the decision, not a schema-only test.
CONSUMERS = {
    "cmd/aiplex-api": "internal/apiserver",
    "pkg/sandboxplex": "internal/sandboxplex",
    "internal/registry/sqlstore/internal/postgresqueries": "internal/registry/sqlstore",
    "internal/registry/sqlstore/internal/sqlitequeries": "internal/registry/sqlstore",
}


def production_packages():
    for directory in ("cmd", "internal", "pkg", "sdk/aiplex"):
        for path in (ROOT / directory).rglob("*.go"):
            relative = path.relative_to(ROOT)
            if not path.name.endswith("_test.go") and "testdata" not in relative.parts \
                    and relative.parts[:2] != ("internal", "testutil"):
                yield relative.parent.as_posix()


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
    required = {CONSUMERS.get(p, p) for p in production_packages()}
    if required != packages.keys():
        raise ValueError(f"uncovered packages {sorted(required - packages.keys())}, "
                         f"stale packages {sorted(packages.keys() - required)}")
    return packages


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
    packages = plan()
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
