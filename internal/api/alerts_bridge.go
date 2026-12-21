package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
)

type alertSinkContextKey struct{}

func (h *ConnectedHandler) alertSink() alerts.EventSink {
	if h == nil {
		return nil
	}
	return h.Alerts
}

func withAlertSink(ctx context.Context, sink alerts.EventSink) context.Context {
	if sink == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, alertSinkContextKey{}, sink)
}

func alertSinkFromContext(ctx context.Context) alerts.EventSink {
	if ctx == nil {
		return nil
	}
	sink, _ := ctx.Value(alertSinkContextKey{}).(alerts.EventSink)
	return sink
}

// sanitizeAlertField ensures a string is safe, bounded, single-line, and
// strictly free of credentials/tokens/prompts before placing it in an alert.
func sanitizeAlertField(value string, maxLen int, allowSpaces bool, fallback string) string {
	var b strings.Builder
	b.Grow(min(len(value), maxLen))
	for _, r := range value {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			if allowSpaces {
				r = ' '
			} else {
				continue
			}
		}
		if !allowSpaces && (r == ' ' || r == '\t') {
			r = '_'
		}
		if b.Len()+utf8.RuneLen(r) > maxLen {
			break
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" {
		return fallback
	}
	if alerts.ContainsSensitivePattern(cleaned) {
		return fallback
	}
	return cleaned
}

func enqueueValidatedAlert(sink alerts.EventSink, ev alerts.Event) {
	if sink == nil {
		return
	}
	if ev.ID == "" {
		ev.ID = alerts.NewEventID()
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.ValidateContentFree() != nil {
		return
	}
	_ = sink.Enqueue(ev)
}

func emitPolicyDenialAlert(sink alerts.EventSink, tenant, resourceKind, resourceID, reason string) {
	emitPolicyDenialAlertWithTitle(sink, tenant, "Access policy denied", "policy", "access policy denied", resourceKind, resourceID, reason, time.Time{})
}

func emitMarketplacePolicyDenialAlert(sink alerts.EventSink, tenant, resourceKind, resourceID, reason string, at time.Time) {
	emitPolicyDenialAlertWithTitle(sink, tenant, "Marketplace policy denial", "marketplace", "access policy denied", resourceKind, resourceID, reason, at)
}

func emitPolicyDenialAlertWithTitle(sink alerts.EventSink, tenant, title, defaultKind, defaultReason, resourceKind, resourceID, reason string, at time.Time) {
	if sink == nil {
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	if t == "" {
		return
	}
	rk := sanitizeAlertField(resourceKind, 128, false, defaultKind)
	ri := sanitizeAlertField(resourceID, 512, false, "unknown")
	rs := sanitizeAlertField(reason, 256, true, defaultReason)
	tl := sanitizeAlertField(title, 256, true, "Access policy denied")
	var ts time.Time
	if !at.IsZero() {
		ts = at.UTC()
	}
	enqueueValidatedAlert(sink, alerts.Event{
		Type:         alerts.EventPolicyDenial,
		Timestamp:    ts,
		TenantID:     t,
		Severity:     "warning",
		Title:        tl,
		Summary:      sanitizeAlertField(fmt.Sprintf("%s %s denied (%s)", rk, ri, rs), 1024, true, tl),
		ResourceKind: rk,
		ResourceID:   ri,
		Reason:       rs,
	})
}

func emitBudgetThresholdAlert(sink alerts.EventSink, tenant, budgetID string, percent int, spent, limit, currency string) {
	if sink == nil || percent < 50 {
		return
	}
	var evType, severity string
	switch {
	case percent >= 100:
		evType = alerts.EventBudgetThreshold100
		severity = "critical"
	case percent >= 80:
		evType = alerts.EventBudgetThreshold80
		severity = "warning"
	default:
		evType = alerts.EventBudgetThreshold50
		severity = "info"
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	bID := sanitizeAlertField(budgetID, 256, false, "")
	if t == "" || bID == "" {
		return
	}
	cur := sanitizeAlertField(currency, 32, false, "units")
	sp := sanitizeAlertField(spent, 64, false, "0")
	lim := sanitizeAlertField(limit, 64, false, "0")
	enqueueValidatedAlert(sink, alerts.Event{
		Type:     evType,
		TenantID: t,
		Severity: severity,
		Title:    fmt.Sprintf("Budget reached %d%% threshold", percent),
		Summary:  sanitizeAlertField(fmt.Sprintf("Budget %s reached %d%% (%s / %s %s)", bID, percent, sp, lim, cur), 1024, true, "Budget threshold reached"),
		BudgetID: bID,
		Percent:  percent,
		Spent:    sp,
		Limit:    lim,
		Currency: cur,
	})
}

func emitBudgetExhaustedAlert(sink alerts.EventSink, tenant string, dec quotaplex.Decision, bd budgetDraws) {
	if sink == nil {
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	bID := sanitizeAlertField(dec.BudgetID, 256, false, "")
	if t == "" || bID == "" {
		return
	}
	ev := alerts.Event{
		Type:     alerts.EventBudgetExhausted,
		TenantID: t,
		Severity: "critical",
		BudgetID: bID,
		Title:    "Budget refused a reservation",
		Summary:  fmt.Sprintf("Budget %s could not cover the requested reservation", bID),
	}
	if d, ok := bd.deniedDraw(dec); ok {
		ev.Currency = d.Unit
		if d.Unit == quotaplex.DrawCost {
			ev.Currency = d.Currency
		}
		ev.Limit = budgets.FormatAmount(d.Limit, d.Scale)
		if dec.Shortfall.Available > 0 {
			ev.Summary = fmt.Sprintf("Budget %s has %s remaining and needs %s for this reservation", bID, drawAmountText(d, dec.Shortfall.Available), drawAmountText(d, dec.Shortfall.Reservation))
		} else {
			ev.Title = "Budget exhausted"
			ev.Summary = fmt.Sprintf("Budget %s exhausted (%s %s limit)", bID, ev.Limit, ev.Currency)
			ev.Percent = 100
		}
	}
	enqueueValidatedAlert(sink, ev)
}

func emitTrustQuarantinedAlert(sink alerts.EventSink, tenant, plane, resourceID, digest, reason string) {
	if sink == nil {
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	if t == "" {
		return
	}
	rk := sanitizeAlertField(plane, 128, false, "trust")
	ri := sanitizeAlertField(resourceID, 512, false, "unknown")
	rs := sanitizeAlertField(reason, 256, true, "quarantined")
	dig := sanitizeAlertField(digest, 256, false, "")
	var details map[string]string
	if dig != "" {
		details = map[string]string{"digest": dig}
	}
	enqueueValidatedAlert(sink, alerts.Event{
		Type:         alerts.EventTrustQuarantined,
		TenantID:     t,
		Severity:     "critical",
		Title:        "Resource quarantined",
		Summary:      sanitizeAlertField(fmt.Sprintf("%s %s quarantined (%s)", rk, ri, rs), 1024, true, "Resource quarantined"),
		ResourceKind: rk,
		ResourceID:   ri,
		Reason:       rs,
		Details:      details,
	})
}

func emitToolSchemaDriftAlert(sink alerts.EventSink, tenant, connID, toolName, kind string) {
	if sink == nil {
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	if t == "" {
		return
	}
	ci := sanitizeAlertField(connID, 512, false, "unknown")
	tn := sanitizeAlertField(toolName, 256, false, "unknown")
	kd := sanitizeAlertField(kind, 128, false, "schema_drift")
	enqueueValidatedAlert(sink, alerts.Event{
		Type:         alerts.EventToolSchemaDrift,
		TenantID:     t,
		Severity:     "warning",
		Title:        "MCP tool schema drift detected",
		Summary:      sanitizeAlertField(fmt.Sprintf("Tool connection %s detected %s on %s", ci, kd, tn), 1024, true, "Tool schema drift detected"),
		ResourceKind: "tool-connection",
		ResourceID:   ci,
		Reason:       sanitizeAlertField(kd+": "+tn, 256, true, kd),
		Details: map[string]string{
			"tool_name":  tn,
			"drift_kind": kd,
		},
	})
}

func emitApprovalRequiredAlert(sink alerts.EventSink, tenant string, req elevation.Request) {
	if sink == nil {
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	if t == "" {
		return
	}
	eid := sanitizeAlertField(req.ID, 128, false, "unknown")
	plane := sanitizeAlertField(req.Plane, 64, false, "policy")
	resID := sanitizeAlertField(req.ResourceID, 512, false, "unknown")
	uri := sanitizeAlertField(req.CanonicalURI, 512, false, "")
	princ := sanitizeAlertField(req.PrincipalID, 256, false, "unknown")
	pol := sanitizeAlertField(req.PolicyID, 128, false, "")
	rule := sanitizeAlertField(req.RuleID, 128, false, "")
	details := map[string]string{
		"elevation_id": eid,
		"principal_id": princ,
	}
	if uri != "" {
		details["canonical_uri"] = uri
	}
	if pol != "" {
		details["policy_id"] = pol
	}
	if rule != "" {
		details["rule_id"] = rule
	}
	reason := "require_approval"
	if rule != "" {
		reason = "rule:" + rule
	}
	enqueueValidatedAlert(sink, alerts.Event{
		Type:         alerts.EventApprovalRequired,
		TenantID:     t,
		Severity:     "warning",
		Title:        "Step-up approval required",
		Summary:      sanitizeAlertField(fmt.Sprintf("Approval %s requested by %s for %s %s", eid, princ, plane, resID), 1024, true, "Step-up approval required"),
		ResourceKind: plane,
		ResourceID:   resID,
		Reason:       reason,
		Details:      details,
	})
}

func emitApprovalDecidedAlert(sink alerts.EventSink, tenant string, req elevation.Request) {
	if sink == nil {
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	if t == "" {
		return
	}
	eid := sanitizeAlertField(req.ID, 128, false, "unknown")
	plane := sanitizeAlertField(req.Plane, 64, false, "policy")
	resID := sanitizeAlertField(req.ResourceID, 512, false, "unknown")
	status := sanitizeAlertField(req.Status, 64, false, "decided")
	decider := sanitizeAlertField(req.DecidedBy, 256, false, "unknown")
	uri := sanitizeAlertField(req.CanonicalURI, 512, false, "")
	severity := "info"
	if status == elevation.StatusDenied || status == elevation.StatusRevoked {
		severity = "warning"
	}
	details := map[string]string{
		"elevation_id": eid,
		"status":       status,
		"decided_by":   decider,
	}
	if uri != "" {
		details["canonical_uri"] = uri
	}
	enqueueValidatedAlert(sink, alerts.Event{
		Type:         alerts.EventApprovalDecided,
		TenantID:     t,
		Severity:     severity,
		Title:        sanitizeAlertField("Approval "+status, 256, true, "Approval decided"),
		Summary:      sanitizeAlertField(fmt.Sprintf("Approval %s %s by %s for %s %s", eid, status, decider, plane, resID), 1024, true, "Approval decided"),
		ResourceKind: plane,
		ResourceID:   resID,
		Reason:       status,
		Details:      details,
	})
}

func budgetAlertCurrency(b budgets.Budget) string {
	if b.EffectiveUnit() == budgets.UnitCost && b.EffectiveCurrency() != "" {
		return b.EffectiveCurrency()
	}
	return b.EffectiveUnit()
}

func isTrustRecordQuarantined(ctx context.Context, store resources.Store, tenant, plane, resourceID, digest string) bool {
	if store == nil || tenant == "" || plane == "" || resourceID == "" {
		return false
	}
	checkKey := func(d string) bool {
		rec, err := store.Get(ctx, tenant, trust.KindTrustQuarantine, trust.RecordKey(plane, resourceID, d))
		if err != nil {
			return false
		}
		var q trust.QuarantineRecord
		if json.Unmarshal(rec.Spec, &q) != nil {
			return false
		}
		return q.Active
	}
	if checkKey(digest) {
		return true
	}
	if digest != "" && checkKey("") {
		return true
	}
	return false
}

func evaluateTrustWithQuarantineAlert(ctx context.Context, store resources.Store, sink alerts.EventSink, ts *trust.Service, target trust.Target) (trust.Summary, error) {
	shouldFallbackEmit := sink != nil && (ts == nil || ts.OnAutoQuarantine == nil)
	wasQuarantined := false
	if shouldFallbackEmit {
		wasQuarantined = isTrustRecordQuarantined(ctx, store, target.TenantID, target.Plane, target.ResourceID, target.TargetDigest)
	}
	sum, err := ts.Evaluate(ctx, target)
	if err == nil && shouldFallbackEmit && sum.Quarantined && !wasQuarantined {
		reason := sum.QuarantineReason
		if reason == "" {
			reason = "auto-quarantined"
		}
		emitTrustQuarantinedAlert(sink, target.TenantID, target.Plane, target.ResourceID, target.TargetDigest, reason)
	}
	return sum, err
}

// EmitUnknownExposureAlert emits a content-free quota.unknown_exposure alert
// when unknown quota attempts exceed the configured warning threshold or lack a
// valid dispatch timestamp.
func EmitUnknownExposureAlert(sink alerts.EventSink, tenant string, scan quotaplex.UnknownExposure, threshold time.Duration) {
	if sink == nil {
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	if t == "" {
		return
	}
	oldest := "unknown"
	if age, known := scan.OldestAge(); known {
		oldest = age.Round(time.Second).String()
	}
	thresh := "0s"
	if threshold > 0 {
		thresh = threshold.Round(time.Second).String()
	}
	exposureParts := make([]string, 0, len(scan.Exposure))
	for _, e := range scan.Exposure {
		exposureParts = append(exposureParts, e.String())
	}
	exposureStr := "none"
	if len(exposureParts) > 0 {
		exposureStr = strings.Join(exposureParts, ", ")
	}
	attemptsStr := strconv.Itoa(scan.Attempts)
	undatedStr := strconv.Itoa(scan.UndatedAttempts)
	unreadableStr := strconv.Itoa(scan.Unreadable)
	completeStr := strconv.FormatBool(scan.Complete())
	safeOldest := sanitizeAlertField(oldest, 64, false, "unknown")
	safeThresh := sanitizeAlertField(thresh, 64, false, "0s")
	safeExposure := sanitizeAlertField(exposureStr, 256, true, "none")

	enqueueValidatedAlert(sink, alerts.Event{
		Type:         alerts.EventUnknownExposure,
		TenantID:     t,
		Severity:     "warning",
		Title:        "Unknown quota exposure exceeds threshold",
		Summary:      sanitizeAlertField(fmt.Sprintf("%s unknown quota attempts exceed threshold %s (oldest: %s, exposure: %s)", attemptsStr, safeThresh, safeOldest, safeExposure), 1024, true, "Unknown quota exposure exceeds threshold"),
		ResourceKind: "quota",
		ResourceID:   "unknown-exposure",
		Reason:       sanitizeAlertField(fmt.Sprintf("oldest_age=%s threshold=%s attempts=%s", safeOldest, safeThresh, attemptsStr), 256, true, "unknown_exposure_threshold_exceeded"),
		Details: map[string]string{
			"attempts":            attemptsStr,
			"oldest_age":          safeOldest,
			"threshold":           safeThresh,
			"undated_attempts":    undatedStr,
			"unreadable_attempts": unreadableStr,
			"exposure_complete":   completeStr,
			"exposure":            safeExposure,
		},
	})
}

// EmitQuotaBindingExposureAlert emits a content-free webhook alert when a
// quota binding transitions to using_full_provider_limits or quarantined.
func EmitQuotaBindingExposureAlert(sink alerts.EventSink, tenant, bindingID, state, reason string) {
	if sink == nil {
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	if t == "" {
		return
	}
	safeBinding := sanitizeAlertField(bindingID, 256, false, "unknown")
	safeState := sanitizeAlertField(state, 64, false, "quarantined")
	safeReason := sanitizeAlertField(reason, 128, false, "exposure_changed")
	severity := "critical"
	if safeState == "using_full_provider_limits" {
		severity = "warning"
	}
	enqueueValidatedAlert(sink, alerts.Event{
		Type:         alerts.EventQuotaBindingExposure,
		TenantID:     t,
		Severity:     severity,
		Title:        "Quota binding exposure changed",
		Summary:      sanitizeAlertField(fmt.Sprintf("Quota binding %s entered %s (%s)", safeBinding, safeState, safeReason), 1024, true, "Quota binding exposure changed"),
		ResourceKind: "quota-binding",
		ResourceID:   safeBinding,
		Reason:       safeReason,
		Details: map[string]string{
			"binding_id": safeBinding,
			"state":      safeState,
			"reason":     safeReason,
		},
	})
}

// EmitProviderLimitExpiryAlert emits a content-free webhook alert when
// provider_limits evidence enters the warning window or expires.
func EmitProviderLimitExpiryAlert(sink alerts.EventSink, tenant, bindingID, state string, expiresAt time.Time) {
	if sink == nil {
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	if t == "" {
		return
	}
	safeBinding := sanitizeAlertField(bindingID, 256, false, "unknown")
	safeState := sanitizeAlertField(state, 64, false, "expiring")
	severity := "warning"
	if safeState == "expired" {
		severity = "critical"
	}
	expStr := expiresAt.UTC().Format(time.RFC3339)
	enqueueValidatedAlert(sink, alerts.Event{
		Type:         alerts.EventProviderLimitExpiry,
		TenantID:     t,
		Severity:     severity,
		Title:        "Provider limit evidence " + safeState,
		Summary:      sanitizeAlertField(fmt.Sprintf("provider_limits for binding %s %s (expires_at=%s)", safeBinding, safeState, expStr), 1024, true, "Provider limit evidence expiring"),
		ResourceKind: "provider-limit",
		ResourceID:   safeBinding,
		Reason:       safeState,
		Details: map[string]string{
			"binding_id": safeBinding,
			"state":      safeState,
			"expires_at": expStr,
		},
	})
}
