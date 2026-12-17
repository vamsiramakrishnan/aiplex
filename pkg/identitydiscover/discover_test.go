package identitydiscover

import (
	"context"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/upstream"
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

	idp := upstream.NewOIDC("ES256")
	idp.Discovery = map[string]any{"id_token_signing_alg_values_supported": []string{"RS256", "ES256"}}
	srv := upstream.Start(t, idp)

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
