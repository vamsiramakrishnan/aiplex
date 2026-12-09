package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type callerKindTestVerifier struct {
	issuer string
	claims map[string]map[string]any
}

func (v callerKindTestVerifier) Verify(_ context.Context, token string) (map[string]any, error) {
	c, ok := v.claims[token]
	if !ok {
		return nil, errors.New("unknown test token")
	}
	now := time.Now().UTC()
	out := map[string]any{
		"iss": v.issuer,
		"iat": json.Number(strconv.FormatInt(now.Add(-time.Minute).Unix(), 10)),
		"exp": json.Number(strconv.FormatInt(now.Add(time.Hour).Unix(), 10)),
	}
	for k, val := range c {
		out[k] = val
	}
	return out, nil
}

type failingCallerGetStore struct {
	resources.Store
	err error
}

func (s failingCallerGetStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if kind == clientplex.Kind {
		return resources.Record{}, s.err
	}
	return s.Store.Get(ctx, tenant, kind, id)
}

func TestEnvoyAuthorizeMatchesResolveAccessPointCaller(t *testing.T) {
	const issuer = "https://idp.caller-kind.test"
	const tenant = "tenant-caller-kind"
	ctx := context.Background()

	store := resources.NewMemoryStore()
	regSpec, err := json.Marshal(clientplex.Registration{ID: "registered-cli"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, resources.Record{TenantID: tenant, Kind: clientplex.Kind, ID: "registered-cli", Spec: regSpec}, 0); err != nil {
		t.Fatal(err)
	}

	claims := map[string]map[string]any{
		"workload-plain":               {"sub": "worker-1"},
		"workload-registered-azp":      {"sub": "worker-2", "azp": "registered-cli"},
		"workforce-delegated":          {"sub": "alice", "act": map[string]any{"sub": "bot-1"}},
		"workforce-delegated-with-azp": {"sub": "alice", "act": map[string]any{"sub": "bot-2"}, "azp": "registered-cli"},
		"workforce-plain":              {"sub": "alice"},
		"workforce-unregistered-azp":   {"sub": "alice", "azp": "unregistered-app"},
		"workforce-registered-azp":     {"sub": "alice", "azp": "registered-cli"},
	}
	verifier := callerKindTestVerifier{issuer: issuer, claims: claims}

	workforceWIF := auth.NewWIFValidator(registry.NewMemoryStore(), auth.WIFConfig{
		TrustedIssuers:  []string{issuer},
		Verifier:        verifier,
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})
	workloadWIF := auth.NewWIFValidator(registry.NewMemoryStore(), auth.WIFConfig{
		TrustedIssuers: []string{issuer},
		Verifier:       verifier,
		WorkloadPoolID: "workloads",
		IsWorkforce:    false,
	})

	tp, err := auth.NewTenantPolicy(tenant, "")
	if err != nil {
		t.Fatal(err)
	}
	ch := &ConnectedHandler{Store: store}

	cases := []struct {
		name  string
		wif   *auth.WIFValidator
		token string
		want  string
	}{
		{"workload without azp", workloadWIF, "workload-plain", CallerAgent},
		{"workload with registered azp", workloadWIF, "workload-registered-azp", CallerAgent},
		{"workforce delegated agent", workforceWIF, "workforce-delegated", CallerAgent},
		{"workforce delegated agent with registered azp", workforceWIF, "workforce-delegated-with-azp", CallerAgent},
		{"workforce user without azp", workforceWIF, "workforce-plain", CallerUser},
		{"workforce user with unregistered azp", workforceWIF, "workforce-unregistered-azp", CallerUser},
		{"workforce user with registered client azp", workforceWIF, "workforce-registered-azp", CallerClient},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ih := &IntegrationsHandler{WIF: tc.wif, Store: store}

			req := httptest.NewRequest(http.MethodPost, "/internal/envoy/authorize/ap/default/v1/models", nil)
			req.Header.Set("Authorization", "Bearer "+tc.token)
			req = req.WithContext(WithTenantPolicy(req.Context(), tp))
			rec := httptest.NewRecorder()
			ih.EnvoyAuthorize(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("EnvoyAuthorize(%s) = %d: %s", tc.name, rec.Code, rec.Body.String())
			}
			var body struct {
				CallerKind string `json:"caller_kind"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if got := rec.Header().Get("X-Aiplex-Caller-Kind"); got != tc.want {
				t.Errorf("X-Aiplex-Caller-Kind = %q, want %q", got, tc.want)
			}
			if body.CallerKind != tc.want {
				t.Errorf("body caller_kind = %q, want %q", body.CallerKind, tc.want)
			}

			// Verify exact parity with ConnectedHandler.resolveAccessPointCaller.
			extractReq := httptest.NewRequest(http.MethodGet, "/", nil)
			extractReq.Header.Set("Authorization", "Bearer "+tc.token)
			identity, err := tc.wif.ExtractIdentity(extractReq)
			if err != nil {
				t.Fatalf("ExtractIdentity(%s): %v", tc.name, err)
			}
			caller, err := ch.resolveAccessPointCaller(ctx, tenant, identity)
			if err != nil {
				t.Fatalf("resolveAccessPointCaller(%s): %v", tc.name, err)
			}
			if caller.Kind != body.CallerKind {
				t.Errorf("EnvoyAuthorize caller_kind %q != resolveAccessPointCaller %q", body.CallerKind, caller.Kind)
			}
		})
	}
}

func TestEnvoyAuthorizeFailsClosedOnMissingOrBrokenStore(t *testing.T) {
	const issuer = "https://idp.caller-kind.test"
	const tenant = "tenant-caller-kind"
	verifier := callerKindTestVerifier{
		issuer: issuer,
		claims: map[string]map[string]any{
			"workforce-registered-azp": {"sub": "alice", "azp": "registered-cli"},
		},
	}
	wif := auth.NewWIFValidator(registry.NewMemoryStore(), auth.WIFConfig{
		TrustedIssuers:  []string{issuer},
		Verifier:        verifier,
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})
	tp, err := auth.NewTenantPolicy(tenant, "")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		store resources.Store
	}{
		{"nil store", nil},
		{"store lookup error", failingCallerGetStore{Store: resources.NewMemoryStore(), err: errors.New("backend unavailable")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ih := &IntegrationsHandler{WIF: wif, Store: tc.store}
			req := httptest.NewRequest(http.MethodPost, "/internal/envoy/authorize", nil)
			req.Header.Set("Authorization", "Bearer workforce-registered-azp")
			req = req.WithContext(WithTenantPolicy(req.Context(), tp))
			rec := httptest.NewRecorder()
			ih.EnvoyAuthorize(rec, req)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s: status = %d, want 503: %s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
}
