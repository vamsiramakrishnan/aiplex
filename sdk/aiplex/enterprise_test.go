package aiplex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestEnterpriseDTOBackwardCompatibilityAndRoundtrips(t *testing.T) {
	inLim := int64(200000)
	outLim := int64(16384)
	thinking := true

	ap := AccessPoint{
		ID: "team",
		Models: []AccessPointModel{{
			Name:        "claude-sonnet",
			SurfaceRef:  "anthropic-main",
			NativeModel: "claude-sonnet-4-5",
			Capabilities: &modelapi.ModelCapabilities{
				InputTokenLimit:   &inLim,
				OutputTokenLimit:  &outLim,
				ThinkingSupported: &thinking,
				DefaultTier:       "standard",
			},
		}},
	}
	rawAP, err := json.Marshal(ap)
	if err != nil {
		t.Fatalf("marshal access point: %v", err)
	}
	var gotAP AccessPoint
	if err := json.Unmarshal(rawAP, &gotAP); err != nil {
		t.Fatalf("unmarshal access point: %v", err)
	}
	if !reflect.DeepEqual(gotAP.Models[0].Capabilities, ap.Models[0].Capabilities) {
		t.Fatalf("access point capabilities mismatch: %+v vs %+v", gotAP.Models[0].Capabilities, ap.Models[0].Capabilities)
	}

	var legacyAP AccessPoint
	if err := json.Unmarshal([]byte(`{"id":"legacy","models":[{"name":"gpt","surface_ref":"openai"}]}`), &legacyAP); err != nil {
		t.Fatalf("unmarshal legacy access point: %v", err)
	}
	if legacyAP.Models[0].Capabilities != nil {
		t.Fatalf("expected nil capabilities for legacy access point, got %+v", legacyAP.Models[0].Capabilities)
	}

	surf := ModelSurface{
		ID:                   "anthropic-main",
		Protocol:             "anthropic-messages",
		Origin:               "https://api.anthropic.com",
		Models:               []string{"claude-sonnet-4-5"},
		PromptCacheInjection: modelapi.PromptCacheInjectionAuto,
		ModelCapabilities: map[string]modelapi.ModelCapabilities{
			"claude-sonnet-4-5": {
				InputTokenLimit:   &inLim,
				OutputTokenLimit:  &outLim,
				ThinkingSupported: &thinking,
				DefaultTier:       "standard",
			},
		},
	}
	rawSurf, err := json.Marshal(surf)
	if err != nil {
		t.Fatalf("marshal model surface: %v", err)
	}
	var gotSurf ModelSurface
	if err := json.Unmarshal(rawSurf, &gotSurf); err != nil {
		t.Fatalf("unmarshal model surface: %v", err)
	}
	if gotSurf.PromptCacheInjection != modelapi.PromptCacheInjectionAuto || !reflect.DeepEqual(gotSurf.ModelCapabilities, surf.ModelCapabilities) {
		t.Fatalf("model surface mismatch: %+v", gotSurf)
	}

	b := Budget{
		ID:            "eng-net",
		MeteringBasis: "net",
	}
	rawBudget, err := json.Marshal(b)
	if err != nil || !strings.Contains(string(rawBudget), `"metering_basis":"net"`) {
		t.Fatalf("budget marshal failed: %s %v", rawBudget, err)
	}

	req := MDMRenderRequest{
		AccessPointID: "team",
		ModelTiers:    &mdm.ModelTiers{FlashLite: "gemini-2.5-flash-lite"},
	}
	rawMDM, err := json.Marshal(req)
	if err != nil || !strings.Contains(string(rawMDM), `"flash_lite":"gemini-2.5-flash-lite"`) {
		t.Fatalf("mdm request marshal failed: %s %v", rawMDM, err)
	}

	ur := UsageRecord{
		ID:           "rec-1",
		ModelID:      "claude-sonnet-4-5",
		BillingTier:  "standard",
		WorkflowLoop: "coding",
		ActorOrigin:  "ide",
		GrossCostUSD: "12.500000",
		NetCostUSD:   "10.000000",
		DiscountID:   "ent-2026",
		DiscountPct:  "20",
		Productivity: &usageledger.ProductivityMetrics{PRCorrelationID: "pr-42", PRState: "merged"},
	}
	rawUR, err := json.Marshal(ur)
	if err != nil {
		t.Fatalf("marshal UsageRecord: %v", err)
	}
	var gotUR UsageRecord
	if err := json.Unmarshal(rawUR, &gotUR); err != nil {
		t.Fatalf("unmarshal UsageRecord: %v", err)
	}
	if gotUR.BillingTier != "standard" || gotUR.WorkflowLoop != "coding" || gotUR.ActorOrigin != "ide" ||
		gotUR.DiscountID != "ent-2026" || gotUR.Productivity == nil || gotUR.Productivity.PRCorrelationID != "pr-42" {
		t.Fatalf("UsageRecord roundtrip mismatch: %+v", gotUR)
	}

	fields, err := NormalizeUsageGroupBy([]string{"billing-tier", "workflow-loop", "actor-origin"})
	if err != nil || !reflect.DeepEqual(fields, []string{"billing_tier", "workflow_loop", "actor_origin"}) {
		t.Fatalf("NormalizeUsageGroupBy failed: %v %v", fields, err)
	}
}

func TestEnterpriseClientOperations(t *testing.T) {
	type captured struct {
		method  string
		path    string
		query   string
		ifMatch string
		body    string
	}
	var calls []captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		calls = append(calls, captured{
			method:  r.Method,
			path:    r.URL.Path,
			query:   r.URL.RawQuery,
			ifMatch: r.Header.Get("If-Match"),
			body:    string(raw),
		})
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/budgets/eng/adjustments:bulk":
			_ = json.NewEncoder(w).Encode(BulkAdjustmentResponse{
				ID: "run-1", BudgetID: "eng", IdempotencyKey: "k-1", RequestSHA256: "abc",
				Total: 1, Applied: 1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/me/budgets":
			_ = json.NewEncoder(w).Encode(MeBudgetsResponse{PrincipalID: "alice@example.com"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/me/usage":
			_ = json.NewEncoder(w).Encode(MeUsageResponse{PrincipalID: "alice@example.com", Bucket: "day"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/me/top-up-requests":
			_ = json.NewEncoder(w).Encode(TopUpRequestList{TopUpRequests: []TopUpRequest{{ID: "tur-1", BudgetID: "eng", Status: "pending"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/me/top-up-requests":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(TopUpRequest{ID: "tur-2", BudgetID: "eng", Status: "pending"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/top-up-requests":
			_ = json.NewEncoder(w).Encode(TopUpRequestList{TopUpRequests: []TopUpRequest{{ID: "tur-2", Status: "pending"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/top-up-requests/tur-2":
			_ = json.NewEncoder(w).Encode(TopUpRequest{ID: "tur-2", Status: "pending"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/top-up-requests/tur-2/decide":
			_ = json.NewEncoder(w).Encode(TopUpRequest{ID: "tur-2", Status: "approved"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/export":
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="usage.csv"`)
			w.Header().Set("X-Aiplex-Export-Status", "complete")
			w.Header().Set("X-Aiplex-Zero-Usage-Seats", "included")
			_, _ = w.Write([]byte("principal_id,cost\nalice,1.50\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/usage/productivity":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(UsageLedgerRecord{ID: "rec-prod-1", WorkflowLoop: "review"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/discounts":
			_ = json.NewEncoder(w).Encode([]ContractDiscountRecord{{ID: "d-1", Revision: 3}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/discounts/d-1":
			w.Header().Set("ETag", `"3"`)
			_ = json.NewEncoder(w).Encode(ContractDiscountRecord{ID: "d-1", Revision: 3})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/usage/discounts/d-1":
			w.Header().Set("ETag", `"4"`)
			_ = json.NewEncoder(w).Encode(ContractDiscountRecord{ID: "d-1", Revision: 4})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/usage/discounts/d-1":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/licensed-seats":
			_ = json.NewEncoder(w).Encode([]LicensedSeatRecord{{ID: "seat-alice", Revision: 1}})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/usage/licensed-seats":
			_ = json.NewEncoder(w).Encode(BulkLicensedSeatsResponse{Total: 2, Created: 1, Updated: 1})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/licensed-seats/seat-alice":
			w.Header().Set("ETag", `"1"`)
			_ = json.NewEncoder(w).Encode(LicensedSeatRecord{ID: "seat-alice", Revision: 1})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/usage/licensed-seats/seat-alice":
			w.Header().Set("ETag", `"2"`)
			_ = json.NewEncoder(w).Encode(LicensedSeatRecord{ID: "seat-alice", Revision: 2})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/usage/licensed-seats/seat-alice":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, WithToken("tok"))
	ctx := context.Background()

	if _, err := c.BulkBudgetAdjustments(ctx, "eng", BulkAdjustmentRequest{
		IdempotencyKey: "k-1",
		Mode:           "top_up",
		Unit:           "cost",
		Items:          []BulkAdjustmentItem{{PrincipalID: "alice", Amount: "10.00"}},
	}); err != nil {
		t.Fatalf("BulkBudgetAdjustments: %v", err)
	}
	if _, err := c.GetMyBudgets(ctx); err != nil {
		t.Fatalf("GetMyBudgets: %v", err)
	}
	mergeFalse := false
	if _, err := c.GetMyUsage(ctx, &MeUsageQuery{Bucket: "day", BillingTier: "standard", WorkflowLoop: "coding", MergeSources: &mergeFalse}); err != nil {
		t.Fatalf("GetMyUsage: %v", err)
	}
	if list, err := c.ListMyTopUpRequests(ctx, &TopUpRequestFilter{Status: "pending", Limit: 10}); err != nil || len(list.TopUpRequests) != 1 {
		t.Fatalf("ListMyTopUpRequests: %v %+v", err, list)
	}
	if _, err := c.CreateMyTopUpRequest(ctx, CreateTopUpRequestBody{BudgetID: "eng", RequestedAmount: "15.00", Justification: "sprint"}); err != nil {
		t.Fatalf("CreateMyTopUpRequest: %v", err)
	}
	if list, err := c.ListTopUpRequests(ctx, &TopUpRequestFilter{BudgetID: "eng"}); err != nil || len(list.TopUpRequests) != 1 {
		t.Fatalf("ListTopUpRequests: %v %+v", err, list)
	}
	if _, err := c.GetTopUpRequest(ctx, "tur-2"); err != nil {
		t.Fatalf("GetTopUpRequest: %v", err)
	}
	if res, err := c.DecideTopUpRequest(ctx, "tur-2", DecideTopUpRequestBody{Decision: "approve", ApprovedAmount: "15.00", Note: "ok"}); err != nil || res.Status != "approved" {
		t.Fatalf("DecideTopUpRequest: %v %+v", err, res)
	}
	exp, err := c.ExportUsage(ctx, UsageExportOptions{
		UsageFilter:           UsageFilter{BillingTier: "standard", WorkflowLoop: "coding", ActorOrigin: "ide"},
		Format:                "csv",
		Group:                 "eng",
		GroupBy:               []string{"billing-tier", "model"},
		Bucket:                "day",
		MergeSources:          true,
		IncludeZeroUsageSeats: true,
	})
	if err != nil {
		t.Fatalf("ExportUsage: %v", err)
	}
	if !strings.Contains(string(exp.Data), "alice,1.50") || exp.ExportStatus != "complete" || exp.ZeroUsageSeatsStatus != "included" || !strings.Contains(exp.ContentDisposition, "usage.csv") {
		t.Fatalf("unexpected export result: %+v (%q)", exp, exp.Data)
	}
	accepted := int64(3)
	if _, err := c.RecordUsageProductivity(ctx, ProductivityReportRequest{WorkflowLoop: "review", ToolCallsAccepted: &accepted}); err != nil {
		t.Fatalf("RecordUsageProductivity: %v", err)
	}
	if dis, err := c.ListContractDiscounts(ctx); err != nil || len(dis) != 1 {
		t.Fatalf("ListContractDiscounts: %v %+v", err, dis)
	}
	if gd, err := c.GetContractDiscount(ctx, "d-1"); err != nil || gd.ETag != `"3"` {
		t.Fatalf("GetContractDiscount: %v %+v", err, gd)
	}
	if pd, err := c.PutContractDiscount(ctx, ContractDiscount{ID: "d-1", EffectiveFrom: time.Unix(1700000000, 0).UTC(), DiscountPct: "15"}, 3); err != nil || pd.ETag != `"4"` {
		t.Fatalf("PutContractDiscount: %v %+v", err, pd)
	}
	if err := c.DeleteContractDiscount(ctx, "d-1", 4); err != nil {
		t.Fatalf("DeleteContractDiscount: %v", err)
	}
	activeTrue := true
	if seats, err := c.ListLicensedSeats(ctx, &activeTrue); err != nil || len(seats) != 1 {
		t.Fatalf("ListLicensedSeats: %v %+v", err, seats)
	}
	if bulk, err := c.BulkPutLicensedSeats(ctx, BulkLicensedSeatsRequest{Seats: []LicensedSeat{{PrincipalID: "alice", Active: true}}}); err != nil || bulk.Total != 2 {
		t.Fatalf("BulkPutLicensedSeats: %v %+v", err, bulk)
	}
	if gs, err := c.GetLicensedSeat(ctx, "seat-alice"); err != nil || gs.ETag != `"1"` {
		t.Fatalf("GetLicensedSeat: %v %+v", err, gs)
	}
	if ps, err := c.PutLicensedSeat(ctx, "seat-alice", LicensedSeat{PrincipalID: "alice", Active: true}, 1); err != nil || ps.ETag != `"2"` {
		t.Fatalf("PutLicensedSeat: %v %+v", err, ps)
	}
	if err := c.DeleteLicensedSeat(ctx, "seat-alice", 2); err != nil {
		t.Fatalf("DeleteLicensedSeat: %v", err)
	}

	if len(calls) != 19 {
		t.Fatalf("expected 19 HTTP requests, got %d", len(calls))
	}
	// Verify CAS headers and export query encoding.
	if calls[12].ifMatch != "3" || calls[13].ifMatch != "4" || calls[17].ifMatch != "1" || calls[18].ifMatch != "2" {
		t.Fatalf("unexpected If-Match headers: %+v", calls)
	}
	exportQuery := calls[8].query
	for _, want := range []string{"format=csv", "group=eng", "billing_tier=standard", "workflow_loop=coding", "actor_origin=ide", "by=billing_tier%2Cmodel_id", "include_zero_usage_seats=true", "merge_sources=true"} {
		if !strings.Contains(exportQuery, want) {
			t.Fatalf("export query %q missing %q", exportQuery, want)
		}
	}
}

func TestExportUsageGroupedWithoutGroupFilter(t *testing.T) {
	var seenQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("X-Aiplex-Export-Status", "complete")
		_, _ = w.Write([]byte(`{"requests":1}` + "\n"))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, WithToken("tok"))
	res, err := c.ExportUsage(context.Background(), UsageExportOptions{
		Format:  "jsonl",
		GroupBy: []string{"billing-tier"},
		Bucket:  "day",
	})
	if err != nil {
		t.Fatalf("ExportUsage grouped without group filter: %v", err)
	}
	if res.ExportStatus != "complete" || !strings.Contains(string(res.Data), `"requests":1`) {
		t.Fatalf("unexpected export result: %+v", res)
	}
	if strings.Contains(seenQuery, "group=") || !strings.Contains(seenQuery, "by=billing_tier") || !strings.Contains(seenQuery, "bucket=day") {
		t.Fatalf("unexpected grouped export query: %q", seenQuery)
	}
}

func TestEnterpriseClientValidationAndErrors(t *testing.T) {
	c := NewClient("https://example.invalid", WithToken("tok"))
	ctx := context.Background()

	if err := c.DeleteContractDiscount(ctx, "d-1", 0); err == nil {
		t.Fatal("expected error for zero expectedRevision on DeleteContractDiscount")
	}
	if err := c.DeleteLicensedSeat(ctx, "seat-1", 0); err == nil {
		t.Fatal("expected error for zero expectedRevision on DeleteLicensedSeat")
	}
	if _, err := c.GetTopUpRequest(ctx, "../escape"); err == nil {
		t.Fatal("expected path validation error")
	}
	if _, err := c.ListTopUpRequests(ctx, &TopUpRequestFilter{Limit: -1}); err == nil {
		t.Fatal("expected negative limit error")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "req-err-9")
		w.Header().Set("ETag", `"7"`)
		w.WriteHeader(http.StatusPreconditionFailed)
		_, _ = w.Write([]byte(`{"error":{"code":"conflict","message":"revision mismatch"}}`))
	}))
	defer srv.Close()

	c2 := NewClient(srv.URL, WithToken("tok"))
	_, err := c2.PutContractDiscount(ctx, ContractDiscount{ID: "d-1", EffectiveFrom: time.Unix(1700000000, 0).UTC(), DiscountPct: "10"}, 5)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.RequestID != "req-err-9" || apiErr.ETag != `"7"` || apiErr.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("expected API error with X-Request-Id and ETag, got %v", err)
	}
}
