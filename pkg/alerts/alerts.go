// Package alerts provides tenant-scoped proactive webhook alerting for
// QuotaPlex budget threshold crossings, budget exhaustion, aging unknown
// exposure, and policy denial spikes. Secrets are always references and
// payloads are strictly content-free.
package alerts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
)

const (
	Kind = "alert-webhook"

	FormatGeneric   = "generic"
	FormatSlack     = "slack"
	FormatPagerDuty = "pagerduty"

	EventBudgetThreshold50  = "budget.threshold.50"
	EventBudgetThreshold80  = "budget.threshold.80"
	EventBudgetThreshold100 = "budget.threshold.100"
	EventBudgetExhausted    = "budget.exhausted"
	EventUnknownExposure    = "quota.unknown_exposure"
	EventPolicyDenial       = "policy.denial"
	EventTest               = "alert.test"

	DefaultTimeoutMS = 5000
	MaxTimeoutMS     = 30000
	MaxQueueSize     = 256
)

var (
	idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	allEvents = map[string]bool{
		EventBudgetThreshold50:  true,
		EventBudgetThreshold80:  true,
		EventBudgetThreshold100: true,
		EventBudgetExhausted:    true,
		EventUnknownExposure:    true,
		EventPolicyDenial:       true,
	}
)

// AllEventTypes returns the list of subscribable alert event types.
func AllEventTypes() []string {
	return []string{
		EventBudgetThreshold50,
		EventBudgetThreshold80,
		EventBudgetThreshold100,
		EventBudgetExhausted,
		EventUnknownExposure,
		EventPolicyDenial,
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
	if err != nil || u.Host == "" || (u.Scheme != "https" && (!allowDevLoopback || u.Scheme != "http")) {
		return fmt.Errorf("webhook url must be a valid https URL")
	}
	if u.User != nil {
		return fmt.Errorf("webhook url must not embed credentials")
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
	ID        string            `json:"id"`
	Type      string            `json:"type"`
	Timestamp time.Time         `json:"timestamp"`
	TenantID  string            `json:"tenant_id"`
	Severity  string            `json:"severity"`
	Title     string            `json:"title"`
	Summary   string            `json:"summary"`
	BudgetID  string            `json:"budget_id,omitempty"`
	Percent   int               `json:"percent,omitempty"`
	Currency  string            `json:"currency,omitempty"`
	Spent     string            `json:"spent,omitempty"`
	Limit     string            `json:"limit,omitempty"`
	Details   map[string]string `json:"details,omitempty"`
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
	switch format {
	case FormatSlack:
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
						"text": fmt.Sprintf("*Tenant:* `%s` · *Event:* `%s` · *Severity:* `%s`\n%s", ev.TenantID, ev.Type, ev.Severity, ev.Summary),
					},
				},
			},
		}
		return json.Marshal(body)
	case FormatPagerDuty:
		pdSeverity := "warning"
		if ev.Severity == "critical" || ev.Type == EventBudgetExhausted || ev.Type == EventBudgetThreshold100 {
			pdSeverity = "critical"
		} else if ev.Severity == "info" {
			pdSeverity = "info"
		}
		body := map[string]any{
			"event_action": "trigger",
			"dedup_key":    fmt.Sprintf("aiplex:%s:%s:%s", ev.TenantID, ev.Type, ev.BudgetID),
			"payload": map[string]any{
				"summary":   fmt.Sprintf("[%s] %s: %s", ev.TenantID, ev.Title, ev.Summary),
				"source":    "aiplex-control-plane",
				"severity":  pdSeverity,
				"timestamp": ev.Timestamp.UTC().Format(time.RFC3339),
				"custom_details": map[string]any{
					"tenant_id": ev.TenantID,
					"event":     ev.Type,
					"budget_id": ev.BudgetID,
					"percent":   ev.Percent,
					"spent":     ev.Spent,
					"limit":     ev.Limit,
					"currency":  ev.Currency,
				},
			},
		}
		return json.Marshal(body)
	default:
		return json.Marshal(ev)
	}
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

// Dispatcher delivers alert events asynchronously with bounded concurrency and
// SSRF protection via endpointpolicy.
type Dispatcher struct {
	lister           WebhookLister
	resolveSecret    SecretResolver
	allowDevLoopback bool
	client           *http.Client
	queue            chan Event
	stopOnce         sync.Once
	done             chan struct{}
}

// NewDispatcher creates and starts a bounded async webhook dispatcher.
func NewDispatcher(lister WebhookLister, resolveSecret SecretResolver, allowDevLoopback bool) *Dispatcher {
	d := &Dispatcher{
		lister:           lister,
		resolveSecret:    resolveSecret,
		allowDevLoopback: allowDevLoopback,
		queue:            make(chan Event, MaxQueueSize),
		done:             make(chan struct{}),
	}
	go d.run()
	return d
}

// Enqueue queues an event without blocking callers; drops when full.
func (d *Dispatcher) Enqueue(ev Event) bool {
	if d == nil {
		return false
	}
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

// Close stops background delivery.
func (d *Dispatcher) Close() {
	if d == nil {
		return
	}
	d.stopOnce.Do(func() { close(d.done) })
}

func (d *Dispatcher) run() {
	for {
		select {
		case <-d.done:
			return
		case ev := <-d.queue:
			if d.lister == nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			webhooks, err := d.lister(ctx, ev.TenantID)
			if err == nil {
				for _, wh := range webhooks {
					if wh.Subscribes(ev.Type, ev.BudgetID) {
						_, _ = d.Deliver(ctx, wh, ev)
					}
				}
			}
			cancel()
		}
	}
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

	client := d.client
	if client == nil {
		polCfg := endpointpolicy.Config{
			AllowedOrigins: []string{u.Scheme + "://" + u.Host},
			AllowLoopback:  d.allowDevLoopback,
		}
		pol, perr := endpointpolicy.New(polCfg)
		if perr != nil {
			res.Error = "webhook endpoint policy failed"
			return res, perr
		}
		if verr := pol.ValidateURL(wh.URL); verr != nil {
			res.Error = "webhook destination blocked by endpoint policy"
			return res, verr
		}
		c, cerr := endpointpolicy.NewClient(polCfg)
		if cerr != nil {
			res.Error = "webhook HTTP client failed"
			return res, cerr
		}
		client = c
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

	if wh.SigningSecretRef != "" && d.resolveSecret != nil {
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
	defer resp.Body.Close()
	res.StatusCode = resp.StatusCode
	res.Delivered = resp.StatusCode >= 200 && resp.StatusCode < 300
	if !res.Delivered {
		res.Error = fmt.Sprintf("webhook returned HTTP %d", resp.StatusCode)
	}
	return res, nil
}
