// Package fleet records the rollout of an enrollment bundle across an existing
// developer estate and the evidence each enrolled device returns.
//
// An MDM product (Jamf, Kandji, Intune, Fleet) delivers the bundle. AIPlex
// keeps the rollout decision, the enrolled-device identity bindings and the
// evidence: file convergence and network probes reported by the device's own
// credential, developer sign-in reported by the developer's credential, and
// managed model turns and content-policy rehearsals that AIPlex verifies
// against its own usage ledger.
//
// This package is pure: it validates resources and receipts, merges a receipt
// into a device's evidence, applies rollout decisions and derives states. It
// reads no clock except one a caller passes, and performs no I/O.
package fleet

import "time"

// Tenant resource kinds.
const (
	KindRing     = "fleet-ring"
	KindRollout  = "fleet-rollout"
	KindDevice   = "fleet-device"
	KindEvidence = "fleet-evidence"
	// KindClaim records which rollout currently owns a ring and operating
	// system pair. Its ID is ClaimID(ring, os).
	KindClaim = "fleet-claim"
)

// Operating systems, matching pkg/mdm.
const (
	OSMacOS   = "macos"
	OSLinux   = "linux"
	OSWindows = "windows"
)

// Bounds.
const (
	MaxRingsPerRollout   = 8
	MaxBundlesPerRollout = 3 // one per operating system
	MaxDecisions         = 100
	MaxFileDecisions     = 64
	MaxRecentReceipts    = 64
	MaxReasonLength      = 512
	MaxDisplayName       = 128
	MaxDescription       = 512
	MaxReportDevices     = 5000
	// MaxClockSkew is how far a receipt's observed_at may lie after the
	// server's receive time.
	MaxClockSkew = 5 * time.Minute
	// MaxReceiptAge is the oldest observed_at accepted.
	MaxReceiptAge = 30 * 24 * time.Hour
	// PresenceTTL is how long a presence code is accepted after issue.
	PresenceTTL = 7 * 24 * time.Hour
	// MinStaleAfter and MaxStaleAfter bound a rollout's freshness window.
	MinStaleAfter = 5 * time.Minute
	MaxStaleAfter = 30 * 24 * time.Hour
)

// Ring is a named cohort of enrolled devices and the gate a rollout must meet
// before it moves past the ring.
type Ring struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	Description string `json:"description,omitempty"`
	Gate        Gate   `json:"gate"`
	// Retired refuses new references to the ring: rollout creates, device
	// enrollments and device moves. Existing references keep resolving. A
	// ring is deleted only once it is retired and nothing references it.
	Retired bool `json:"retired,omitempty"`
}

// Gate is evaluated over the ring's devices that receive the desired bundle.
// Offline, stale, unknown and pending devices count against
// MinVerifiedPercent; they are never treated as verified.
type Gate struct {
	// MinVerifiedPercent is the share of the ring's devices that must be
	// verified, 1 to 100.
	MinVerifiedPercent int `json:"min_verified_percent"`
	// MinVerifiedDevices is the least number of verified devices, at least
	// 1, so an empty ring never passes.
	MinVerifiedDevices int `json:"min_verified_devices"`
	// MaxFailedDevices is the most devices allowed in the conflict or failed
	// state, 0 or more.
	MaxFailedDevices int `json:"max_failed_devices"`
}

// Rollout states.
type RolloutState string

const (
	// StatePreparing: the rollout record exists but its ring claims are not
	// all verified. No device resolves to it, no receipt counts toward it and
	// no gate is evaluated for it. Create activates it in one revision-checked
	// write once every claim names it.
	StatePreparing   RolloutState = "preparing"
	StateActive      RolloutState = "active"
	StatePaused      RolloutState = "paused"
	StateRollingBack RolloutState = "rolling_back"
	StateRolledBack  RolloutState = "rolled_back"
	StateCompleted   RolloutState = "completed"
)

// Terminal reports whether no further decision is accepted.
func (s RolloutState) Terminal() bool { return s == StateRolledBack || s == StateCompleted }

// Activated reports whether the rollout has passed activation: every state
// except preparing.
func (s RolloutState) Activated() bool { return s != "" && s != StatePreparing }

// Rollout moves one approved enrollment bundle per operating system through an
// ordered list of rings. Status is written only by decisions; a PUT body that
// carries it is refused.
type Rollout struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	// AccessPoint is the access point a managed model turn or content-policy
	// rehearsal must have used to count as evidence for this rollout.
	AccessPoint string   `json:"access_point"`
	Bundles     []Bundle `json:"bundles"`
	// Rings are ring IDs in promotion order.
	Rings []string `json:"rings"`
	// RequiredEvidence lists the kinds a device needs before it counts as
	// verified. It always includes EvidenceFiles.
	RequiredEvidence []EvidenceKind `json:"required_evidence"`
	Freshness        Freshness      `json:"freshness"`
	// ContentPolicy names the hook rule a content-policy rehearsal must
	// trigger. Without it a rehearsal is generic and shows only that a
	// managed hook denied the exchange. It cannot change after create.
	ContentPolicy *ContentPolicyRule `json:"content_policy,omitempty"`
	Status        *RolloutStatus     `json:"status,omitempty"`
}

// ContentPolicyRule is a named content-policy gate: the hook, the AIPlex hook
// policy revision, the phase and the rule a rehearsal exchange must show on
// its managed usage ledger record. For Model Armor sensitive-data protection
// the rule is sdp_match.
type ContentPolicyRule struct {
	// Hook is the ledger hook ID, policy/hook.
	Hook string `json:"hook"`
	// PolicyRevision is the hook policy's revision; 0 is never accepted.
	PolicyRevision uint64 `json:"policy_revision"`
	// Phase is request or response.
	Phase string `json:"phase"`
	Rule  string `json:"rule"`
}

// Bundle names an approved enrollment by the digest `aiplex mdm plan|verify`
// prints: lowercase hex SHA-256 of the desired enrollment.
type Bundle struct {
	OS     string `json:"os"`
	Digest string `json:"digest"`
	// PreviousDigest is the approved predecessor. Rollback requires it.
	PreviousDigest string `json:"previous_digest,omitempty"`
}

// Freshness bounds how old evidence can be. A device whose last device
// receipt is older than OfflineAfterSeconds is offline; an observation older
// than StaleAfterSeconds is stale.
type Freshness struct {
	StaleAfterSeconds   int64 `json:"stale_after_seconds"`
	OfflineAfterSeconds int64 `json:"offline_after_seconds"`
}

// RolloutStatus is server-owned.
type RolloutStatus struct {
	State RolloutState `json:"state"`
	// Stage is the index in Rings of the last ring that receives the desired
	// bundle.
	Stage     int        `json:"stage"`
	Decisions []Decision `json:"decisions"`
}

// Decision actions.
type Action string

const (
	ActionCreate Action = "create"
	// ActionActivate is recorded by create when every claim is verified.
	ActionActivate Action = "activate"
	ActionPromote  Action = "promote"
	ActionPause    Action = "pause"
	ActionResume   Action = "resume"
	ActionRollback Action = "rollback"
	ActionComplete Action = "complete"
)

// Decision is one operator decision, kept in the rollout record so it is
// written in the same revision as the state change it made. The oldest
// decisions beyond MaxDecisions are dropped; the audit log keeps the request.
type Decision struct {
	Action    Action       `json:"action"`
	FromState RolloutState `json:"from_state,omitempty"`
	ToState   RolloutState `json:"to_state"`
	FromStage int          `json:"from_stage"`
	ToStage   int          `json:"to_stage"`
	// FromRevision is the rollout revision the decision was made against;
	// 0 for create.
	FromRevision   uint64      `json:"from_revision"`
	PrincipalID    string      `json:"principal_id"`
	ActorID        string      `json:"actor_id,omitempty"`
	At             time.Time   `json:"at"`
	Reason         string      `json:"reason"`
	GateOverridden bool        `json:"gate_overridden,omitempty"`
	Gate           *GateResult `json:"gate,omitempty"`
}

// DecisionRequest is the body of POST /api/v1/fleet/rollouts/{id}/decisions.
// The rollout revision is the request's If-Match header.
type DecisionRequest struct {
	Action       Action `json:"action"`
	Reason       string `json:"reason"`
	OverrideGate bool   `json:"override_gate,omitempty"`
}

// GateResult is a gate evaluated at one moment.
type GateResult struct {
	Met   bool         `json:"met"`
	Rings []RingReport `json:"rings"`
}

// Device is an enrolled-device identity binding: the verified principal of a
// device credential, bound to a pseudonymous device ID and a ring. It holds no
// hostname, serial number, user name or other machine inventory.
type Device struct {
	// ID is DeviceID(tenant, PrincipalID).
	ID          string `json:"id"`
	PrincipalID string `json:"principal_id"`
	// Agent and Binding name the agent identity binding pinned at
	// enrollment: the agent registration's client ID and the binding ID.
	// A device receipt must carry this binding's verified evidence.
	Agent   string `json:"agent"`
	Binding string `json:"binding"`
	// EnrollmentID is random per enrollment. Evidence is stored under
	// EvidenceID(ID, EnrollmentID), so a delayed write or cleanup from an
	// earlier enrollment of the same principal never reaches this one.
	EnrollmentID string    `json:"enrollment_id"`
	Ring         string    `json:"ring"`
	OS           string    `json:"os"`
	EnrolledAt   time.Time `json:"enrolled_at"`
	EnrolledBy   string    `json:"enrolled_by"`
}

// EnrollRequest is the body of POST /api/v1/fleet/devices. The device's
// principal is derived from the binding, never supplied.
type EnrollRequest struct {
	Agent   string `json:"agent"`
	Binding string `json:"binding"`
	Ring    string `json:"ring"`
	OS      string `json:"os"`
}

// DeviceUpdate is the body of PUT /api/v1/fleet/devices/{id}. The principal
// binding cannot change; enroll the new credential as another device.
type DeviceUpdate struct {
	Ring string `json:"ring"`
	OS   string `json:"os"`
}

// EvidenceKind names one independent kind of evidence.
type EvidenceKind string

const (
	// EvidenceFiles: the device's own check of the approved system files
	// (`aiplex mdm verify`). Reported by the device credential.
	EvidenceFiles EvidenceKind = "files"
	// EvidenceSignIn: the developer's verified credential reached AIPlex from
	// the device, with the local context check (`aiplex mdm verify-user`).
	EvidenceSignIn EvidenceKind = "sign_in"
	// EvidenceInference: a managed LLMPlex exchange at the rollout's access
	// point by the signed-in developer, verified against the usage ledger.
	EvidenceInference EvidenceKind = "inference"
	// EvidenceContentPolicy: a rehearsal exchange that a request hook denied
	// at the rollout's access point, verified against the usage ledger.
	EvidenceContentPolicy EvidenceKind = "content_policy"
	// EvidenceNetwork: the device's probe of direct provider egress. Reported
	// by the device credential; AIPlex cannot observe network policy.
	EvidenceNetwork EvidenceKind = "network"
)

// EvidenceKinds in display order.
var EvidenceKinds = []EvidenceKind{EvidenceFiles, EvidenceSignIn, EvidenceInference, EvidenceContentPolicy, EvidenceNetwork}

// Origin is who must report a kind.
type Origin string

const (
	OriginDevice    Origin = "device"
	OriginDeveloper Origin = "developer"
)

// Verification says what established an observation.
type Verification string

const (
	// VerifiedByAIPlex: AIPlex checked the claim against data it holds (a
	// verified credential, or a managed usage ledger record).
	VerifiedByAIPlex Verification = "aiplex"
	// ReportedByCaller: an authenticated reporter's statement about local
	// state that AIPlex cannot check.
	ReportedByCaller Verification = "reporter"
)

// Receipt is the body of POST /api/v1/fleet/receipts. Exactly one of the
// kind-specific members is set and it matches Kind. The tenant, the device
// and the developer come from the verified credential, never from the body.
type Receipt struct {
	// ReceiptID is the reporter's idempotency key, 8 to 128 characters of
	// [A-Za-z0-9._:-]. Sending the same ID with the same body again is a
	// replay; with a different body it is refused.
	ReceiptID  string       `json:"receipt_id"`
	Kind       EvidenceKind `json:"kind"`
	ObservedAt time.Time    `json:"observed_at"`
	// DeviceID is required on developer receipts. On device receipts it is
	// optional and must equal the caller's enrolled device.
	DeviceID string `json:"device_id,omitempty"`
	// PresenceCode is required on developer receipts: the value the device's
	// last device receipt wrote to its local fleet file.
	PresenceCode  string          `json:"presence_code,omitempty"`
	Files         *FilesReport    `json:"files,omitempty"`
	SignIn        *SignInReport   `json:"sign_in,omitempty"`
	Inference     *ExchangeReport `json:"inference,omitempty"`
	ContentPolicy *ExchangeReport `json:"content_policy,omitempty"`
	Network       *NetworkReport  `json:"network,omitempty"`
}

// Enrollment stages a files report can describe.
const (
	StagePlan   = "plan"
	StageApply  = "apply"
	StageVerify = "verify"
)

// File actions, as `aiplex mdm plan|apply|verify` prints them.
const (
	FileCurrent  = "current"
	FileInstall  = "install"
	FileReplace  = "replace"
	FileRemove   = "remove"
	FileConflict = "conflict"
)

// FilesReport is the device's file check.
type FilesReport struct {
	Stage          string `json:"stage"`
	Digest         string `json:"digest"`
	PreviousDigest string `json:"previous_digest,omitempty"`
	// Decisions are per-path actions. Every path must be a system path the
	// renderer manages for the device's OS (mdm.IsManagedPath); per-user
	// paths are refused.
	Decisions []FileDecision `json:"decisions"`
	// Reason is set when the check itself failed.
	Reason string `json:"reason,omitempty"`
}

type FileDecision struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

// URL sources, as `aiplex mdm verify-user` reports them without the context
// name.
const (
	URLSourceContext = "context"
	URLSourceFlag    = "--url"
	URLSourceEnv     = "AIPLEX_URL"
	URLSourceDefault = "default"
)

// SignInReport carries `aiplex mdm verify-user` results.
type SignInReport struct {
	NamedContextMatches  bool   `json:"named_context_matches"`
	ActiveContextMatches bool   `json:"active_context_matches"`
	URLSource            string `json:"url_source"`
}

// Harness labels. A label is what the reporter says sent the request; AIPlex
// verifies the exchange, not the program that sent it.
const (
	HarnessClaudeCode  = "claude-code"
	HarnessCodex       = "codex"
	HarnessGeminiCLI   = "gemini-cli"
	HarnessAntigravity = "antigravity"
	HarnessBranchyard  = "branchyard"
	HarnessOther       = "other"
)

// ExchangeReport names a request by the X-Aiplex-Request-Id the access point
// returned.
type ExchangeReport struct {
	RequestID string `json:"request_id"`
	Harness   string `json:"harness,omitempty"`
}

// Providers a network probe can target.
const (
	ProviderOpenAI    = "openai"
	ProviderAnthropic = "anthropic"
	ProviderGoogle    = "google"
)

// Network probe outcomes.
const (
	NetworkBlocked   = "blocked"
	NetworkReachable = "reachable"
	NetworkFailed    = "failed"
)

// NetworkReport is the device's direct-egress probe result.
type NetworkReport struct {
	Provider string `json:"provider"`
	Outcome  string `json:"outcome"`
	Reason   string `json:"reason,omitempty"`
}

// Observation outcomes, per kind.
const (
	OutcomeConverged       = "converged"        // files
	OutcomePending         = "pending"          // files
	OutcomeConflict        = "conflict"         // files
	OutcomeFailed          = "failed"           // files, network
	OutcomeSignedIn        = "signed_in"        // sign_in
	OutcomeContextMismatch = "context_mismatch" // sign_in
	OutcomeVerified        = "verified"         // inference
	OutcomeEnforced        = "enforced"         // content_policy
	OutcomeNotEnforced     = "not_enforced"     // content_policy
	OutcomeUnverified      = "unverified"       // inference, content_policy
	OutcomeBlocked         = NetworkBlocked     // network
	OutcomeReachable       = NetworkReachable   // network
)

// Reason codes. Receipts carry only these bounded codes, never error text.
const (
	// Reported by a device in FilesReport.Reason.
	ReasonOSMismatch    = "OS_MISMATCH"
	ReasonBundleInvalid = "BUNDLE_INVALID"
	ReasonUntrustedPath = "UNTRUSTED_PATH"
	ReasonCheckFailed   = "CHECK_FAILED"
	// Reported by a device in NetworkReport.Reason.
	ReasonProbeFailed = "PROBE_FAILED"

	// Set by AIPlex on observations.
	ReasonContextShadowed      = "CONTEXT_SHADOWED"       // named context differs from the bundle
	ReasonContextNotActive     = "CONTEXT_NOT_ACTIVE"     // effective context or URL differs
	ReasonExchangeNotFound     = "EXCHANGE_NOT_FOUND"     // no visible ledger record for the request ID
	ReasonExchangeNotManaged   = "EXCHANGE_NOT_MANAGED"   // only a reported (client-sent) record exists
	ReasonWrongPlane           = "WRONG_PLANE"            // a managed record that is not LLMPlex, such as an MCP call
	ReasonWrongAccessPoint     = "WRONG_ACCESS_POINT"     // a managed LLMPlex record at another access point
	ReasonExchangeNotCompleted = "EXCHANGE_NOT_COMPLETED" // the managed exchange was refused or failed
	ReasonPolicyNotEnforced    = "POLICY_NOT_ENFORCED"    // the rehearsal exchange was not denied by a hook
	// Named content-policy claims (Rollout.ContentPolicy) that stay unverified.
	ReasonHookResultMissing      = "HOOK_RESULT_MISSING"      // the named hook has no result on the phase (omitted result)
	ReasonUnrelatedDeny          = "UNRELATED_DENY"           // another hook, phase or rule denied the exchange
	ReasonPolicyRevisionUnknown  = "POLICY_REVISION_UNKNOWN"  // the named hook's result carries no policy revision
	ReasonPolicyRevisionMismatch = "POLICY_REVISION_MISMATCH" // the named hook ran at another policy revision
	ReasonRuleNotRehearsed       = "RULE_NOT_REHEARSED"       // the stored rehearsal was judged against another content-policy rule than the rollout names
	ReasonHookNotDecided         = "HOOK_NOT_DECIDED"         // the named hook errored or was skipped
	ReasonMultipleAttempts       = "MULTIPLE_ATTEMPTS"        // a response-phase claim on an exchange with more than one attempt
	ReasonPartialDelivery        = "PARTIAL_DELIVERY"         // the response was refused after part of it reached the caller
	ReasonExchangeAmbiguous      = "EXCHANGE_AMBIGUOUS"       // more than one managed record for the request ID
	ReasonDirectEgressOpen       = "DIRECT_EGRESS_REACHABLE"

	// Derived when a state is computed.
	ReasonDigestPending     = "DIGEST_PENDING"     // converged on the previous bundle; waiting for delivery
	ReasonUnexpectedDigest  = "UNEXPECTED_DIGEST"  // converged on a bundle this rollout does not name
	ReasonStale             = "STALE"              // older than the rollout's stale window
	ReasonBeforeConvergence = "BEFORE_CONVERGENCE" // the exchange predates file convergence on the expected bundle
	ReasonNoRollout         = "NO_ROLLOUT"         // no rollout covers the device's ring and OS
	ReasonDeveloperChanged  = "DEVELOPER_CHANGED"  // made by a developer other than the current sign-in
	ReasonNotTargeted       = "NOT_TARGETED"       // the device's ring has not been promoted to
	ReasonNoDeviceReceipt   = "NO_DEVICE_RECEIPT"  // the device has never reported
	ReasonOffline           = "OFFLINE"            // last device receipt older than the offline window
)

// Observation is the common part of a recorded evidence item.
type Observation struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
	// ObservedAt is the reporter's observed_at, never later than ReceivedAt;
	// for a verified exchange it is the ledger record's start time.
	ObservedAt   time.Time    `json:"observed_at"`
	ReceivedAt   time.Time    `json:"received_at"`
	ReceiptID    string       `json:"receipt_id"`
	Origin       Origin       `json:"origin"`
	Verification Verification `json:"verification"`
	// The rollout context at ingestion, when a rollout covered the device.
	RolloutID      string `json:"rollout_id,omitempty"`
	ExpectedDigest string `json:"expected_digest,omitempty"`
}

type FilesEvidence struct {
	Observation
	Stage          string         `json:"stage"`
	Digest         string         `json:"digest"`
	PreviousDigest string         `json:"previous_digest,omitempty"`
	Decisions      []FileDecision `json:"decisions"`
	// ConvergedSince is the earliest ObservedAt of the unbroken run of
	// converged verify observations for Digest. Nil unless converged.
	ConvergedSince *time.Time `json:"converged_since,omitempty"`
}

type SignInEvidence struct {
	Observation
	// PrincipalID is the developer's verified principal.
	PrincipalID          string `json:"principal_id"`
	CallerKind           string `json:"caller_kind"`
	NamedContextMatches  bool   `json:"named_context_matches"`
	ActiveContextMatches bool   `json:"active_context_matches"`
	URLSource            string `json:"url_source"`
}

type ExchangeEvidence struct {
	Observation
	RequestID   string `json:"request_id"`
	Harness     string `json:"harness,omitempty"`
	PrincipalID string `json:"principal_id"`
	AccessPoint string `json:"access_point,omitempty"`
	// RecordID is the matched usage ledger record.
	RecordID string `json:"record_id,omitempty"`
	// Claim and Hook say what an enforced content-policy rehearsal shows:
	// ClaimHookDenied (a managed hook denied the exchange) or
	// ClaimRuleMatched (the rollout's named rule), and the denying hook.
	Claim string `json:"claim,omitempty"`
	Hook  string `json:"hook,omitempty"`
	// ContentPolicy is the named rule a content-policy receipt was judged
	// against, nil for a generic rehearsal. Evidence counts only for a
	// rollout that names the same rule (or, when nil, none).
	ContentPolicy *ContentPolicyRule `json:"content_policy,omitempty"`
}

// Content-policy claims.
const (
	// ClaimHookDenied: a managed hook denied the exchange. It does not say
	// which policy, rule or reason; a size limit qualifies.
	ClaimHookDenied = "hook_denied"
	// ClaimRuleMatched: the rollout's named hook denied the exchange with its
	// named rule, on its phase, at its policy revision.
	ClaimRuleMatched = "rule_matched"
)

type NetworkEvidence struct {
	Observation
	Provider string `json:"provider"`
}

// Evidence is one device's latest observation of each kind for one
// enrollment. It is stored as KindEvidence with ID
// EvidenceID(DeviceID, EnrollmentID).
type Evidence struct {
	DeviceID string `json:"device_id"`
	// EnrollmentID is the device enrollment this evidence belongs to.
	EnrollmentID string `json:"enrollment_id"`
	// LastSeenAt is the latest receive time of a device receipt.
	LastSeenAt    *time.Time        `json:"last_seen_at,omitempty"`
	Files         *FilesEvidence    `json:"files,omitempty"`
	SignIn        *SignInEvidence   `json:"sign_in,omitempty"`
	Inference     *ExchangeEvidence `json:"inference,omitempty"`
	ContentPolicy *ExchangeEvidence `json:"content_policy,omitempty"`
	// Network holds the latest probe per provider, sorted by provider.
	Network []NetworkEvidence `json:"network,omitempty"`
	// Presence holds hashes of the current and previous presence codes. It
	// is never returned by the API.
	Presence []PresenceHash `json:"presence,omitempty"`
	// Recent are the latest receipt keys, newest last, for replay detection.
	Recent []ReceiptKey `json:"recent,omitempty"`
}

// PresenceHash is the SHA-256 of an issued presence code.
type PresenceHash struct {
	SHA256    string    `json:"sha256"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ReceiptKey identifies a processed receipt: the hash of the reporting
// principal and its receipt ID, and the hash of the canonical body.
type ReceiptKey struct {
	Key        string       `json:"key"`
	BodySHA256 string       `json:"body_sha256"`
	Kind       EvidenceKind `json:"kind"`
	// The result first returned, repeated on a replay.
	Applied bool   `json:"applied"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
	Claim   string `json:"claim,omitempty"`
	Hook    string `json:"hook,omitempty"`
}

// Device and evidence states, derived at read time.
type State string

const (
	StateVerified State = "verified" // verified by AIPlex, or every required kind satisfied
	StateReported State = "reported" // an authenticated report AIPlex cannot check, and it says ok
	StatePending  State = "pending"
	StateConflict State = "conflict"
	StateFailed   State = "failed"
	StateStale    State = "stale"
	StateOffline  State = "offline"
	StateUnknown  State = "unknown"
)

// Counts never fold an unknown, offline or stale device into another count.
type Counts struct {
	Devices  int `json:"devices"`
	Verified int `json:"verified"`
	Pending  int `json:"pending"`
	Conflict int `json:"conflict"`
	Failed   int `json:"failed"`
	Stale    int `json:"stale"`
	Offline  int `json:"offline"`
	Unknown  int `json:"unknown"`
	// FilesReported counts devices whose files evidence is reported on the
	// expected bundle, whatever their overall state: the devices that
	// received the bundle.
	FilesReported int `json:"files_reported"`
}

// EvidenceStatus is one kind's derived state on one device.
type EvidenceStatus struct {
	Kind         EvidenceKind `json:"kind"`
	Required     bool         `json:"required"`
	State        State        `json:"state"`
	Outcome      string       `json:"outcome,omitempty"`
	Reason       string       `json:"reason,omitempty"`
	ObservedAt   *time.Time   `json:"observed_at,omitempty"`
	Verification Verification `json:"verification,omitempty"`
	// Kind-specific detail, as recorded.
	Digest      string `json:"digest,omitempty"`
	RequestID   string `json:"request_id,omitempty"`
	RecordID    string `json:"record_id,omitempty"`
	Harness     string `json:"harness,omitempty"`
	PrincipalID string `json:"principal_id,omitempty"`
	Provider    string `json:"provider,omitempty"`
	Claim       string `json:"claim,omitempty"`
	Hook        string `json:"hook,omitempty"`
}

// DeviceReport is one device's derived state within a rollout.
type DeviceReport struct {
	DeviceID string `json:"device_id"`
	Ring     string `json:"ring"`
	OS       string `json:"os"`
	// Targeted is true when the device's ring receives the desired bundle.
	Targeted       bool             `json:"targeted"`
	ExpectedDigest string           `json:"expected_digest,omitempty"`
	State          State            `json:"state"`
	Reason         string           `json:"reason,omitempty"`
	LastSeenAt     *time.Time       `json:"last_seen_at,omitempty"`
	Evidence       []EvidenceStatus `json:"evidence"`
	// Rollout status recommends one next step for each unverified target.
	// A deployment may also pin its authorized replacement/removal baseline.
	NextAction     string `json:"next_action,omitempty"`
	BaselineDigest string `json:"baseline_digest,omitempty"`
}

// RingReport is one ring's counts and gate within a rollout.
type RingReport struct {
	Ring     string `json:"ring"`
	Targeted bool   `json:"targeted"`
	Gate     *Gate  `json:"gate,omitempty"`
	// GateMet is nil when the ring is not targeted or its gate is unknown
	// (the ring record is missing).
	GateMet *bool  `json:"gate_met,omitempty"`
	Counts  Counts `json:"counts"`
}

// RolloutReport is GET /api/v1/fleet/rollouts/{id}/status.
type RolloutReport struct {
	RolloutID   string         `json:"rollout_id"`
	Revision    uint64         `json:"revision"`
	State       RolloutState   `json:"state"`
	Stage       int            `json:"stage"`
	AccessPoint string         `json:"access_point"`
	GeneratedAt time.Time      `json:"generated_at"`
	Rings       []RingReport   `json:"rings"`
	Devices     []DeviceReport `json:"devices"`
	// Truncated is true when more devices matched than MaxReportDevices or
	// the store listing stopped early; counts then cover only Devices.
	Truncated bool     `json:"truncated"`
	Notices   []string `json:"notices,omitempty"`
}

// ReceiptResult is the response to POST /api/v1/fleet/receipts.
type ReceiptResult struct {
	DeviceID string       `json:"device_id"`
	Kind     EvidenceKind `json:"kind"`
	// Applied is false for a receipt older than the device's current
	// observation of the same kind. A replay (Replayed true) repeats the
	// result first returned, Applied included.
	Applied  bool   `json:"applied"`
	Replayed bool   `json:"replayed"`
	Outcome  string `json:"outcome"`
	Reason   string `json:"reason,omitempty"`
	// Claim and Hook are set on an enforced exchange receipt: what the
	// ledger shows (ClaimHookDenied or ClaimRuleMatched) and the hook that
	// denied the exchange.
	Claim string `json:"claim,omitempty"`
	Hook  string `json:"hook,omitempty"`
	// PresenceCode is issued only to device receipts. The device writes it
	// to its local fleet file for developer receipts to present.
	PresenceCode      string     `json:"presence_code,omitempty"`
	PresenceExpiresAt *time.Time `json:"presence_expires_at,omitempty"`
}

// DecisionResult is the response to a decision.
type DecisionResult struct {
	Decision Decision `json:"decision"`
	Revision uint64   `json:"revision"`
	Rollout  Rollout  `json:"rollout"`
	Notices  []string `json:"notices,omitempty"`
}

// RollbackNotice is attached to rollback decisions and to reports of rollouts
// rolling back or rolled back.
const RollbackNotice = "Rollback restores the previous approved endpoint policy files on devices that apply the previous bundle. Network policies administered independently, such as mandatory egress routing or provider allowlists, are not changed by this rollback and may still be active."
