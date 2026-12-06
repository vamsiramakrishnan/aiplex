package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

func TestIdentityValidatorSTSIntrospectOpaqueTokenAndEndpointPolicy(t *testing.T) {
	exp := time.Now().UTC().Add(10 * time.Minute).Unix()
	introspectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://sts.example","aud":"aiplex-api","exp":%d,"groups":["eng"]}`, exp)
	}))
	defer introspectServer.Close()

	providersPath := filepath.Join(t.TempDir(), "providers.json")
	doc := identitySourceFile{
		Sources: []identitySourceSpec{{
			Issuer:        "https://sts.example",
			Audience:      "aiplex-api",
			IntrospectURL: introspectServer.URL + "/introspect",
			PoolID:        "workforce-pool",
			IsWorkforce:   true,
		}},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(providersPath, raw, 0600); err != nil {
		t.Fatal(err)
	}

	store := registry.NewMemoryStore()
	_ = store.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID:       "rb-eng",
		Group:    "eng",
		Provider: "https://sts.example",
		PoolID:   "workforce-pool",
		Role:     models.RoleViewer,
		Scopes:   []string{"llm:model:r"},
	})

	validator, err := identityValidator(store, &config.Config{
		DevelopmentMode:       true,
		IdentityProvidersFile: providersPath,
	})
	if err != nil {
		t.Fatalf("identityValidator failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/gemini-2.5-pro:generateContent", nil)
	req.Header.Set("Authorization", "Bearer opaque-sts-token-12345")
	ident, ctx, err := validator.ExtractIdentityWithContext(req)
	if err != nil {
		t.Fatalf("ExtractIdentityWithContext failed for opaque token: %v", err)
	}
	if ident.Subject != "alice" || ident.Provider != "https://sts.example" || ident.PoolID != "workforce-pool" || !ident.IsWorkforce {
		t.Fatalf("unexpected identity: %+v", ident)
	}
	if tok, _, ok := auth.RawBearerFromContext(ctx); !ok || tok != "opaque-sts-token-12345" {
		t.Fatalf("unexpected raw bearer from context: %q ok=%v", tok, ok)
	}
	if _, err := auth.PrincipalMembership(ident, "t1", time.Now().UTC()); err != nil {
		t.Fatalf("PrincipalMembership failed on introspected token: %v", err)
	}

	// Production mode (DevelopmentMode: false) must refuse loopback HTTP introspect_url.
	if _, err := identityValidator(store, &config.Config{
		DevelopmentMode:       false,
		IdentityProvidersFile: providersPath,
	}); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("expected production identityValidator to reject loopback HTTP introspect_url, got: %v", err)
	}
}
