package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/directory"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
)

func TestUserFederationWiring(t *testing.T) {
	tenant := func(*http.Request) (string, error) { return "development", nil }
	wif := auth.NewWIFValidator(registry.NewMemoryStore(), auth.WIFConfig{})

	t.Setenv("AIPLEX_USER_FEDERATION", "")
	h, err := userFederation(&config.Config{PublicURL: "https://aiplex.example.com/"}, resources.NewMemoryStore(), endpointpolicy.Config{}, tenant, wif)
	if err != nil || h.LiveEnabled {
		t.Fatalf("default wiring must be off: %+v %v", h, err)
	}

	t.Setenv("AIPLEX_USER_FEDERATION", "enabled")
	if _, err = userFederation(&config.Config{}, resources.NewMemoryStore(), endpointpolicy.Config{}, tenant, wif); err == nil || !strings.Contains(err.Error(), "AIPLEX_TENANT_ID") {
		t.Fatalf("enabled without tenant must fail: %v", err)
	}
	h, err = userFederation(&config.Config{TenantID: "acme"}, resources.NewMemoryStore(), endpointpolicy.Config{}, tenant, wif)
	if err != nil || !h.LiveEnabled {
		t.Fatalf("enabled wiring: %v", err)
	}
	h, err = userFederation(&config.Config{DevelopmentMode: true}, resources.NewMemoryStore(), endpointpolicy.Config{}, tenant, wif)
	if err != nil || !h.LiveEnabled {
		t.Fatalf("development wiring: %v", err)
	}
	t.Setenv("AIPLEX_USER_FEDERATION", "yes")
	if _, err = userFederation(&config.Config{TenantID: "acme"}, resources.NewMemoryStore(), endpointpolicy.Config{}, tenant, wif); err == nil {
		t.Fatal("unknown mode accepted")
	}
	if _, err = userFederation(&config.Config{}, resources.NewMemoryStore(), endpointpolicy.Config{AllowLoopback: true}, tenant, wif); err == nil {
		t.Fatal("loopback JWKS outside development accepted")
	}

	// Routes coexist with the agent identity routes, as mounted in main.
	agents := registry.NewMemoryStore()
	agentH, err := agentFederation(&config.Config{}, agents, resources.NewMemoryStore(), endpointpolicy.Config{}, tenant, wif)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIPLEX_USER_FEDERATION", "")
	userH, err := userFederation(&config.Config{}, resources.NewMemoryStore(), endpointpolicy.Config{}, tenant, wif)
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		agentH.Mount(r)
		userH.Mount(r)
	})
	for path, want := range map[string]int{"/api/v1/agents/identity-presets": 200, "/api/v1/identity/user-provider-presets": 200} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Fatalf("GET %s = %d %s", path, w.Code, w.Body)
		}
	}
}

func TestUserDirectoriesWiring(t *testing.T) {
	t.Setenv("AIPLEX_USER_DIRECTORY_CACHE_TTL", "")
	// Without an outbound endpoint policy there is no resolver (directory providers fail closed).
	dirs, secretName, err := userDirectories(nil, nil, false)
	if err != nil || dirs != nil || secretName != nil {
		t.Fatalf("no runtime: %v %v", dirs, err)
	}
	t.Setenv("AIPLEX_USER_DIRECTORY_CACHE_TTL", "10m")
	if _, _, err := userDirectories(nil, nil, false); err == nil {
		t.Fatal("cache TTL above five minutes accepted")
	}
	t.Setenv("AIPLEX_USER_DIRECTORY_CACHE_TTL", "")
	tenant := func(*http.Request) (string, error) { return "development", nil }
	wif := auth.NewWIFValidator(registry.NewMemoryStore(), auth.WIFConfig{})
	h, err := userFederation(&config.Config{}, resources.NewMemoryStore(), endpointpolicy.Config{}, tenant, wif, &auth.UserDirectories{})
	if err != nil || h.Directories == nil || h.Engine.Directory == nil {
		t.Fatalf("directories not wired: %+v %v", h, err)
	}
}

func TestUserDirectoriesGoogleTokenIdentityTypes(t *testing.T) {
	t.Setenv("AIPLEX_USER_DIRECTORY_CACHE_TTL", "")
	t.Setenv("AIPLEX_TEST_DIR_BASE_TOKEN", "base-adc-token")

	var iamAuthHeader string
	var cloudIdentityQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ":generateAccessToken"):
			iamAuthHeader = r.Header.Get("Authorization")
			exp := time.Now().UTC().Add(30 * time.Minute).Format(time.RFC3339)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"accessToken":"impersonated-ci-token","expireTime":%q}`, exp)
		case r.URL.Path == "/v1/groups/-/memberships:searchTransitiveGroups":
			if r.Header.Get("Authorization") != "Bearer impersonated-ci-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			cloudIdentityQuery = r.URL.Query().Get("query")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"memberships":[{"groupKey":{"id":"sec-team@example.com"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{srv.URL, "https://cloudidentity.googleapis.com"},
			AllowLoopback:  true,
		},
		Identities: []connections.Identity{
			{
				ID:                  "sa-dir",
				TenantID:            "tenant-a",
				Type:                "gcp-sa-impersonation",
				ServiceAccountEmail: "dir-reader@proj.iam.gserviceaccount.com",
				TokenEnv:            "AIPLEX_TEST_DIR_BASE_TOKEN",
				IAMCredentialsURL:   srv.URL,
				AllowedOrigins:      []string{srv.URL, "https://cloudidentity.googleapis.com"},
			},
			{
				ID:                  "sa-unapproved-origin",
				TenantID:            "tenant-a",
				Type:                "gcp-sa-impersonation",
				ServiceAccountEmail: "dir-reader@proj.iam.gserviceaccount.com",
				TokenEnv:            "AIPLEX_TEST_DIR_BASE_TOKEN",
				IAMCredentialsURL:   srv.URL,
				AllowedOrigins:      []string{"https://other.example.com"},
			},
			{
				ID:             "adc-dir",
				TenantID:       "tenant-a",
				Type:           "gcp-adc",
				AllowedOrigins: []string{"https://cloudidentity.googleapis.com"},
			},
			{
				ID:             "bearer-dir",
				TenantID:       "tenant-a",
				Type:           "bearer-env",
				TokenEnv:       "AIPLEX_TEST_DIR_BASE_TOKEN",
				AllowedOrigins: []string{"https://cloudidentity.googleapis.com"},
			},
			{
				ID:              "oauth-dir",
				TenantID:        "tenant-a",
				Type:            "delegated-oauth",
				OAuthProfileRef: "google-ws",
				AllowedOrigins:  []string{"https://cloudidentity.googleapis.com"},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("connections.New: %v", err)
	}

	dirs, _, err := userDirectories(rt, nil, true)
	if err != nil || dirs == nil {
		t.Fatalf("userDirectories: dirs=%v err=%v", dirs, err)
	}

	// gcp-sa-impersonation must be accepted and acquire an impersonated token.
	tok, err := dirs.Deps.GoogleToken(context.Background(), "tenant-a", "sa-dir")
	if err != nil || tok != "impersonated-ci-token" {
		t.Fatalf("gcp-sa-impersonation GoogleToken = %q, %v", tok, err)
	}
	if iamAuthHeader != "Bearer base-adc-token" {
		t.Fatalf("expected base token on IAM request, got %q", iamAuthHeader)
	}

	// Destination check security boundary remains enforced for gcp-sa-impersonation.
	if err := dirs.Deps.CheckDestination("tenant-a", "sa-dir", "https://cloudidentity.googleapis.com"); err != nil {
		t.Fatalf("expected approved origin to pass CheckDestination: %v", err)
	}
	if err := dirs.Deps.CheckDestination("tenant-a", "sa-unapproved-origin", "https://cloudidentity.googleapis.com"); err == nil {
		t.Fatal("expected unapproved allowed_origins on gcp-sa-impersonation to fail closed")
	}

	// Incompatible / unknown / cross-tenant profiles must fail closed.
	for _, tc := range []struct {
		name   string
		tenant string
		ref    string
	}{
		{name: "bearer-env rejected", tenant: "tenant-a", ref: "bearer-dir"},
		{name: "delegated-oauth rejected", tenant: "tenant-a", ref: "oauth-dir"},
		{name: "missing profile rejected", tenant: "tenant-a", ref: "nonexistent"},
		{name: "cross-tenant rejected", tenant: "tenant-b", ref: "sa-dir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, gerr := dirs.Deps.GoogleToken(context.Background(), tc.tenant, tc.ref)
			if gerr == nil || got != "" {
				t.Fatalf("%s: expected error, got token=%q err=%v", tc.name, got, gerr)
			}
			if !strings.Contains(gerr.Error(), "gcp-adc or gcp-sa-impersonation") {
				t.Fatalf("%s: unexpected error message %v", tc.name, gerr)
			}
		})
	}

	// gcp-adc remains accepted by the type gate (any downstream error comes from ADC chain, not type rejection).
	if _, gerr := dirs.Deps.GoogleToken(context.Background(), "tenant-a", "adc-dir"); gerr != nil && strings.Contains(gerr.Error(), "require a gcp-adc or gcp-sa-impersonation") {
		t.Fatalf("gcp-adc unexpectedly rejected by type gate: %v", gerr)
	}

	// Verify GroupLabels + gcp-sa-impersonation end-to-end through UserDirectories.ResolveGroups.
	provider, err := userfederation.NewProvider("ws", userfederation.ProviderRequest{
		Preset: userfederation.PresetGoogleWorkspace,
		Inputs: map[string]string{
			"hosted_domain": "example.com",
			"audience":      "gclient.apps.googleusercontent.com",
			"groups_from":   userfederation.GroupsFromMembershipAuthority,
		},
		Directory: &directory.Spec{
			Kind:        directory.KindGoogleCloudIdentity,
			Credential:  directory.Credential{IdentityRef: "sa-dir"},
			GroupLabels: []string{directory.GoogleLabelSecurity},
		},
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	dirs.Deps.Endpoints = directory.Endpoints{CloudIdentity: srv.URL}
	groups, err := dirs.ResolveGroups(context.Background(), "tenant-a", provider, userfederation.DirectoryLookup{Subject: "u-1", Email: "alice@example.com"}, time.Now().UTC())
	if err != nil || !groups.Available || len(groups.List) != 1 || groups.List[0] != "sec-team@example.com" {
		t.Fatalf("ResolveGroups with gcp-sa-impersonation + GroupLabels = %+v, %v", groups, err)
	}
	var wantLabel = directory.GoogleLabelSecurity
	if !strings.Contains(cloudIdentityQuery, wantLabel) {
		t.Fatalf("expected GroupLabels %q in Cloud Identity query, got %q", wantLabel, cloudIdentityQuery)
	}
}

