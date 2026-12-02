package identitydiscover

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDiscoverGoogleIAPAndOIDC(t *testing.T) {
	ctx := context.Background()

	iap, err := Discover(ctx, "https://cloud.google.com/iap", false)
	if err != nil {
		t.Fatalf("iap discover: %v", err)
	}
	if iap.SuggestedPreset != "google-iap" || !strings.Contains(iap.JWKSURI, "gstatic.com/iap") {
		t.Fatalf("unexpected iap result: %+v", iap)
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                srv.URL,
			"jwks_uri":                              srv.URL + "/jwks.json",
			"id_token_signing_alg_values_supported": []string{"RS256", "ES256"},
		})
	}))
	defer srv.Close()

	// Blocked when allowDevLoopback=false.
	if _, err := Discover(ctx, srv.URL, false); err == nil {
		t.Fatalf("expected http loopback blocked in prod")
	}
	got, err := Discover(ctx, srv.URL, true)
	if err != nil {
		t.Fatalf("discover dev loopback: %v", err)
	}
	if got.JWKSURI != srv.URL+"/jwks.json" || got.SuggestedPreset != "oidc" {
		t.Fatalf("unexpected discovery: %+v", got)
	}

	if p, k := SuggestPreset("https://token.actions.githubusercontent.com"); p != "github-actions" || k != "agent" {
		t.Fatalf("SuggestPreset github-actions = (%q, %q)", p, k)
	}
	if arts := RenderWIFSetupIaC("google-iap", "/projects/1/global/backendServices/2", "demo", ""); len(arts) != 2 {
		t.Fatalf("expected 2 IAP IaC artifacts, got %d", len(arts))
	}
}
