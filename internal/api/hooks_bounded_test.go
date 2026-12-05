package api

import (
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestRoutedHookCaptureOnlyFinalAttemptDeterminesDelivery(t *testing.T) {
	// The first attempt withheld its provider's error body. A fallback then
	// answered. The record includes inspection across both attempts, but its
	// response disposition belongs only to the one chosen for delivery.
	var prior, final usageCapture
	var quiet []usageledger.HookResult
	for range usageledger.MaxHookResults {
		quiet = append(quiet, usageledger.HookResult{ID: "a/audit", Phase: "request", Decision: usageledger.HookAllow})
	}
	prior.hookResults(quiet, 1)
	prior.hookResults([]usageledger.HookResult{{ID: "a/scanner", Phase: "response", Decision: usageledger.HookSkipped, Rules: []usageledger.HookRuleCount{{ID: "provider_error_withheld", Count: 1}}}}, 0)
	final.hookResults([]usageledger.HookResult{{ID: "a/scanner", Phase: "response", Decision: usageledger.HookAllow}}, 0)
	var got usageledger.Record
	a := &deliveredRecord{record: usageledger.Record{Hooks: prior.hooks}}
	b := &deliveredRecord{record: usageledger.Record{Hooks: final.hooks}, submit: func(r usageledger.Record) { got = r }}
	x := &routeExchange{delivered: []*deliveredRecord{a, b}, span: trace.SpanFromContext(t.Context())}
	x.finalize(&routeAttempt{record: b})
	if got.Hooks == nil || got.Hooks.ResponseWithheld == nil || got.Hooks.OmittedResults != 2 || got.Hooks.UninspectedParts != 1 || usageledger.ExchangeFacts(got).Delivery != "unknown" {
		t.Fatalf("incorrect merged fallback evidence: %+v", got.Hooks)
	}
	// A real refusal on the final response remains visible even though
	// earlier request details already fill the result cap.
	final.hookResults([]usageledger.HookResult{{ID: "a/dlp", PolicyRevision: 2, Phase: "response", Decision: usageledger.HookDeny}}, 0)
	x.finalize(&routeAttempt{record: b})
	last := got.Hooks.Results[len(got.Hooks.Results)-1]
	if got.Hooks.Decision != usageledger.HookDeny || got.Hooks.OmittedResults != 3 || last.ID != "a/dlp" || last.PolicyRevision != 2 || usageledger.ExchangeFacts(got).Delivery != "withheld" {
		t.Fatalf("lost late fallback refusal: %+v", got.Hooks)
	}
}
