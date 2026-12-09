package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestReportedUsagePreservesUnknownTokensVsExplicitZero(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// 1. Report omitting input_tokens must map InputTokens to nil (never 0).
	recMissingIn := reportedRecord("tenant-a", "req-1", models.UsageRecord{
		ModelID:      "gemini-2.5-flash",
		Provider:     "google",
		OutputTokens: usageledger.Int64(50),
		Timestamp:    now,
	})
	if recMissingIn.Usage == nil {
		t.Fatal("expected non-nil Usage when output_tokens is provided")
	}
	if recMissingIn.Usage.InputTokens != nil {
		t.Fatalf("expected InputTokens == nil when omitted, got %d", *recMissingIn.Usage.InputTokens)
	}
	if recMissingIn.Usage.OutputTokens == nil || *recMissingIn.Usage.OutputTokens != 50 {
		t.Fatalf("expected OutputTokens == 50, got %v", recMissingIn.Usage.OutputTokens)
	}
	if recMissingIn.Usage.TotalTokens != nil {
		t.Fatalf("expected TotalTokens == nil when input_tokens is omitted, got %d", *recMissingIn.Usage.TotalTokens)
	}

	// 2. Report omitting all token counts keeps Usage nil (unknown) in usageledger.
	recAllOmitted := reportedRecord("tenant-a", "req-2", models.UsageRecord{
		ModelID:   "gemini-2.5-flash",
		Provider:  "google",
		Timestamp: now,
	})
	if recAllOmitted.Usage != nil {
		t.Fatalf("expected Usage == nil when all token fields are omitted, got %+v", recAllOmitted.Usage)
	}
	if recAllOmitted.Cost.Basis != usageledger.BasisUnknown {
		t.Fatalf("expected Cost.Basis == unknown, got %q", recAllOmitted.Cost.Basis)
	}

	// 3. Report with explicit 0 tokens preserves measured zero.
	recExplicitZero := reportedRecord("tenant-a", "req-3", models.UsageRecord{
		ModelID:      "gemini-2.5-flash",
		Provider:     "google",
		InputTokens:  usageledger.Int64(0),
		OutputTokens: usageledger.Int64(0),
		TotalTokens:  usageledger.Int64(0),
		Timestamp:    now,
	})
	if recExplicitZero.Usage == nil ||
		recExplicitZero.Usage.InputTokens == nil || *recExplicitZero.Usage.InputTokens != 0 ||
		recExplicitZero.Usage.OutputTokens == nil || *recExplicitZero.Usage.OutputTokens != 0 ||
		recExplicitZero.Usage.TotalTokens == nil || *recExplicitZero.Usage.TotalTokens != 0 {
		t.Fatalf("expected measured zeros to remain *0, got %+v", recExplicitZero.Usage)
	}

	// 4. End-to-end POST /api/v1/llm/usage missing input_tokens stores Usage.InputTokens == nil.
	store := registry.NewMemoryStore()
	ledgerStore := usageledger.NewMemoryStore()
	recorder := usageledger.NewRecorder(ledgerStore)
	h := NewLLMHandler(store, deploy.NewNoOpK8sClient(), "aiplex-gateway", nil).
		WithUsageLedger(recorder, fixedTenantResolver("tenant-a"), nil)
	r := chi.NewRouter()
	r.Post("/api/v1/llm/usage", h.RecordUsage)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/llm/usage", strings.NewReader(`{
		"model_id": "gemini-2.5-flash",
		"provider": "google",
		"output_tokens": 50
	}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/llm/usage = %d: %s", w.Code, w.Body.String())
	}
	if warn := w.Header().Get("X-LLM-Price-Warning"); warn != "reporting_usage_unknown" {
		t.Fatalf("expected X-LLM-Price-Warning=reporting_usage_unknown, got %q", warn)
	}
	recorder.Flush()
	page, err := ledgerStore.List(context.Background(), "tenant-a", usageledger.Query{Limit: 10})
	if err != nil || len(page.Records) != 1 {
		t.Fatalf("ledger list = (%d, %v)", len(page.Records), err)
	}
	got := page.Records[0]
	if got.Usage == nil || got.Usage.InputTokens != nil || got.Usage.OutputTokens == nil || *got.Usage.OutputTokens != 50 || got.Usage.TotalTokens != nil {
		t.Fatalf("expected ledger Usage.InputTokens == nil and OutputTokens == 50, got %+v", got.Usage)
	}
	if got.Cost.Basis != usageledger.BasisUnknown {
		t.Fatalf("expected ledger Cost.Basis == unknown, got %+v", got.Cost)
	}
}
