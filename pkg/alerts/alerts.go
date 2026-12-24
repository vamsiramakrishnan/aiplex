// Package alerts provides tenant-scoped proactive webhook alerting for
// QuotaPlex budget threshold crossings, budget exhaustion, aging unknown
// exposure, and policy denial spikes. Secrets are always references and
// payloads are strictly content-free.
package alerts

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hashicorp/golang-lru/v2/simplelru"
)

const (
	Kind = "alert-webhook"

	FormatGeneric   = "generic"
	FormatSlack     = "slack"
	FormatPagerDuty = "pagerduty"

	EventBudgetThreshold50    = "budget.threshold.50"
	EventBudgetThreshold80    = "budget.threshold.80"
	EventBudgetThreshold100   = "budget.threshold.100"
	EventBudgetExhausted      = "budget.exhausted"
	EventBudgetTopUpRequested = "budget.topup.requested"
	EventBudgetTopUpDecided   = "budget.topup.decided"
	EventUnknownExposure      = "quota.unknown_exposure"
	EventQuotaBindingExposure = "quota.binding_exposure_changed"
	EventProviderLimitExpiry  = "quota.provider_limit_expiry"
	EventPolicyDenial         = "policy.denial"
	EventTrustQuarantined     = "trust.quarantined"
	EventToolSchemaDrift      = "tool.schema_drift"
	EventApprovalRequired     = "approval.required"
	EventApprovalDecided      = "approval.decided"
	EventTest                 = "alert.test"

	DefaultTimeoutMS = 5000
	MaxTimeoutMS     = 30000
	MaxQueueSize     = 256
	MaxDedupeKeys    = 4096
)

var (
	idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
)

// WebhookSpec defines one tenant-scoped webhook subscription.
// SigningSecretRef is an opaque reference (never a raw secret value).
type WebhookSpec struct {
	ID               string   `json:"id"`
	DisplayName      string   `json:"display_name"`
	Enabled          bool     `json:"enabled"`
	Format           string   `json:"format"`
	URL              string   `json:"url"`
	SigningSecretRef string   `json:"signing_secret_ref,omitempty"`
	Events           []string `json:"events"`
	BudgetIDs        []string `json:"budget_ids,omitempty"`
	TimeoutMS        int      `json:"timeout_ms,omitempty"`
}

// Validate enforces strict webhook URL, format, event, and reference rules.
func (w *WebhookSpec) Validate(allowDevLoopback bool) error {
	if w == nil {
		return fmt.Errorf("webhook specification is required")
	}
	w.ID = strings.TrimSpace(w.ID)
	if !idPattern.MatchString(w.ID) {
		return fmt.Errorf("webhook id must match [a-z0-9][a-z0-9._-]{0,62}")
	}
	w.DisplayName = strings.TrimSpace(w.DisplayName)
	if w.DisplayName == "" {
		w.DisplayName = w.ID
	}
	if len(w.DisplayName) > 128 {
		return fmt.Errorf("display_name must be at most 128 bytes")
	}
	if w.Format == "" {
		w.Format = FormatGeneric
	}
	switch w.Format {
	case FormatGeneric, FormatSlack, FormatPagerDuty:
	default:
		return fmt.Errorf("format must be one of %s, %s, %s", FormatGeneric, FormatSlack, FormatPagerDuty)
	}
	w.URL = strings.TrimSpace(w.URL)
	u, err := url.Parse(w.URL)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(w.URL, "\r\n\\") || strings.Contains(u.Hostname(), "%") {
		return fmt.Errorf("webhook url must be a valid https URL")
	}
	if u.Scheme != "https" {
		ip, addrErr := netip.ParseAddr(u.Hostname())
		isLoopback := u.Hostname() == "localhost" || (addrErr == nil && ip.IsLoopback())
		if u.Scheme != "http" || !allowDevLoopback || !isLoopback {
			return fmt.Errorf("webhook url must be a valid https URL")
		}
	}
	if len(w.Events) == 0 {
		return fmt.Errorf("at least one subscribed event is required")
	}
	seen := make(map[string]bool, len(w.Events))
	cleanEvents := make([]string, 0, len(w.Events))
	for _, ev := range w.Events {
		if !ValidEventType(ev) {
			return fmt.Errorf("unknown alert event %q", ev)
		}
		if !seen[ev] {
			seen[ev] = true
			cleanEvents = append(cleanEvents, ev)
		}
	}
	w.Events = cleanEvents
	if w.SigningSecretRef != "" {
		w.SigningSecretRef = strings.TrimSpace(w.SigningSecretRef)
		if len(w.SigningSecretRef) > 256 || strings.ContainsAny(w.SigningSecretRef, " \t\r\n") {
			return fmt.Errorf("invalid signing_secret_ref")
		}
	}
	if w.TimeoutMS == 0 {
		w.TimeoutMS = DefaultTimeoutMS
	}
	if w.TimeoutMS < 500 || w.TimeoutMS > MaxTimeoutMS {
		return fmt.Errorf("timeout_ms must be between 500 and %d", MaxTimeoutMS)
	}
	return nil
}

// Subscribes reports whether the webhook matches an event and optional budget ID.
func (w WebhookSpec) Subscribes(eventType, budgetID string) bool {
	if !w.Enabled {
		return false
	}
	matchedEvent := false
	for _, e := range w.Events {
		if e == eventType {
			matchedEvent = true
			break
		}
	}
	if !matchedEvent {
		return false
	}
	if len(w.BudgetIDs) == 0 || budgetID == "" {
		return true
	}
	for _, id := range w.BudgetIDs {
		if id == budgetID {
			return true
		}
	}
	return false
}

// Event is a content-free operational alert delivered to subscribed webhooks.
type Event struct {
	ID           string            `json:"id"`
	Type         string            `json:"type"`
	Timestamp    time.Time         `json:"timestamp"`
	TenantID     string            `json:"tenant_id"`
	Severity     string            `json:"severity"`
	Title        string            `json:"title"`
	Summary      string            `json:"summary"`
	BudgetID     string            `json:"budget_id,omitempty"`
	Percent      int               `json:"percent,omitempty"`
	Currency     string            `json:"currency,omitempty"`
	Spent        string            `json:"spent,omitempty"`
	Limit        string            `json:"limit,omitempty"`
	ResourceKind string            `json:"resource_kind,omitempty"`
	ResourceID   string            `json:"resource_id,omitempty"`
	Reason       string            `json:"reason,omitempty"`
	Details      map[string]string `json:"details,omitempty"`
}

func isBoundedSingleLine(v string, max int, allowSpaces bool) bool {
	if len(v) > max || !utf8.ValidString(v) {
		return false
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
		if !allowSpaces && (r == ' ' || r == '\t') {
			return false
		}
	}
	return true
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func isBase64URLChar(b byte) bool {
	return isASCIIAlnum(b) || b == '-' || b == '_'
}

func hasAWSAccessKey(v string) bool {
	for _, prefix := range []string{"AKIA", "ASIA"} {
		offset := 0
		for {
			idx := strings.Index(v[offset:], prefix)
			if idx < 0 {
				break
			}
			pos := offset + idx
			if pos+20 <= len(v) && (pos == 0 || !isASCIIAlnum(v[pos-1])) && (pos+20 == len(v) || !isASCIIAlnum(v[pos+20])) {
				valid := true
				for j := pos + 4; j < pos+20; j++ {
					b := v[j]
					if !((b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')) {
						valid = false
						break
					}
				}
				if valid {
					return true
				}
			}
			offset = pos + len(prefix)
		}
	}
	return false
}

func hasOpenAIKey(v string) bool {
	offset := 0
	for {
		idx := strings.Index(v[offset:], "sk-")
		if idx < 0 {
			return false
		}
		pos := offset + idx
		if pos == 0 || (!isASCIIAlnum(v[pos-1]) && v[pos-1] != '_') {
			n := 0
			for j := pos + 3; j < len(v) && isBase64URLChar(v[j]); j++ {
				n++
			}
			if n >= 16 {
				return true
			}
		}
		offset = pos + 3
	}
}

func hasJWT(v string) bool {
	offset := 0
	for {
		idx := strings.Index(v[offset:], "eyJ")
		if idx < 0 {
			return false
		}
		pos := offset + idx
		if pos == 0 || !isBase64URLChar(v[pos-1]) {
			hEnd := pos + 3
			for hEnd < len(v) && isBase64URLChar(v[hEnd]) {
				hEnd++
			}
			if hEnd-pos >= 7 && hEnd+1 < len(v) && v[hEnd] == '.' && strings.HasPrefix(v[hEnd+1:], "eyJ") {
				pEnd := hEnd + 4
				for pEnd < len(v) && isBase64URLChar(v[pEnd]) {
					pEnd++
				}
				if pEnd-(hEnd+1) >= 7 {
					return true
				}
			}
		}
		offset = pos + 3
	}
}

// ContainsSensitivePattern reports whether v appears to contain prompt text,
// credentials, API keys, bearer tokens, JWTs, or PEM key blocks.
func ContainsSensitivePattern(v string) bool {
	if v == "" {
		return false
	}
	lower := strings.ToLower(v)
	for _, pat := range []string{
		"-----begin ",
		"bearer ",
		"authorization:",
		"proxy-authorization:",
		"x-api-key:",
		"x-goog-api-key:",
		"sk-ant-",
		"sk-proj-",
		"sk-live-",
		"ghp_",
		"gho_",
		"prompt:",
		"prompt=",
		"\"prompt\"",
		"system prompt",
		"user prompt",
		"system_prompt",
		"user_prompt",
		"messages:",
		"messages=[",
		"\"messages\"",
		"\"role\":\"user\"",
		"\"role\": \"user\"",
		"\"role\":\"system\"",
		"\"role\": \"system\"",
		"\"role\":\"assistant\"",
		"\"role\": \"assistant\"",
	} {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return strings.Contains(v, "AIza") || strings.Contains(v, "ya29.") ||
		hasAWSAccessKey(v) || hasOpenAIKey(v) || hasJWT(v)
}

func isForbiddenDetailKey(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "prompt", "prompts", "system_prompt", "user_prompt", "raw_prompt", "prompt_text",
		"messages", "body", "request_body", "response_body",
		"secret", "secret_key", "private_key", "client_secret",
		"access_token", "refresh_token", "id_token", "bearer",
		"api_key", "aws_access_key_id", "aws_secret_access_key",
		"password", "authorization", "cookie", "credentials":
		return true
	default:
		return false
	}
}

// ValidateContentFree ensures all alert fields remain bounded, control-free,
// and free of prompt or secret material.
func (ev Event) ValidateContentFree() error {
	if !isBoundedSingleLine(ev.ID, 128, false) || ContainsSensitivePattern(ev.ID) {
		return fmt.Errorf("invalid alert event id")
	}
	if !isBoundedSingleLine(ev.Type, 128, false) || ContainsSensitivePattern(ev.Type) {
		return fmt.Errorf("invalid alert event type")
	}
	if !isBoundedSingleLine(ev.TenantID, 512, false) || ContainsSensitivePattern(ev.TenantID) {
		return fmt.Errorf("invalid alert tenant_id")
	}
	if !isBoundedSingleLine(ev.Severity, 64, false) || ContainsSensitivePattern(ev.Severity) {
		return fmt.Errorf("invalid alert severity")
	}
	if !isBoundedSingleLine(ev.BudgetID, 256, false) || ContainsSensitivePattern(ev.BudgetID) {
		return fmt.Errorf("invalid alert budget_id")
	}
	if !isBoundedSingleLine(ev.Currency, 32, false) || !isBoundedSingleLine(ev.Spent, 64, false) || !isBoundedSingleLine(ev.Limit, 64, false) ||
		ContainsSensitivePattern(ev.Currency) || ContainsSensitivePattern(ev.Spent) || ContainsSensitivePattern(ev.Limit) {
		return fmt.Errorf("invalid alert amount field")
	}
	if !isBoundedSingleLine(ev.ResourceKind, 128, false) || ContainsSensitivePattern(ev.ResourceKind) {
		return fmt.Errorf("invalid alert resource_kind")
	}
	if !isBoundedSingleLine(ev.ResourceID, 512, false) || ContainsSensitivePattern(ev.ResourceID) {
		return fmt.Errorf("invalid alert resource_id")
	}
	if !isBoundedSingleLine(ev.Reason, 256, true) || ContainsSensitivePattern(ev.Reason) {
		return fmt.Errorf("invalid alert reason")
	}
	if !isBoundedSingleLine(ev.Title, 256, true) || ContainsSensitivePattern(ev.Title) {
		return fmt.Errorf("invalid alert title")
	}
	if !isBoundedSingleLine(ev.Summary, 1024, true) || ContainsSensitivePattern(ev.Summary) {
		return fmt.Errorf("invalid alert summary")
	}
	if len(ev.Details) > 16 {
		return fmt.Errorf("alert details exceed maximum 16 entries")
	}
	for k, v := range ev.Details {
		if k == "" || !isBoundedSingleLine(k, 64, false) || isForbiddenDetailKey(k) || ContainsSensitivePattern(k) {
			return fmt.Errorf("invalid alert detail key")
		}
		if !isBoundedSingleLine(v, 256, true) || ContainsSensitivePattern(v) {
			return fmt.Errorf("invalid alert detail value")
		}
	}
	return nil
}

// validate is ValidateContentFree plus the rule that a type is registered:
// nobody can subscribe to any other, so the alert would vanish.
func (ev Event) validate() error {
	if ev.Type != EventTest && !ValidEventType(ev.Type) {
		return fmt.Errorf("unregistered alert event type")
	}
	return ev.ValidateContentFree()
}

func cloneEvent(ev Event) Event {
	if ev.Details != nil {
		cp := make(map[string]string, len(ev.Details))
		for k, v := range ev.Details {
			cp[k] = v
		}
		ev.Details = cp
	}
	return ev
}

// NewEventID returns a random alert delivery ID.
func NewEventID() string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("alrt_%d", time.Now().UnixNano())
	}
	return "alrt_" + hex.EncodeToString(b[:])
}

// FormatPayload renders the outbound JSON body for Generic, Slack, or PagerDuty.
func FormatPayload(format string, ev Event) ([]byte, error) {
	if err := ev.ValidateContentFree(); err != nil {
		return nil, err
	}
	switch format {
	case FormatSlack:
		return formatSlackPayload(ev)
	case FormatPagerDuty:
		return formatPagerDutyPayload(ev)
	default:
		return json.Marshal(ev)
	}
}

func formatSlackPayload(ev Event) ([]byte, error) {
	escapeTicks := func(s string) string { return strings.ReplaceAll(s, "`", "'") }
	meta := fmt.Sprintf("*Tenant:* `%s` · *Event:* `%s` · *Severity:* `%s`", ev.TenantID, ev.Type, ev.Severity)
	if ev.BudgetID != "" {
		meta += fmt.Sprintf(" · *Budget:* `%s`", escapeTicks(ev.BudgetID))
	}
	if ev.ResourceKind != "" || ev.ResourceID != "" {
		resLabel := strings.Trim(ev.ResourceKind+"/"+ev.ResourceID, "/")
		meta += fmt.Sprintf(" · *Resource:* `%s`", escapeTicks(resLabel))
	}
	if ev.Reason != "" {
		meta += fmt.Sprintf(" · *Reason:* `%s`", escapeTicks(ev.Reason))
	}
	if len(ev.Details) > 0 {
		keys := make([]string, 0, len(ev.Details))
		for k := range ev.Details {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if ev.Details[k] != "" {
				meta += fmt.Sprintf(" · *%s:* `%s`", escapeTicks(k), escapeTicks(ev.Details[k]))
			}
		}
	}
	body := map[string]any{
		"text": fmt.Sprintf("[%s] %s (%s): %s", strings.ToUpper(ev.Severity), ev.Title, ev.TenantID, ev.Summary),
		"blocks": []map[string]any{
			{
				"type": "header",
				"text": map[string]string{"type": "plain_text", "text": ev.Title},
			},
			{
				"type": "section",
				"text": map[string]string{
					"type": "mrkdwn",
					"text": fmt.Sprintf("%s\n%s", meta, ev.Summary),
				},
			},
		},
	}
	return json.Marshal(body)
}

func formatPagerDutyPayload(ev Event) ([]byte, error) {
	pdSeverity := "warning"
	if ev.Severity == "critical" || ev.Type == EventBudgetExhausted || ev.Type == EventBudgetThreshold100 || (ev.Severity == "" && ev.Type == EventTrustQuarantined) {
		pdSeverity = "critical"
	} else if ev.Severity == "info" {
		pdSeverity = "info"
	}
	dedupKey := fmt.Sprintf("aiplex:%s:%s:%s", ev.TenantID, ev.Type, ev.BudgetID)
	if ev.ResourceKind != "" || ev.ResourceID != "" {
		dedupKey = fmt.Sprintf("aiplex:%s:%s:%s:%s:%s", ev.TenantID, ev.Type, ev.BudgetID, ev.ResourceKind, ev.ResourceID)
	}
	if ev.Type == EventToolSchemaDrift && ev.Details["tool_name"] != "" {
		dedupKey += ":" + ev.Details["tool_name"]
	}
	customDetails := map[string]any{
		"tenant_id": ev.TenantID,
		"event":     ev.Type,
	}
	if ev.BudgetID != "" {
		customDetails["budget_id"] = ev.BudgetID
	}
	if ev.Percent != 0 {
		customDetails["percent"] = ev.Percent
	}
	if ev.Spent != "" {
		customDetails["spent"] = ev.Spent
	}
	if ev.Limit != "" {
		customDetails["limit"] = ev.Limit
	}
	if ev.Currency != "" {
		customDetails["currency"] = ev.Currency
	}
	if ev.ResourceKind != "" {
		customDetails["resource_kind"] = ev.ResourceKind
	}
	if ev.ResourceID != "" {
		customDetails["resource_id"] = ev.ResourceID
	}
	if ev.Reason != "" {
		customDetails["reason"] = ev.Reason
	}
	if len(ev.Details) > 0 {
		details := make(map[string]string, len(ev.Details))
		for k, v := range ev.Details {
			details[k] = v
		}
		customDetails["details"] = details
	}
	body := map[string]any{
		"event_action": "trigger",
		"dedup_key":    dedupKey,
		"payload": map[string]any{
			"summary":        fmt.Sprintf("[%s] %s: %s", ev.TenantID, ev.Title, ev.Summary),
			"source":         "aiplex-control-plane",
			"severity":       pdSeverity,
			"timestamp":      ev.Timestamp.UTC().Format(time.RFC3339),
			"custom_details": customDetails,
		},
	}
	return json.Marshal(body)
}

// SignPayload returns the hex HMAC-SHA256 signature for X-Aiplex-Signature-256.
func SignPayload(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// DeliveryResult reports one webhook HTTP attempt.
type DeliveryResult struct {
	WebhookID  string `json:"webhook_id"`
	EventID    string `json:"event_id"`
	StatusCode int    `json:"status_code"`
	Delivered  bool   `json:"delivered"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

// SecretResolver resolves a secret reference into a signing key when configured.
type SecretResolver func(ctx context.Context, tenant, ref string) (string, error)

// WebhookLister lists enabled webhook specs for a tenant.
type WebhookLister func(ctx context.Context, tenant string) ([]WebhookSpec, error)

// EventSink accepts content-free operational alert events without blocking.
type EventSink interface {
	Enqueue(ev Event) bool
}

var (
	_ EventSink = (*Dispatcher)(nil)
	_ EventSink = (*DeduplicatingSink)(nil)
)

// fingerprint identifies what an event says. Two events are the same when they
// differ only in ID, time, wording and the amount spent so far. A field that is
// added later is part of the fingerprint without further work: forgetting to
// exclude one costs a duplicate, never an alert.
func fingerprint(ev Event) [sha256.Size]byte {
	ev.ID, ev.Timestamp, ev.Title, ev.Summary, ev.Spent = "", time.Time{}, "", "", ""
	raw, _ := json.Marshal(ev) // strings, ints and a string map always encode, map keys sorted
	return sha256.Sum256(raw)
}

// DeduplicatingSink wraps an EventSink and suppresses an event when the same
// one (see fingerprint) was accepted within window. It remembers at most
// MaxDedupeKeys (4096) events. Any other severity, state, reason, limit or
// resource is another event and passes.
type DeduplicatingSink struct {
	next       EventSink
	window     time.Duration
	maxEntries int
	clock      func() time.Time

	mu sync.Mutex
	// keys maps each accepted event to the end of its window. Lookups use Peek,
	// so the order stays the order of acceptance and the oldest is evicted.
	keys *simplelru.LRU[[sha256.Size]byte, time.Time]
}

// NewDeduplicatingSink creates a thread-safe deduplicating EventSink wrapping next.
func NewDeduplicatingSink(next EventSink, window time.Duration, clock ...func() time.Time) *DeduplicatingSink {
	if window < 0 {
		window = 0
	}
	clk := time.Now
	if len(clock) > 0 && clock[0] != nil {
		clk = clock[0]
	}
	return &DeduplicatingSink{
		next:       next,
		window:     window,
		maxEntries: MaxDedupeKeys,
		clock:      clk,
	}
}

func (s *DeduplicatingSink) now() time.Time {
	if s != nil && s.clock != nil {
		return s.clock().UTC()
	}
	return time.Now().UTC()
}

func (s *DeduplicatingSink) purgeExpiredLocked(now time.Time) {
	for _, key := range s.keys.Keys() {
		if expiresAt, ok := s.keys.Peek(key); ok && !now.Before(expiresAt) {
			s.keys.Remove(key)
		}
	}
}

// Enqueue forwards ev to the wrapped EventSink unless an identical
// deduplication key was accepted within the deduplication window, or ev fails
// content-free validation.
func (s *DeduplicatingSink) Enqueue(ev Event) bool {
	if s == nil || s.next == nil {
		return false
	}
	if err := ev.validate(); err != nil {
		refuse(ev, err)
		return false
	}
	ev = cloneEvent(ev)
	now := s.now()
	if ev.Timestamp.IsZero() {
		ev.Timestamp = now
	}
	if s.window <= 0 {
		return s.next.Enqueue(ev)
	}
	k := fingerprint(ev)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maxEntries <= 0 {
		s.maxEntries = MaxDedupeKeys
	}
	if s.keys == nil {
		keys, err := simplelru.NewLRU[[sha256.Size]byte, time.Time](s.maxEntries, nil)
		if err != nil {
			return false
		}
		s.keys = keys
	}
	if expiresAt, ok := s.keys.Peek(k); ok {
		if now.Before(expiresAt) {
			return false
		}
		s.keys.Remove(k)
	}
	if !s.next.Enqueue(ev) {
		return false
	}
	if s.keys.Len() >= s.maxEntries {
		s.purgeExpiredLocked(now)
	}
	// Add evicts the oldest accepted key when the cache is still full.
	s.keys.Add(k, now.Add(s.window))
	return true
}

// Len returns the number of deduplication keys currently tracked.
func (s *DeduplicatingSink) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keys == nil {
		return 0
	}
	return s.keys.Len()
}
