package modelapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func TestSurfaceModelLabelsValidateCloneAndLookup(t *testing.T) {
	ops, err := SelectProviderOperations(ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	s := Surface{
		ID:       "openai-labelled",
		Protocol: ProtocolOpenAIChat,
		Origin:   "https://api.openai.com",
		Models:   []string{"gpt-4o", "gpt-5"},
		ModelLabels: map[string]map[string]string{
			"gpt-4o": {"residency": "us", "tier": "standard"},
		},
		Provider:   &Provider{ID: ProviderOpenAI},
		Operations: ops,
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("valid surface failed validation: %v", err)
	}
	if got := s.EffectiveProvider(); got != ProviderOpenAI {
		t.Fatalf("EffectiveProvider = %q, want %q", got, ProviderOpenAI)
	}
	labels := s.LabelsForModel("gpt-4o")
	if labels["residency"] != "us" || labels["tier"] != "standard" {
		t.Fatalf("unexpected LabelsForModel: %+v", labels)
	}
	labels["residency"] = "mutated"
	if s.LabelsForModel("gpt-4o")["residency"] != "us" {
		t.Fatalf("LabelsForModel did not clone labels map")
	}

	reg, err := NewRegistry(s)
	if err != nil {
		t.Fatalf("NewRegistry failed: %v", err)
	}
	s.ModelLabels["gpt-4o"]["residency"] = "poisoned"
	stored, ok := reg.Get("openai-labelled")
	if !ok || stored.LabelsForModel("gpt-4o")["residency"] != "us" {
		t.Fatalf("NewRegistry did not deep-clone ModelLabels")
	}

	badKey := s
	badKey.ModelLabels = map[string]map[string]string{"gpt-4o": {"bad key": "us"}}
	if err := badKey.Validate(); err == nil {
		t.Fatalf("expected whitespace in label key to fail validation")
	}
	badControl := s
	badControl.ModelLabels = map[string]map[string]string{"gpt-4o": {"tier": "high\n"}}
	if err := badControl.Validate(); err == nil {
		t.Fatalf("expected control char in label value to fail validation")
	}
}

func TestGatewayPropagatesTypedAuthorizeStatusError(t *testing.T) {
	upstream := newProviderUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("upstream must not be reached when Authorize denies")
	})
	ops, err := SelectProviderOperations(ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	surface := Surface{
		ID:         "openai-authz",
		Protocol:   ProtocolOpenAIChat,
		Origin:     upstream.URL,
		Models:     []string{"gpt-4o"},
		Provider:   &Provider{ID: ProviderOpenAI},
		Operations: ops,
	}

	for _, tc := range []struct {
		name       string
		authErr    error
		wantStatus int
		wantCode   string
		wantMsg    string
	}{
		{
			name:       "access_policy_denied_403",
			authErr:    &execution.StatusError{Status: http.StatusForbidden, Code: "ACCESS_POLICY_DENIED", Message: "interns cannot use gpt-4o"},
			wantStatus: http.StatusForbidden,
			wantCode:   "ACCESS_POLICY_DENIED",
			wantMsg:    "interns cannot use gpt-4o",
		},
		{
			name:       "access_policy_unavailable_503",
			authErr:    &execution.StatusError{Status: http.StatusServiceUnavailable, Code: "ACCESS_POLICY_UNAVAILABLE", Message: "verified group membership required"},
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "ACCESS_POLICY_UNAVAILABLE",
			wantMsg:    "verified group membership required",
		},
		{
			name:       "plain_error_fallback_action_denied",
			authErr:    errors.New("grant required"),
			wantStatus: http.StatusForbidden,
			wantCode:   "ACTION_DENIED",
			wantMsg:    "operation denied",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gw, err := NewGateway(surface, Options{
				HTTPClient:        http.DefaultClient,
				AllowHTTPForTests: true,
				Credential:        headerCredential("Authorization", "Bearer "),
				Context: func(r *http.Request) (contracts.RequestContext, error) {
					return contracts.RequestContext{
						Version:     "v1",
						TenantID:    "t1",
						RequestID:   "req-1",
						PrincipalID: "alice",
						ResourceID:  "openai-authz",
					}, nil
				},
				Authorize: func(_ context.Context, _ contracts.RequestContext, _ Surface, _ Operation, _ Metadata) error {
					return tc.authErr
				},
			})
			if err != nil {
				t.Fatalf("NewGateway failed: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			gw.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if gotCode := rec.Header().Get("X-Aiplex-Error-Code"); gotCode != tc.wantCode {
				t.Fatalf("X-Aiplex-Error-Code = %q, want %q (body: %q)", gotCode, tc.wantCode, rec.Body.String())
			}
			if gotMsg := strings.TrimSpace(rec.Body.String()); gotMsg != tc.wantMsg {
				t.Fatalf("body = %q, want %q", gotMsg, tc.wantMsg)
			}
		})
	}
}
