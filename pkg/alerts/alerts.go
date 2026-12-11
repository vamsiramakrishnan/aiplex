// Package alerts provides tenant-scoped proactive webhook alerting for
// QuotaPlex budget threshold crossings, budget exhaustion, aging unknown
// exposure, and policy denial spikes. Secrets are always references and
// payloads are strictly content-free.
package alerts

import (
	"bytes"
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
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
	allEvents = map[string]bool{
		EventBudgetThreshold50:    true,
		EventBudgetThreshold80:    true,
		EventBudgetThreshold100:   true,
		EventBudgetExhausted:      true,
		EventBudgetTopUpRequested: true,
		EventBudgetTopUpDecided:   true,
		EventUnknownExposure:      true,
		EventPolicyDenial:         true,
		EventTrustQuarantined:     true,
		EventToolSchemaDrift:      true,
		EventApprovalRequired:     true,
		EventApprovalDecided:      true,
	}
)

// ValidEventType reports whether eventType is a recognized subscribable alert event type.
func ValidEventType(eventType string) bool {
	return allEvents[eventType]
}

// AllEventTypes returns the list of subscribable alert event types.
func AllEventTypes() []string {
	return []string{
		EventBudgetThreshold50,
		EventBudgetThreshold80,
		EventBudgetThreshold100,
		EventBudgetExhausted,
		EventBudgetTopUpRequested,
		EventBudgetTopUpDecided,
		EventUnknownExposure,
		EventPolicyDenial,
		EventTrustQuarantined,
		EventToolSchemaDrift,
		EventApprovalRequired,
		EventApprovalDecided,
	}
}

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
		return fmt.Errorf("display_name must be <= 128 characters")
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
		if !allEvents[ev] {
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

type dedupKey struct {
	tenantID     string
	eventType    string
	budgetID     string
	resourceKind string
	resourceID   string
	toolName     string
}

type dedupEntry struct {
	key       dedupKey
	expiresAt time.Time
}

// DeduplicatingSink wraps an EventSink and suppresses duplicate
// (TenantID, Type, BudgetID, ResourceKind, ResourceID[, tool_name]) events
// within window, using a bounded cache of at most MaxDedupeKeys (4096) keys.
type DeduplicatingSink struct {
	next       EventSink
	window     time.Duration
	maxEntries int
	clock      func() time.Time

	mu      sync.Mutex
	order   *list.List
	entries map[dedupKey]*list.Element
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
		order:      list.New(),
		entries:    make(map[dedupKey]*list.Element),
	}
}

func (s *DeduplicatingSink) now() time.Time {
	if s != nil && s.clock != nil {
		return s.clock().UTC()
	}
	return time.Now().UTC()
}

func (s *DeduplicatingSink) purgeExpiredLocked(now time.Time) {
	for el := s.order.Front(); el != nil; {
		next := el.Next()
		entry := el.Value.(*dedupEntry)
		if !now.Before(entry.expiresAt) {
			s.order.Remove(el)
			delete(s.entries, entry.key)
		}
		el = next
	}
}

// Enqueue forwards ev to the wrapped EventSink unless an identical
// deduplication key was accepted within the deduplication window, or ev fails
// content-free validation.
func (s *DeduplicatingSink) Enqueue(ev Event) bool {
	if s == nil || s.next == nil {
		return false
	}
	if err := ev.ValidateContentFree(); err != nil {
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

	toolName := ""
	if ev.Type == EventToolSchemaDrift {
		toolName = ev.Details["tool_name"]
	}
	k := dedupKey{
		tenantID:     ev.TenantID,
		eventType:    ev.Type,
		budgetID:     ev.BudgetID,
		resourceKind: ev.ResourceKind,
		resourceID:   ev.ResourceID,
		toolName:     toolName,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maxEntries <= 0 {
		s.maxEntries = MaxDedupeKeys
	}
	if s.order == nil {
		s.order = list.New()
	}
	if s.entries == nil {
		s.entries = make(map[dedupKey]*list.Element)
	}
	if el, ok := s.entries[k]; ok {
		entry := el.Value.(*dedupEntry)
		if now.Before(entry.expiresAt) {
			return false
		}
		s.order.Remove(el)
		delete(s.entries, k)
	}
	if !s.next.Enqueue(ev) {
		return false
	}
	if len(s.entries) >= s.maxEntries {
		s.purgeExpiredLocked(now)
		for len(s.entries) >= s.maxEntries {
			oldest := s.order.Front()
			if oldest == nil {
				break
			}
			oldEntry := oldest.Value.(*dedupEntry)
			s.order.Remove(oldest)
			delete(s.entries, oldEntry.key)
		}
	}
	el := s.order.PushBack(&dedupEntry{
		key:       k,
		expiresAt: now.Add(s.window),
	})
	s.entries[k] = el
	return true
}

// Len returns the number of deduplication keys currently tracked.
func (s *DeduplicatingSink) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

const maxAlertCachedClients = 256

// Dispatcher delivers alert events asynchronously with bounded concurrency and
// SSRF protection via endpointpolicy.
type Dispatcher struct {
	lister           WebhookLister
	resolveSecret    SecretResolver
	allowDevLoopback bool
	client           *http.Client
	clientsMu        sync.Mutex
	clients          map[string]*http.Client
	queue            chan Event
	stopOnce         sync.Once
	done             chan struct{}
	workerDone       chan struct{}
}

// NewDispatcher creates and starts a bounded async webhook dispatcher.
func NewDispatcher(lister WebhookLister, resolveSecret SecretResolver, allowDevLoopback bool) *Dispatcher {
	d := &Dispatcher{
		lister:           lister,
		resolveSecret:    resolveSecret,
		allowDevLoopback: allowDevLoopback,
		clients:          make(map[string]*http.Client),
		queue:            make(chan Event, MaxQueueSize),
		done:             make(chan struct{}),
		workerDone:       make(chan struct{}),
	}
	go d.run()
	return d
}

// Enqueue queues an event without blocking callers; drops when full or invalid.
func (d *Dispatcher) Enqueue(ev Event) bool {
	if d == nil {
		return false
	}
	if err := ev.ValidateContentFree(); err != nil {
		return false
	}
	ev = cloneEvent(ev)
	if ev.ID == "" {
		ev.ID = NewEventID()
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	select {
	case d.queue <- ev:
		return true
	default:
		return false
	}
}

// Close stops background delivery, waits for the worker to exit, and closes
// idle pooled connections.
func (d *Dispatcher) Close() {
	if d == nil {
		return
	}
	d.stopOnce.Do(func() {
		if d.done != nil {
			close(d.done)
		}
	})
	if d.workerDone != nil {
		<-d.workerDone
	}
	d.clientsMu.Lock()
	for origin, c := range d.clients {
		c.CloseIdleConnections()
		delete(d.clients, origin)
	}
	d.clientsMu.Unlock()
}

func (d *Dispatcher) run() {
	defer close(d.workerDone)
	for {
		select {
		case <-d.done:
			return
		case ev := <-d.queue:
			if d.lister == nil {
				continue
			}
			listCtx, listCancel := context.WithTimeout(context.Background(), 5*time.Second)
			webhooks, err := d.lister(listCtx, ev.TenantID)
			listCancel()
			if err != nil {
				slog.Warn("alert webhook listing failed", "tenant_id", ev.TenantID, "event", ev.Type, "error", err)
				continue
			}
			for _, wh := range webhooks {
				if !wh.Subscribes(ev.Type, ev.BudgetID) {
					continue
				}
				whTimeout := time.Duration(wh.TimeoutMS) * time.Millisecond
				if whTimeout <= 0 {
					whTimeout = time.Duration(DefaultTimeoutMS) * time.Millisecond
				}
				whCtx, whCancel := context.WithTimeout(context.Background(), whTimeout+time.Second)
				if _, derr := d.Deliver(whCtx, wh, ev); derr != nil {
					slog.Warn("alert webhook delivery failed", "webhook_id", wh.ID, "tenant_id", ev.TenantID, "event", ev.Type, "error", derr)
				}
				whCancel()
			}
		}
	}
}

func (d *Dispatcher) clientForOrigin(origin, rawURL string) (client *http.Client, ephemeral bool, resErrMsg string, err error) {
	if d != nil && d.client != nil {
		return d.client, false, "", nil
	}
	allowLoopback := d != nil && d.allowDevLoopback
	polCfg := endpointpolicy.Config{
		AllowedOrigins: []string{origin},
		AllowLoopback:  allowLoopback,
	}
	pol, perr := endpointpolicy.New(polCfg)
	if perr != nil {
		return nil, false, "webhook endpoint policy failed", perr
	}
	if verr := pol.ValidateURL(rawURL); verr != nil {
		return nil, false, "webhook destination blocked by endpoint policy", verr
	}
	if d == nil {
		c, cerr := endpointpolicy.NewClient(polCfg)
		if cerr != nil {
			return nil, false, "webhook HTTP client failed", cerr
		}
		return c, true, "", nil
	}
	d.clientsMu.Lock()
	if d.clients == nil {
		d.clients = make(map[string]*http.Client)
	}
	if cached, ok := d.clients[origin]; ok {
		d.clientsMu.Unlock()
		return cached, false, "", nil
	}
	d.clientsMu.Unlock()

	c, cerr := endpointpolicy.NewClient(polCfg)
	if cerr != nil {
		return nil, false, "webhook HTTP client failed", cerr
	}
	d.clientsMu.Lock()
	defer d.clientsMu.Unlock()
	if existing, ok := d.clients[origin]; ok {
		c.CloseIdleConnections()
		return existing, false, "", nil
	}
	if len(d.clients) < maxAlertCachedClients {
		d.clients[origin] = c
		return c, false, "", nil
	}
	return c, true, "", nil
}

// Deliver performs one synchronous SSRF-guarded webhook POST.
func (d *Dispatcher) Deliver(ctx context.Context, wh WebhookSpec, ev Event) (DeliveryResult, error) {
	start := time.Now()
	res := DeliveryResult{WebhookID: wh.ID, EventID: ev.ID}
	u, err := url.Parse(wh.URL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		res.Error = "invalid webhook URL"
		return res, fmt.Errorf("%s", res.Error)
	}
	payload, err := FormatPayload(wh.Format, ev)
	if err != nil {
		res.Error = "failed to format payload"
		return res, err
	}

	client, ephemeral, errMsg, err := d.clientForOrigin(u.Scheme+"://"+u.Host, wh.URL)
	if err != nil {
		res.Error = errMsg
		return res, err
	}
	if ephemeral {
		defer client.CloseIdleConnections()
	}

	timeout := time.Duration(wh.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(DefaultTimeoutMS) * time.Millisecond
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, wh.URL, bytes.NewReader(payload))
	if err != nil {
		res.Error = "failed to build request"
		return res, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "AIPlex-Alerts/1.0")
	req.Header.Set("X-Aiplex-Event", ev.Type)
	req.Header.Set("X-Aiplex-Delivery", ev.ID)

	if wh.SigningSecretRef != "" {
		if d == nil || d.resolveSecret == nil {
			res.Error = "signing secret reference unavailable"
			res.DurationMS = time.Since(start).Milliseconds()
			return res, errors.New("signing secret resolver unavailable")
		}
		secret, serr := d.resolveSecret(reqCtx, ev.TenantID, wh.SigningSecretRef)
		if serr != nil {
			res.Error = "signing secret reference unavailable"
			res.DurationMS = time.Since(start).Milliseconds()
			return res, serr
		}
		req.Header.Set("X-Aiplex-Signature-256", SignPayload(secret, payload))
	}

	resp, err := client.Do(req)
	res.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		res.Error = "delivery failed"
		return res, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	res.StatusCode = resp.StatusCode
	res.Delivered = resp.StatusCode >= 200 && resp.StatusCode < 300
	if !res.Delivered {
		res.Error = fmt.Sprintf("webhook returned HTTP %d", resp.StatusCode)
	}
	return res, nil
}
