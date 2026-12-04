package fleet

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

// FieldError names the JSON field a validation error is about.
type FieldError struct {
	Field string
	Err   error
}

func (e *FieldError) Error() string { return e.Err.Error() }
func (e *FieldError) Unwrap() error { return e.Err }

func fieldErr(field, format string, args ...any) error {
	return &FieldError{Field: field, Err: fmt.Errorf(format, args...)}
}

// decodeStrict decodes raw into v, refusing unknown fields and trailing data.
func decodeStrict(what string, raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) && ute.Field != "" {
			return &FieldError{Field: ute.Field, Err: fmt.Errorf("invalid %s: %s must be %s", what, ute.Field, ute.Type)}
		}
		if msg := err.Error(); strings.HasPrefix(msg, "json: unknown field ") {
			name := strings.Trim(strings.TrimPrefix(msg, "json: unknown field "), `"`)
			return &FieldError{Field: name, Err: fmt.Errorf("invalid %s: unknown field %q", what, name)}
		}
		return fmt.Errorf("invalid %s: %w", what, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("invalid %s: trailing data", what)
	}
	return nil
}

// text reports whether v is non-empty bounded text without control
// characters or surrounding space.
func text(v string, max int) bool {
	if v == "" || len(v) > max || !utf8.ValidString(v) || strings.TrimSpace(v) != v {
		return false
	}
	for _, c := range v {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func optionalText(field, v string, max int) error {
	if v != "" && !text(v, max) {
		return fieldErr(field, "%s must be at most %d bytes of text without control characters or surrounding space", field, max)
	}
	return nil
}

// DecodeRing parses a ring strictly and validates it. id must equal the path ID.
func DecodeRing(id string, raw []byte) (Ring, error) {
	var r Ring
	if err := decodeStrict("ring", raw, &r); err != nil {
		return r, err
	}
	if r.ID != id {
		return r, fieldErr("id", "id %q must equal the resource id %q", r.ID, id)
	}
	return r, r.Validate()
}

// Validate checks the ring.
func (r Ring) Validate() error {
	if !ValidID(r.ID) {
		return fieldErr("id", "id must be 1 to 63 lowercase letters, digits or hyphens, starting and ending with a letter or digit")
	}
	if err := optionalText("display_name", r.DisplayName, MaxDisplayName); err != nil {
		return err
	}
	if err := optionalText("description", r.Description, MaxDescription); err != nil {
		return err
	}
	g := r.Gate
	if g.MinVerifiedPercent < 1 || g.MinVerifiedPercent > 100 {
		return fieldErr("gate.min_verified_percent", "min_verified_percent must be from 1 to 100")
	}
	if g.MinVerifiedDevices < 1 || g.MinVerifiedDevices > 100000 {
		return fieldErr("gate.min_verified_devices", "min_verified_devices must be from 1 to 100000")
	}
	if g.MaxFailedDevices < 0 || g.MaxFailedDevices > 100000 {
		return fieldErr("gate.max_failed_devices", "max_failed_devices must be from 0 to 100000")
	}
	return nil
}

func validKind(k EvidenceKind) bool {
	for _, v := range EvidenceKinds {
		if v == k {
			return true
		}
	}
	return false
}

// DecodeRollout parses a rollout strictly and validates it. A body that
// carries status is refused.
func DecodeRollout(id string, raw []byte) (Rollout, error) {
	var r Rollout
	if err := decodeStrict("rollout", raw, &r); err != nil {
		return r, err
	}
	if r.ID != id {
		return r, fieldErr("id", "id %q must equal the resource id %q", r.ID, id)
	}
	if r.Status != nil {
		return r, fieldErr("status", "status is written by decisions")
	}
	return r, r.Validate()
}

// Validate checks the rollout. It does not look at Status.
func (r Rollout) Validate() error {
	if !ValidID(r.ID) {
		return fieldErr("id", "id must be 1 to 63 lowercase letters, digits or hyphens, starting and ending with a letter or digit")
	}
	if err := optionalText("display_name", r.DisplayName, MaxDisplayName); err != nil {
		return err
	}
	if !ValidID(r.AccessPoint) {
		return fieldErr("access_point", "access_point must be an access point ID")
	}
	if len(r.Bundles) < 1 || len(r.Bundles) > MaxBundlesPerRollout {
		return fieldErr("bundles", "bundles must have 1 to %d entries", MaxBundlesPerRollout)
	}
	seenOS := map[string]bool{}
	for i, b := range r.Bundles {
		p := fmt.Sprintf("bundles[%d]", i)
		if !ValidOS(b.OS) || seenOS[b.OS] {
			return fieldErr(p+".os", "os must be macos, linux or windows, once per rollout")
		}
		seenOS[b.OS] = true
		if !ValidDigest(b.Digest) {
			return fieldErr(p+".digest", "digest must be 64 lowercase hex characters")
		}
		if b.PreviousDigest != "" && (!ValidDigest(b.PreviousDigest) || b.PreviousDigest == b.Digest) {
			return fieldErr(p+".previous_digest", "previous_digest must be empty or a digest different from digest")
		}
	}
	if len(r.Rings) < 1 || len(r.Rings) > MaxRingsPerRollout {
		return fieldErr("rings", "rings must have 1 to %d entries", MaxRingsPerRollout)
	}
	seenRing := map[string]bool{}
	for i, ring := range r.Rings {
		if !ValidID(ring) || seenRing[ring] {
			return fieldErr(fmt.Sprintf("rings[%d]", i), "rings must be unique ring IDs")
		}
		seenRing[ring] = true
	}
	if len(r.RequiredEvidence) == 0 || len(r.RequiredEvidence) > len(EvidenceKinds) {
		return fieldErr("required_evidence", "required_evidence must list the evidence kinds a device needs")
	}
	seenKind := map[EvidenceKind]bool{}
	for i, k := range r.RequiredEvidence {
		if !validKind(k) || seenKind[k] {
			return fieldErr(fmt.Sprintf("required_evidence[%d]", i), "required_evidence entries must be unique evidence kinds")
		}
		seenKind[k] = true
	}
	if !seenKind[EvidenceFiles] {
		return fieldErr("required_evidence", "required_evidence must include %q", EvidenceFiles)
	}
	stale, offline := r.Freshness.StaleAfterSeconds, r.Freshness.OfflineAfterSeconds
	if stale < int64(MinStaleAfter/time.Second) || stale > int64(MaxStaleAfter/time.Second) {
		return fieldErr("freshness.stale_after_seconds", "stale_after_seconds must be from %d to %d", int64(MinStaleAfter/time.Second), int64(MaxStaleAfter/time.Second))
	}
	if offline < stale || offline > 3*int64(MaxStaleAfter/time.Second) {
		return fieldErr("freshness.offline_after_seconds", "offline_after_seconds must be from stale_after_seconds to %d", 3*int64(MaxStaleAfter/time.Second))
	}
	if r.ContentPolicy != nil {
		if err := r.ContentPolicy.validate(); err != nil {
			return err
		}
	}
	return nil
}

// hookIdentifier mirrors the hook and policy ID rules of pkg/hooks.
var hookIdentifier = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

var ruleIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

func (c *ContentPolicyRule) validate() error {
	parts := strings.Split(c.Hook, "/")
	if len(parts) != 2 || !hookIdentifier.MatchString(parts[0]) || !hookIdentifier.MatchString(parts[1]) {
		return fieldErr("content_policy.hook", "hook must be policy/hook, each part 1 to 63 lowercase letters, digits, dots, underscores or hyphens")
	}
	if c.PolicyRevision == 0 {
		return fieldErr("content_policy.policy_revision", "policy_revision must be the hook policy's revision, above 0")
	}
	if c.Phase != "request" && c.Phase != "response" {
		return fieldErr("content_policy.phase", "phase must be request or response")
	}
	if !ruleIdentifier.MatchString(c.Rule) {
		return fieldErr("content_policy.rule", "rule must be 1 to 64 letters, digits, dots, underscores, colons or hyphens")
	}
	return nil
}

// DecodeEnroll parses an enrollment request.
func DecodeEnroll(raw []byte) (EnrollRequest, error) {
	var e EnrollRequest
	if err := decodeStrict("enrollment", raw, &e); err != nil {
		return e, err
	}
	if !ValidAgentID(e.Agent) {
		return e, fieldErr("agent", "agent must be the agent registration's client ID")
	}
	if !agentfederation.ValidBindingID(e.Binding) {
		return e, fieldErr("binding", "binding must be an agent identity binding ID (lowercase DNS label)")
	}
	if !ValidID(e.Ring) {
		return e, fieldErr("ring", "ring must be a ring ID")
	}
	if !ValidOS(e.OS) {
		return e, fieldErr("os", "os must be macos, linux or windows")
	}
	return e, nil
}

// DecodeDeviceUpdate parses a device update.
func DecodeDeviceUpdate(raw []byte) (DeviceUpdate, error) {
	var u DeviceUpdate
	if err := decodeStrict("device update", raw, &u); err != nil {
		return u, err
	}
	if !ValidID(u.Ring) {
		return u, fieldErr("ring", "ring must be a ring ID")
	}
	if !ValidOS(u.OS) {
		return u, fieldErr("os", "os must be macos, linux or windows")
	}
	return u, nil
}

// DecodeDecision parses a decision request. The create action is refused.
func DecodeDecision(raw []byte) (DecisionRequest, error) {
	var d DecisionRequest
	if err := decodeStrict("decision", raw, &d); err != nil {
		return d, err
	}
	switch d.Action {
	case ActionPromote, ActionPause, ActionResume, ActionRollback, ActionComplete:
	default:
		return d, fieldErr("action", "action must be promote, pause, resume, rollback or complete")
	}
	if !text(d.Reason, MaxReasonLength) {
		return d, fieldErr("reason", "reason is required: at most %d bytes of text without control characters or surrounding space", MaxReasonLength)
	}
	return d, nil
}

// DecodeReceipt parses a receipt strictly and checks its shape.
func DecodeReceipt(raw []byte) (Receipt, error) {
	var r Receipt
	if err := decodeStrict("receipt", raw, &r); err != nil {
		return r, err
	}
	return r, r.ValidateShape()
}

// OriginOf says who must report a kind.
func OriginOf(kind EvidenceKind) Origin {
	if kind == EvidenceFiles || kind == EvidenceNetwork {
		return OriginDevice
	}
	return OriginDeveloper
}

// BodySHA256 is the hex SHA-256 of the receipt's JSON encoding.
func (r Receipt) BodySHA256() string {
	b, _ := json.Marshal(r) // a Receipt always marshals
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var filesReasons = map[string]bool{ReasonOSMismatch: true, ReasonBundleInvalid: true, ReasonUntrustedPath: true, ReasonCheckFailed: true}

func validHarness(h string) bool {
	switch h {
	case "", HarnessClaudeCode, HarnessCodex, HarnessGeminiCLI, HarnessAntigravity, HarnessBranchyard, HarnessOther:
		return true
	}
	return false
}

// ValidateShape checks the receipt envelope and the member for its kind.
func (r Receipt) ValidateShape() error {
	if !ValidReceiptID(r.ReceiptID) {
		return fieldErr("receipt_id", "receipt_id must be 8 to 128 characters of letters, digits, '.', '_', ':' or '-'")
	}
	if !validKind(r.Kind) {
		return fieldErr("kind", "kind must be files, sign_in, inference, content_policy or network")
	}
	members := []struct {
		kind EvidenceKind
		set  bool
	}{
		{EvidenceFiles, r.Files != nil},
		{EvidenceSignIn, r.SignIn != nil},
		{EvidenceInference, r.Inference != nil},
		{EvidenceContentPolicy, r.ContentPolicy != nil},
		{EvidenceNetwork, r.Network != nil},
	}
	for _, m := range members {
		if m.set && m.kind != r.Kind {
			return fieldErr(string(m.kind), "%s must not be set on a %s receipt", m.kind, r.Kind)
		}
		if !m.set && m.kind == r.Kind {
			return fieldErr(string(m.kind), "%s is required on a %s receipt", m.kind, r.Kind)
		}
	}
	if r.ObservedAt.IsZero() {
		return fieldErr("observed_at", "observed_at is required")
	}
	if r.DeviceID != "" && !ValidDeviceID(r.DeviceID) {
		return fieldErr("device_id", "device_id must be dev- and 24 lowercase hex characters")
	}
	if r.PresenceCode != "" && !ValidPresenceCode(r.PresenceCode) {
		return fieldErr("presence_code", "presence_code must be fpc_ and 32 lowercase hex characters")
	}
	switch r.Kind {
	case EvidenceFiles:
		return r.Files.validate()
	case EvidenceSignIn:
		switch r.SignIn.URLSource {
		case URLSourceContext, URLSourceFlag, URLSourceEnv, URLSourceDefault:
		default:
			return fieldErr("sign_in.url_source", "url_source must be context, --url, AIPLEX_URL or default")
		}
	case EvidenceInference:
		return r.Inference.validate("inference")
	case EvidenceContentPolicy:
		return r.ContentPolicy.validate("content_policy")
	case EvidenceNetwork:
		return r.Network.validate()
	}
	return nil
}

func (f *FilesReport) validate() error {
	switch f.Stage {
	case StagePlan, StageApply, StageVerify:
	default:
		return fieldErr("files.stage", "stage must be plan, apply or verify")
	}
	if f.Reason != "" && !filesReasons[f.Reason] {
		return fieldErr("files.reason", "reason must be OS_MISMATCH, BUNDLE_INVALID, UNTRUSTED_PATH or CHECK_FAILED")
	}
	if f.Digest == "" && f.Reason != "" {
		// A failed check may not have a digest.
	} else if !ValidDigest(f.Digest) {
		return fieldErr("files.digest", "digest must be 64 lowercase hex characters")
	}
	if f.PreviousDigest != "" && !ValidDigest(f.PreviousDigest) {
		return fieldErr("files.previous_digest", "previous_digest must be empty or 64 lowercase hex characters")
	}
	if len(f.Decisions) > MaxFileDecisions {
		return fieldErr("files.decisions", "decisions is bounded to %d entries", MaxFileDecisions)
	}
	seen := map[string]bool{}
	for i, d := range f.Decisions {
		p := fmt.Sprintf("files.decisions[%d]", i)
		if !validPath(d.Path) || seen[d.Path] {
			return fieldErr(p+".path", "path must be a unique system path of at most 512 bytes without control characters")
		}
		seen[d.Path] = true
		switch d.Action {
		case FileCurrent, FileInstall, FileReplace, FileRemove, FileConflict:
		default:
			return fieldErr(p+".action", "action must be current, install, replace, remove or conflict")
		}
	}
	return nil
}

func validPath(p string) bool {
	if p == "" || len(p) > 512 || !utf8.ValidString(p) {
		return false
	}
	for _, c := range p {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func (e *ExchangeReport) validate(member string) error {
	if !ValidRequestID(e.RequestID) {
		return fieldErr(member+".request_id", "request_id must be 1 to 128 characters of letters, digits, '.', '_', ':' or '-'")
	}
	if !validHarness(e.Harness) {
		return fieldErr(member+".harness", "harness must be empty or a known harness label")
	}
	return nil
}

func (n *NetworkReport) validate() error {
	switch n.Provider {
	case ProviderOpenAI, ProviderAnthropic, ProviderGoogle:
	default:
		return fieldErr("network.provider", "provider must be openai, anthropic or google")
	}
	switch n.Outcome {
	case NetworkBlocked, NetworkReachable:
		if n.Reason != "" {
			return fieldErr("network.reason", "reason must be empty unless outcome is failed")
		}
	case NetworkFailed:
		if n.Reason != ReasonProbeFailed {
			return fieldErr("network.reason", "reason must be %s when outcome is failed", ReasonProbeFailed)
		}
	default:
		return fieldErr("network.outcome", "outcome must be blocked, reachable or failed")
	}
	return nil
}

// ValidatePaths checks that every files path is a system path managed for os.
// Per-user paths are refused. Call it after ValidateShape.
func (r Receipt) ValidatePaths(os string) error {
	if r.Files == nil {
		return nil
	}
	for i, d := range r.Files.Decisions {
		if !mdm.IsManagedPath(os, d.Path) {
			return fieldErr(fmt.Sprintf("files.decisions[%d].path", i), "path is not a system path managed for %s", os)
		}
	}
	return nil
}

// ValidateTime checks observed_at against the server clock.
func (r Receipt) ValidateTime(now time.Time) error {
	if r.ObservedAt.After(now.Add(MaxClockSkew)) {
		return &FieldError{Field: "observed_at", Err: ErrClockSkew}
	}
	if r.ObservedAt.Before(now.Add(-MaxReceiptAge)) {
		return &FieldError{Field: "observed_at", Err: ErrTooOld}
	}
	return nil
}
