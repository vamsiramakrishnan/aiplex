package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
)

func TestTokenProxyComputeNextRefreshDelayHonorsExplicitInterval(t *testing.T) {
	longExp := time.Now().Add(1 * time.Hour)

	// Explicit --refresh-interval 10m must NOT be clamped down to 4m when token lives 1h.
	gotExplicit := computeNextRefreshDelay(10*time.Minute, true, longExp)
	if gotExplicit != 10*time.Minute {
		t.Fatalf("expected explicit 10m refresh interval to be honored, got %s", gotExplicit)
	}

	// Explicit --refresh-interval 10m still clamps below exp/2 when token expires in 6m (~3m).
	shortExp := time.Now().Add(6 * time.Minute)
	gotClamped := computeNextRefreshDelay(10*time.Minute, true, shortExp)
	if gotClamped <= 2*time.Minute || gotClamped > 3*time.Minute+5*time.Second {
		t.Fatalf("expected explicit refresh to clamp near exp/2 (~3m) for 6m token, got %s", gotClamped)
	}

	// Default (explicitRefresh=false) keeps the conservative 4m upper bound on exp/2.
	gotDefault := computeNextRefreshDelay(4*time.Minute, false, longExp)
	if gotDefault != 4*time.Minute {
		t.Fatalf("expected default refresh interval to stay at 4m, got %s", gotDefault)
	}
}

func TestTokenProxyNewFlagsFailClosedOnInvalidInputs(t *testing.T) {
	t.Run("non-positive token-timeout", func(t *testing.T) {
		cmd := newTestRootCmd(t)
		cmd.SetArgs([]string{"auth", "token-proxy", "local", "--token-timeout", "0s"})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "--token-timeout") {
			t.Fatalf("expected --token-timeout error, got %v", err)
		}
	})

	t.Run("non-positive read-header-timeout", func(t *testing.T) {
		cmd := newTestRootCmd(t)
		cmd.SetArgs([]string{"auth", "token-proxy", "local", "--read-header-timeout", "0s"})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "--read-header-timeout") {
			t.Fatalf("expected --read-header-timeout error, got %v", err)
		}
	})

	t.Run("invalid ca-file", func(t *testing.T) {
		badCA := filepath.Join(t.TempDir(), "empty.pem")
		if err := os.WriteFile(badCA, []byte("not a pem certificate"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := newTestRootCmd(t)
		cmd.SetArgs([]string{"auth", "token-proxy", "local", "--ca-file", badCA})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "--ca-file") {
			t.Fatalf("expected --ca-file PEM validation error, got %v", err)
		}
	})
}

func TestUsageCatalogCustomFileAndBusinessAICodeProvider(t *testing.T) {
	snapPath := filepath.Join(t.TempDir(), "custom-catalog.json")
	baseCat, err := pricecatalog.EmbeddedSource(pricecatalog.SourceLiteLLM)
	if err != nil {
		t.Fatal(err)
	}
	meta := baseCat.Meta
	meta.Catalog = "enterprise-tariff"
	snapBytes, err := json.Marshal(map[string]any{
		"meta": meta,
		"entries": []pricecatalog.Entry{
			{
				Provider:      "google-businessaicode",
				Model:         "gemini-2.5-pro",
				ContextWindow: 1048576,
				Rates: pricecatalog.Rates{
					Input:     "1.25",
					Output:    "10",
					CacheRead: "0.3125",
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapPath, snapBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	set, err := loadCataloguesFrom(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if set.primary != "enterprise-tariff" {
		t.Fatalf("expected primary source enterprise-tariff, got %q", set.primary)
	}
	found := set.byName["enterprise-tariff"].Search("gemini-2.5-pro", "google-businessaicode")
	if len(found) != 1 || found[0].Provider != "google-businessaicode" || found[0].Rates.Input != "1.25" {
		t.Fatalf("expected google-businessaicode entry from custom catalog file, got %+v", found)
	}

	// Env fallback AIPLEX_PRICE_CATALOG_FILE when flag is empty.
	t.Setenv("AIPLEX_PRICE_CATALOG_FILE", snapPath)
	envSet, err := loadCataloguesFrom("")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envSet.entries("google-businessaicode/gemini-2.5-pro")["enterprise-tariff"]; !ok {
		t.Fatalf("expected AIPLEX_PRICE_CATALOG_FILE entry to load, got %+v", envSet)
	}
}

func TestLLMSurfacesAddBusinessAICodeAndAnthropicVersion(t *testing.T) {
	var savedBodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/llm/surfaces/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"NOT_FOUND","message":"not found"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/llm/operations":
			prov := r.URL.Query().Get("provider")
			if prov == "" {
				_ = json.NewEncoder(w).Encode(modelapi.Operations())
				return
			}
			desc, ok := modelapi.ProviderByID(prov)
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(desc)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/llm/surfaces/"):
			raw, _ := io.ReadAll(r.Body)
			var doc map[string]any
			_ = json.Unmarshal(raw, &doc)
			savedBodies = append(savedBodies, doc)
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/llm/surfaces/")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "revision": 1, "spec": doc})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. google-businessaicode surface creation.
	if _, err := runLLMX(t, srv, "table",
		"llm", "surfaces", "add", "ge-prod",
		"--provider", "google-businessaicode",
		"--project", "corp-ge-project",
		"--location", "us",
		"--user-tier", "gcp-ge-enterprise-tier",
		"--identity-ref", "gcp-wif-binding",
		"--models", "gemini-2.5-pro",
	); err != nil {
		t.Fatalf("llm surfaces add google-businessaicode failed: %v", err)
	}
	if len(savedBodies) != 1 {
		t.Fatalf("expected 1 saved surface, got %d", len(savedBodies))
	}
	baicSurface, _ := savedBodies[0]["surface"].(map[string]any)
	baicCfg, _ := baicSurface["business_ai_code"].(map[string]any)
	if baicSurface["protocol"] != "google-businessaicode" ||
		baicSurface["project"] != "corp-ge-project" ||
		baicSurface["location"] != "us" ||
		baicCfg["user_tier"] != "gcp-ge-enterprise-tier" ||
		savedBodies[0]["identity_ref"] != "gcp-wif-binding" {
		t.Fatalf("unexpected google-businessaicode spec: %+v", savedBodies[0])
	}

	// 2. anthropic surface with custom --anthropic-version.
	if _, err := runLLMX(t, srv, "table",
		"llm", "surfaces", "add", "claude-custom",
		"--provider", "anthropic",
		"--anthropic-version", "2024-06-01",
		"--secret-ref", "anthropic-key",
		"--models", "claude-sonnet-4-5",
	); err != nil {
		t.Fatalf("llm surfaces add anthropic --anthropic-version failed: %v", err)
	}
	if len(savedBodies) != 2 {
		t.Fatalf("expected 2 saved surfaces, got %d", len(savedBodies))
	}
	anthSurface, _ := savedBodies[1]["surface"].(map[string]any)
	anthProv, _ := anthSurface["provider"].(map[string]any)
	if anthProv["anthropic_version"] != "2024-06-01" {
		t.Fatalf("expected anthropic_version=2024-06-01, got %+v", anthProv)
	}
}

func TestDevAllowedOriginsNoDefaultOriginsAndInitNoRemoteCurlPipe(t *testing.T) {
	withDefaults, err := devAllowedOriginsWithDefaults([]string{"https://llm.corp.example"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(withDefaults) != len(publicProviderOrigins)+1 {
		t.Fatalf("expected default origins + custom origin, got %v", withDefaults)
	}

	withoutDefaults, err := devAllowedOriginsWithDefaults([]string{"https://llm.corp.example"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(withoutDefaults) != 1 || withoutDefaults[0] != "https://llm.corp.example" {
		t.Fatalf("expected --no-default-origins to omit publicProviderOrigins, got %v", withoutDefaults)
	}

	rawInit, err := os.ReadFile("cmd_init.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawInit), "mise.run") {
		t.Fatal("cmd_init.go must not reference or execute remote https://mise.run shell scripts")
	}
}
