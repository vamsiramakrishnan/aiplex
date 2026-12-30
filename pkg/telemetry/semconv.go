package telemetry

// Every span name, attribute key and metric name AIPlex emits is defined in
// this file, so a rename in the conventions is a one-file change.
//
// Sources, read on 2026-11-10:
//
//   - GenAI, MCP and agent conventions: github.com/open-telemetry/semantic-conventions-genai
//     at commit e6658f14c9d9ea0760825f029cb82e7673f48fab (2026-11-06), files
//     docs/gen-ai/client-inference.md, gen-ai-token-metrics.md, mcp.md,
//     client-invoke-agent.md and docs/registry/attributes/gen-ai.md. Status:
//     Development. Names have changed between releases (for example
//     gen_ai.client.token.usage was split into per-direction counters and
//     gen_ai.usage.cache_creation.input_tokens became
//     gen_ai.usage.cache_write.input_tokens) and may change again.
//   - HTTP, error and server attributes: OpenTelemetry semantic conventions
//     v1.45.0 (the version the GenAI documents link to). Status: Stable.
//
// Names under "aiplex." are AIPlex's own and are not part of any convention.
const (
	// SemconvGenAICommit identifies the GenAI conventions revision above.
	SemconvGenAICommit = "e6658f14c9d9ea0760825f029cb82e7673f48fab"
	// SemconvVersion is the core conventions version for HTTP and error names.
	SemconvVersion = "1.45.0"
	// InstrumentationName is the tracer and meter scope name.
	InstrumentationName = "github.com/vamsiramakrishnan/aiplex"
	// DefaultServiceName is service.name unless OTEL_SERVICE_NAME is set.
	DefaultServiceName = "aiplex-api"
)

// HTTP server (stable).
const (
	AttrHTTPRequestMethod      = "http.request.method"
	AttrHTTPRoute              = "http.route"
	AttrHTTPResponseStatusCode = "http.response.status_code"
	AttrErrorType              = "error.type"
	AttrServerAddress          = "server.address"
	AttrServerPort             = "server.port"

	MetricHTTPServerDuration = "http.server.request.duration"
)

// GenAI (Development).
const (
	AttrGenAIOperationName   = "gen_ai.operation.name"
	AttrGenAIProviderName    = "gen_ai.provider.name"
	AttrGenAIRequestModel    = "gen_ai.request.model"
	AttrGenAIRequestStream   = "gen_ai.request.stream"
	AttrGenAIResponseModel   = "gen_ai.response.model"
	AttrGenAIResponseTTFC    = "gen_ai.response.time_to_first_chunk"
	AttrGenAIToolName        = "gen_ai.tool.name"
	AttrGenAIUsageInput      = "gen_ai.usage.input_tokens"
	AttrGenAIUsageOutput     = "gen_ai.usage.output_tokens"
	AttrGenAIUsageCacheRead  = "gen_ai.usage.cache_read.input_tokens"
	AttrGenAIUsageCacheWrite = "gen_ai.usage.cache_write.input_tokens"
	AttrGenAIUsageReasoning  = "gen_ai.usage.reasoning.output_tokens"

	// Well-known gen_ai.operation.name values.
	OpChat            = "chat"
	OpGenerateContent = "generate_content"
	OpEmbeddings      = "embeddings"
	OpTextCompletion  = "text_completion"
	OpRealtime        = "realtime_inference"
	OpFetchResponse   = "fetch_response"
	OpExecuteTool     = "execute_tool"
	OpInvokeAgent     = "invoke_agent"
	OpInvokeSkill     = "invoke_skill"

	// Well-known gen_ai.provider.name values.
	ProviderOpenAI      = "openai"
	ProviderAnthropic   = "anthropic"
	ProviderAWSBedrock  = "aws.bedrock"
	ProviderAzureOpenAI = "azure.ai.openai"
	ProviderGCPGemini   = "gcp.gemini"
	ProviderGCPVertexAI = "gcp.vertex_ai"

	MetricGenAIInferenceDuration = "gen_ai.client.inference.duration"
	MetricGenAITimeToFirstChunk  = "gen_ai.client.inference.time_to_first_chunk"
	MetricGenAIInvokeAgentDur    = "gen_ai.client.invoke_agent.duration"
	MetricGenAIUsageInput        = "gen_ai.client.inference.usage.input_tokens"
	MetricGenAIUsageOutput       = "gen_ai.client.inference.usage.output_tokens"
	MetricGenAIUsageCacheRead    = "gen_ai.client.inference.usage.cache_read.input_tokens"
	MetricGenAIUsageCacheWrite   = "gen_ai.client.inference.usage.cache_write.input_tokens"
	MetricGenAIUsageReasoning    = "gen_ai.client.inference.usage.reasoning.output_tokens"
)

// MCP (Development). The client span name is "{mcp.method.name} {target}"
// where the target is gen_ai.tool.name when there is one.
const (
	AttrMCPMethodName = "mcp.method.name"
	AttrMCPSessionID  = "mcp.session.id"

	MetricMCPClientDuration = "mcp.client.operation.duration"
)

// AIPlex attributes.
const (
	AttrAccessPointID   = "aiplex.access_point.id"
	AttrCallerKind      = "aiplex.caller.kind"
	AttrPrincipalID     = "aiplex.principal.id"
	AttrActorID         = "aiplex.actor.id"
	AttrClientID        = "aiplex.client.id"
	AttrPlane           = "aiplex.plane"
	AttrResourceID      = "aiplex.resource.id"
	AttrResourceVersion = "aiplex.resource.version"
	AttrResourceDigest  = "aiplex.resource.digest"
	AttrSkillName       = "aiplex.skill.name"
	AttrOperation       = "aiplex.operation"
	AttrRequestID       = "aiplex.request.id"
	AttrStatus          = "aiplex.status"
	AttrQuotaAttemptID  = "aiplex.quota.attempt_id"
	AttrQuotaDecision   = "aiplex.quota.decision"
	AttrCostAmount      = "aiplex.cost.amount"
	AttrCostCurrency    = "aiplex.cost.currency"
	AttrCostBasis       = "aiplex.cost.basis"
	AttrUsageRecordID   = "aiplex.usage.record_id"
	AttrUsageBound      = "aiplex.usage.bound"
	AttrUsageTotal      = "aiplex.usage.total_tokens"
	AttrProviderNative  = "aiplex.provider"
	AttrStreaming       = "aiplex.streaming"
	// AttrResponseStatus is the HTTP status AIPlex answered the caller with
	// (not necessarily the upstream's status).
	AttrResponseStatus  = "aiplex.response.status_code"
	AttrSession         = "aiplex.session"
	QuotaDecisionAdmit  = "admitted"
	QuotaDecisionDenied = "denied"

	MetricCost                   = "aiplex.usage.cost"
	MetricUnknownCostRecords     = "aiplex.usage.unknown_cost"
	MetricUnknownUsage           = "aiplex.usage.unknown_usage"
	MetricUsageRecordWriteFailed = "aiplex.usage.record_write_failed"
	AttrWriteFailurePlane        = "plane"
	AttrWriteFailureReason       = "reason"
	MetricQuotaDenials           = "aiplex.quota.denials"
	MetricUpstreamErrors         = "aiplex.upstream.errors"
	MetricSkillsClientDuration   = "aiplex.skills.operation.duration"
)

// Harness telemetry received over OTLP and record labels. All names here are
// AIPlex's own (not part of any convention) except gen_ai.agent.id. Attributes
// are bounded enumerations; no principal, session, request or trace identifier
// is ever a metric attribute.
const (
	AttrAgentID = "gen_ai.agent.id"

	MetricOTLPIngest  = "aiplex.otlp.ingest"
	MetricTagRejected = "aiplex.usage.tags_rejected"

	AttrOTLPSignal  = "aiplex.otlp.signal"
	AttrOTLPOutcome = "aiplex.otlp.outcome"
	AttrHarness     = "aiplex.harness"
	AttrTagReason   = "aiplex.tag.reason"

	// OTLP ingest outcomes.
	OTLPRecorded      = "recorded"
	OTLPDuplicate     = "duplicate"
	OTLPRejected      = "rejected"
	OTLPDropped       = "dropped"
	OTLPForwarded     = "forwarded"
	OTLPForwardFailed = "forward_failed"
	OTLPRateLimited   = "rate_limited"
	OTLPTooLarge      = "too_large"
	OTLPMalformed     = "malformed"

	// Tag rejection reasons.
	TagNotAllowed = "not_allowed"
	TagInvalid    = "invalid"
	TagOverflow   = "overflow"
)

// Request hooks (AIPlex). Attributes and labels carry hook types,
// decisions, phases and rule identifiers only, never content.
const (
	// AttrHooksDecision is the most significant hook decision of the
	// exchange: deny, error, transform, allow or skipped.
	AttrHooksDecision = "aiplex.hooks.decision"
	// AttrHooksCount is the number of hook runs on the exchange.
	AttrHooksCount = "aiplex.hooks.count"
	// AttrHooksDeniedRule is the rule identifier of a denying hook.
	AttrHooksDeniedRule = "aiplex.hooks.denied_rule"
	// AttrHooksFailOpen is true when a fail_open hook failed and the
	// exchange continued without its decision.
	AttrHooksFailOpen = "aiplex.hooks.fail_open_used"
	// Metric labels: the hook type (redact, size_limit, http, policy), its
	// decision and its phase. Bounded sets.
	AttrHookType     = "aiplex.hook.type"
	AttrHookDecision = "aiplex.hook.decision"
	AttrHookPhase    = "aiplex.hook.phase"

	MetricHookDecisions = "aiplex.hooks.decisions"
	MetricHookDuration  = "aiplex.hooks.duration"
)

// Routing and the response cache (AIPlex). Labels are bounded: outcome
// classes, breaker states and cache results. Backend names appear only as
// span attributes (traces are operator data), never as metric labels.
const (
	// AttrRoutingStrategy is the routed model's strategy.
	AttrRoutingStrategy = "aiplex.routing.strategy"
	// AttrRoutingAttempts is the number of attempts on the exchange.
	AttrRoutingAttempts = "aiplex.routing.attempts"
	// AttrRoutingAttempt is an attempt's 1-based position.
	AttrRoutingAttempt = "aiplex.routing.attempt"
	// AttrRoutingOutcome is an attempt's outcome class.
	AttrRoutingOutcome = "aiplex.routing.outcome"
	// AttrRoutingBackend is the backend surface of an attempt, or the one
	// that served the exchange.
	AttrRoutingBackend = "aiplex.routing.backend"
	// AttrRoutingBreakerState is the backend's breaker state.
	AttrRoutingBreakerState = "aiplex.routing.breaker_state"
	// AttrRoutingRetryAfterMS is the provider's backoff hint.
	AttrRoutingRetryAfterMS = "aiplex.routing.retry_after_ms"
	// AttrCacheStatus is hit, miss or bypass.
	AttrCacheStatus = "aiplex.cache.status"

	MetricRoutingAttempts   = "aiplex.routing.attempts"
	MetricRoutingRetries    = "aiplex.routing.retries"
	MetricRoutingFallbacks  = "aiplex.routing.fallbacks"
	MetricBreakerTransition = "aiplex.routing.breaker.transitions"
	MetricBreakerRefusals   = "aiplex.routing.breaker.refusals"
	MetricBreakers          = "aiplex.routing.breakers"
	// MetricBreakerSharedFallbacks counts breaker checks that used only this
	// replica's state because the shared breaker store timed out or failed.
	MetricBreakerSharedFallbacks = "aiplex.routing.breaker.shared_fallbacks"
	MetricCacheLookups           = "aiplex.cache.lookups"
)

// QuotaPlex attempts in the unknown state (AIPlex). Gauges from the last
// complete recovery scan of each tenant the process serves, summed across
// those tenants: like every other metric, no tenant, principal or attempt
// identifier is a label. Labels are the policy-declared meter identifier
// (operator configuration, at most 64 per policy), its unit, currency and
// scale, and whether the exposure is complete.
const (
	AttrQuotaMeter            = "aiplex.quota.meter"
	AttrQuotaUnit             = "aiplex.quota.unit"
	AttrQuotaCurrency         = "aiplex.quota.currency"
	AttrQuotaScale            = "aiplex.quota.scale"
	AttrQuotaExposureComplete = "aiplex.quota.exposure.complete"
	AttrQuotaLeasePlane       = "aiplex.quota.plane"
	AttrQuotaExposureState    = "aiplex.quota.exposure_state"
	AttrQuotaReason           = "aiplex.quota.reason"

	MetricQuotaUnknownAttempts         = "aiplex.quota.unknown.attempts"
	MetricQuotaUnknownUndated          = "aiplex.quota.unknown.undated"
	MetricQuotaUnknownUnreadable       = "aiplex.quota.unknown.unreadable"
	MetricQuotaUnknownOldestAge        = "aiplex.quota.unknown.oldest_age"
	MetricQuotaUnknownExposure         = "aiplex.quota.unknown.exposure"
	MetricQuotaUnknownUncomputed       = "aiplex.quota.unknown.exposure_uncomputed"
	MetricQuotaUnknownScanAge          = "aiplex.quota.unknown.scan_age"
	MetricQuotaLeaseFinishFailed       = "aiplex.quota.lease_finish_failed"
	MetricQuotaBindingExposureChanges  = "aiplex.quota.binding_exposure_changes"
	MetricQuotaProviderLimitExpired    = "aiplex.quota.provider_limit.expired"
	MetricQuotaProviderLimitExpiring   = "aiplex.quota.provider_limit.expiring_soon"
	MetricQuotaRecoveryPendingFailures = "aiplex.quota.recovery.pending_failures"
	MetricQuotaSettlementBacklog       = "aiplex.quota.settlement.backlog"
	MetricQuotaSettlementOldestAge     = "aiplex.quota.settlement.oldest_age"
	MetricQuotaUnavailableErrors       = "aiplex.quota.unavailable_errors"
	MetricQuotaAutoReconciled          = "aiplex.quota.auto_reconciled"
)

// Control-plane governance, proactive alerting, and IAP edge verification.
// Labels are strictly bounded enums — never tenant, principal, or resource IDs.
const (
	AttrBudgetThreshold   = "aiplex.budget.threshold"
	AttrAuditResourceKind = "aiplex.audit.resource_kind"
	AttrAuditAction       = "aiplex.audit.action"
	AttrAuditOutcome      = "aiplex.audit.outcome"
	AttrAuditReason       = "aiplex.audit.reason"
	AttrIAPOutcome        = "aiplex.iap.outcome"
	AttrAlertEvent        = "aiplex.alert.event"
	AttrAlertOutcome      = "aiplex.alert.outcome"

	MetricBudgetThresholdCrosses = "aiplex.budget.threshold_crosses"
	MetricAuditMutations         = "aiplex.audit.mutations"
	MetricAuditEventsLost        = "aiplex.audit.events_lost"
	MetricIAPVerifications       = "aiplex.iap.verifications"
	MetricAlertDeliveries        = "aiplex.alerts.deliveries"

	// Why an audit event was not stored.
	AuditBacklogFull = "backlog_full"
	AuditRejected    = "rejected"
	AuditShutdown    = "shutdown"

	// Outcomes of an alert delivery. Only AlertRetried is followed by another.
	AlertDelivered = "delivered"
	AlertRetried   = "retried"
	AlertFailed    = "failed"
	AlertDropped   = "dropped"

	AttrOAuthTrigger = "aiplex.oauth.trigger"
	AttrOAuthOutcome = "aiplex.oauth.outcome"
	AttrOAuthReason  = "aiplex.oauth.reason"
	AttrOAuthPhase   = "aiplex.oauth.phase"

	MetricOAuthTokenRefreshes       = "aiplex.oauth.token_refreshes"
	MetricOAuthSessionStorageErrors = "aiplex.oauth.session_storage_errors"
	MetricOAuthSessionsNotStored    = "aiplex.oauth.sessions_not_stored"
)

// Access policy enforcement and audit decisions (AIPlex). Metric labels
// remain strictly bounded (plane, mode, decision); policy/rule IDs belong on
// spans and ledger records only.
const (
	AttrAccessPolicyPlane    = "aiplex.access_policy.plane"
	AttrAccessPolicyMode     = "aiplex.access_policy.mode"
	AttrAccessPolicyDecision = "aiplex.access_policy.decision"
	AttrAccessPolicyID       = "aiplex.access_policy.id"
	AttrAccessPolicyRule     = "aiplex.access_policy.rule"

	MetricAccessPolicyDecisions = "aiplex.access_policy.decisions"
)

// API load shedding (AIPlex). The in-flight and queued gauges count
// requests the process-wide concurrency limiter admitted or holds; operator
// probes (/healthz, /readyz, /metrics) are exempt and never counted. Labels
// are bounded enumerations.
const (
	MetricHTTPRequestsInFlight     = "aiplex.http.requests_in_flight"
	MetricHTTPRequestsLaneInFlight = "aiplex.http.lane.requests_in_flight"
	MetricHTTPRequestsQueued       = "aiplex.http.requests_queued"
	MetricHTTPRequestsShed         = "aiplex.http.requests_shed"
	MetricHTTPQueueWait            = "aiplex.http.queue_wait.duration"
	MetricHTTPRateLimitFallbacks   = "aiplex.http.rate_limit_fallbacks"

	AttrShedReason   = "reason"
	AttrQueueOutcome = "outcome"
	AttrLoadShedLane = "lane"

	// Load-shedding lanes.
	LaneGateway     = "gateway"
	LaneAdmin       = "admin"
	LaneSelfService = "self_service"

	// Shed reasons.
	ShedQueueFull       = "queue_full"
	ShedQueueTimeout    = "queue_timeout"
	ShedCallerShare     = "caller_share"
	ShedBodyLimit       = "body_limit"
	ShedCallerBodyShare = "caller_body_share"

	// Queue wait outcomes.
	QueueAdmitted = "admitted"
	QueueTimedOut = "timeout"
	QueueCanceled = "canceled"

	// Why the shared caller rate limit last failed to count.
	RateLimitTimeout    = "timeout"
	RateLimitStoreError = "store_error"
)

// Configuration environment variables AIPlex reads in addition to the
// standard OTEL_* variables the SDK and exporters read themselves.
const (
	// EnvPropagateUpstream turns W3C trace context on upstream model, tool
	// and agent requests on (default) or off.
	EnvPropagateUpstream = "AIPLEX_TRACE_PROPAGATE_UPSTREAM"
	// EnvLegacyEndpoint is the deprecated spelling of
	// OTEL_EXPORTER_OTLP_ENDPOINT, used only when the standard variable is
	// unset.
	EnvLegacyEndpoint = "OTEL_ENDPOINT"
)

// Explicit bucket boundaries the conventions advise for duration histograms.
var (
	genAIDurationBuckets = []float64{0.01, 0.02, 0.04, 0.08, 0.16, 0.32, 0.64, 1.28, 2.56, 5.12, 10.24, 20.48, 40.96, 81.92}
	mcpDurationBuckets   = []float64{0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1, 2, 5, 10, 30, 60, 120, 300}
	httpDurationBuckets  = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}
)
