package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestEgressCalloutBAICBillingTierAttributionAndUsageFilters(t *testing.T) {
	f := newEgressAPIFixture(t, false)
	baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}

	putBAIC := func(id, origin, billingMode string, allowOverage bool) {
		f.put("model-surface", id, ModelConnection{
			Surface: modelapi.Surface{
				ID:         id,
				Protocol:   modelapi.ProtocolBusinessAICode,
				Origin:     origin,
				APIVersion: "v1beta",
				Project:    "ge-prod",
				Location:   "global",
				Models:     []string{"gemini-2.5-pro"},
				Operations: baicOps,
				BusinessAICode: &modelapi.BusinessAICodeConfig{
					UserTier:     "gcp-ge-plus-tier",
					AllowOverage: allowOverage,
					BillingMode:  billingMode,
				},
			},
			IdentityRef: "host",
		})
	}
	putBAIC("baic-overage", "https://businessaicode.googleapis.com", modelapi.BusinessAICodeBillingModeIncludedPool, true)
	putBAIC("baic-included", "https://businessaicode.us.rep.googleapis.com", modelapi.BusinessAICodeBillingModeIncludedPool, false)
	putBAIC("baic-paygo", "https://businessaicode.googleapis.com", modelapi.BusinessAICodeBillingModePayGo, false)

	f.put(AccessPointKind, "ap-overage", AccessPoint{
		ID:          "ap-overage",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "baic-overage", NativeModel: "gemini-2.5-pro"},
		},
	})
	f.put(AccessPointKind, "ap-included", AccessPoint{
		ID:          "ap-included",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "baic-included", NativeModel: "gemini-2.5-pro"},
		},
	})
	f.put(AccessPointKind, "ap-paygo", AccessPoint{
		ID:          "ap-paygo",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "baic-paygo", NativeModel: "gemini-2.5-pro"},
		},
	})
	f.access = &models.ResolvedAccess{
		Identity: *f.identity,
		Roles:    []models.IAMRole{models.RoleAdmin},
		Scopes:   []string{"llm:surface:*", "llm:model:*"},
	}

	runEgress := func(apID, host string) {
		t.Helper()
		evalW := f.call(http.MethodPost, "/api/v1/egress/evaluate", fmt.Sprintf(`{
			"proxy_id":"swp-1",
			"access_point_id":%q,
			"wire_format":"businessaicode",
			"destination_host":%q,
			"destination_path":"/v1beta/projects/ge-prod/locations/global:generateContent",
			"method":"POST",
			"body":{"contents":[{"parts":[{"text":"hi"}]}],"aicode":{"experience":"gemini-2.5-pro"}}
		}`, apID, host))
		if evalW.Code != http.StatusOK {
			t.Fatalf("evaluate %s = %d %s", host, evalW.Code, evalW.Body.String())
		}
		var er egresscallout.EvaluateResponse
		if err := json.Unmarshal(evalW.Body.Bytes(), &er); err != nil || er.Decision != egresscallout.DecisionAllow {
			t.Fatalf("evaluate decision = %+v err=%v", er, err)
		}
		settleW := f.call(http.MethodPost, "/api/v1/egress/settle", fmt.Sprintf(`{
			"reservation_id":%q,
			"http_status":200,
			"observed_usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}
		}`, er.ReservationID))
		if settleW.Code != http.StatusOK {
			t.Fatalf("settle %s = %d %s", host, settleW.Code, settleW.Body.String())
		}
	}

	runEgress("ap-overage", "businessaicode.googleapis.com")
	runEgress("ap-included", "businessaicode.us.rep.googleapis.com")
	runEgress("ap-paygo", "businessaicode.googleapis.com")

	recs := f.records()
	if len(recs) != 3 {
		t.Fatalf("expected 3 ledger records, got %d", len(recs))
	}
	byAP := map[string]string{}
	for _, r := range recs {
		byAP[r.ResourceID] = r.BillingTier
	}
	if byAP["ap-overage"] != modelapi.BillingTierUnknown {
		t.Fatalf("ap-overage BillingTier = %q, want %q", byAP["ap-overage"], modelapi.BillingTierUnknown)
	}
	if byAP["ap-included"] != modelapi.BillingTierIncludedPool {
		t.Fatalf("ap-included BillingTier = %q, want %q", byAP["ap-included"], modelapi.BillingTierIncludedPool)
	}
	if byAP["ap-paygo"] != modelapi.BillingTierPayGo {
		t.Fatalf("ap-paygo BillingTier = %q, want %q", byAP["ap-paygo"], modelapi.BillingTierPayGo)
	}

	// Verify UsageHandler supports ?billing_tier filter and group_by=billing_tier.
	usageH := NewUsageHandler(f.h.Ledger.Store(), f.h.Tenant, false)
	ur := chi.NewRouter()
	ur.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := context.WithValue(req.Context(), keyRequestID, "req-usage-bt")
			ctx = context.WithValue(ctx, keyWIFIdentity, f.identity)
			ctx = context.WithValue(ctx, keyWIFAccess, f.access)
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	ur.Get("/api/v1/usage/records", usageH.ListRecords)
	ur.Get("/api/v1/usage/summary", usageH.Summary)

	for tier, wantAP := range map[string]string{"unknown": "ap-overage", "paygo": "ap-paygo"} {
		listW := httptest.NewRecorder()
		ur.ServeHTTP(listW, httptest.NewRequest(http.MethodGet, "/api/v1/usage/records?billing_tier="+tier, nil))
		var page struct {
			Records []usageledger.Record `json:"records"`
		}
		if err := json.Unmarshal(listW.Body.Bytes(), &page); err != nil || listW.Code != http.StatusOK || len(page.Records) != 1 || page.Records[0].ResourceID != wantAP {
			t.Fatalf("unexpected records for %s: %d %s", tier, listW.Code, listW.Body.String())
		}
	}

	badW := httptest.NewRecorder()
	ur.ServeHTTP(badW, httptest.NewRequest(http.MethodGet, "/api/v1/usage/records?billing_tier=bogus", nil))
	if badW.Code != http.StatusBadRequest || !strings.Contains(badW.Body.String(), "billing_tier") {
		t.Fatalf("expected 400 on invalid billing_tier, got %d %s", badW.Code, badW.Body.String())
	}

	sumW := httptest.NewRecorder()
	ur.ServeHTTP(sumW, httptest.NewRequest(http.MethodGet, "/api/v1/usage/summary?group_by=billing_tier", nil))
	if sumW.Code != http.StatusOK {
		t.Fatalf("summary?group_by=billing_tier = %d %s", sumW.Code, sumW.Body.String())
	}
	var sum usageledger.Summary
	if err := json.Unmarshal(sumW.Body.Bytes(), &sum); err != nil || len(sum.Groups) != 3 {
		t.Fatalf("unexpected grouped summary: %+v err=%v", sum, err)
	}
}
