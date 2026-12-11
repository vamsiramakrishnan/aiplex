package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func putAPFixtureResource(t *testing.T, store resources.Store, kind, id string, spec any) {
	t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var expected uint64
	if existing, gerr := store.Get(t.Context(), "tenant", kind, id); gerr == nil {
		expected = existing.Revision
	} else if !errors.Is(gerr, resources.ErrNotFound) {
		t.Fatal(gerr)
	}
	if _, err := store.Put(t.Context(), resources.Record{TenantID: "tenant", Kind: kind, ID: id, Spec: raw}, expected); err != nil {
		t.Fatal(err)
	}
}

func TestModelCapabilitiesPrecedenceAndUnknownOmission(t *testing.T) {
	f := newAPFixture(t)

	// Configure surface-level capabilities on "genai" (adding gemini-2.5-flash without caps
	// and unknown-internal-model for unknown omission).
	var genaiConn ModelConnection
	rawRec, err := f.store.Get(t.Context(), "tenant", "model-surface", "genai")
	if err != nil {
		t.Fatal(err)
	}
	if err := decodeSpec(rawRec.Spec, &genaiConn); err != nil {
		t.Fatal(err)
	}
	genaiConn.Surface.Models = append(genaiConn.Surface.Models, "gemini-2.5-flash", "unknown-internal-model")
	genaiConn.Surface.ModelCapabilities = map[string]modelapi.ModelCapabilities{
		"gemini-2.5-pro": {
			InputTokenLimit:   int64Ptr(2097152),
			OutputTokenLimit:  int64Ptr(65536),
			ThinkingSupported: boolPtr(true),
			DefaultTier:       "pro",
		},
	}
	putAPFixtureResource(t, f.store, "model-surface", "genai", genaiConn)

	// Configure explicit entry overrides on claude (thinking_supported=false) and gemini-pro (InputTokenLimit override),
	// plus unconfigured gemini-flash and unknown-cap-model.
	ap := apSpec()
	ap.Models = append(ap.Models,
		AccessPointModel{
			Name:        "gemini-flash",
			SurfaceRef:  "genai",
			NativeModel: "gemini-2.5-flash",
		},
		AccessPointModel{
			Name:        "unknown-cap-model",
			SurfaceRef:  "genai",
			NativeModel: "unknown-internal-model",
		},
	)
	for i := range ap.Models {
		if ap.Models[i].Name == "claude" {
			ap.Models[i].Capabilities = &modelapi.ModelCapabilities{
				InputTokenLimit:   int64Ptr(200000),
				OutputTokenLimit:  int64Ptr(16384),
				ThinkingSupported: boolPtr(false),
			}
		}
		if ap.Models[i].Name == "gemini-pro" {
			// Entry override wins over surface InputTokenLimit while inheriting surface OutputTokenLimit, ThinkingSupported, and DefaultTier.
			ap.Models[i].Capabilities = &modelapi.ModelCapabilities{
				InputTokenLimit: int64Ptr(1500000),
			}
		}
	}
	putAPFixtureResource(t, f.store, AccessPointKind, "ide", ap)
	f.as(apUser("alice"), "llm:model:*")

	// 1. GenAI /v1beta/models
	wGenAI := f.do(http.MethodGet, "/ap/ide/v1beta/models", "")
	if wGenAI.Code != http.StatusOK {
		t.Fatalf("v1beta/models: %d %s", wGenAI.Code, wGenAI.Body.String())
	}
	genBody := decodeJSON(t, wGenAI)
	modelsList, _ := genBody["models"].([]any)
	byGenName := map[string]map[string]any{}
	for _, item := range modelsList {
		m := item.(map[string]any)
		byGenName[m["name"].(string)] = m
	}

	gPro := byGenName["models/gemini-pro"]
	if gPro == nil {
		t.Fatalf("missing models/gemini-pro in %s", wGenAI.Body.String())
	}
	if got := gPro["inputTokenLimit"]; got != float64(1500000) {
		t.Fatalf("expected entry override inputTokenLimit=1500000, got %v", got)
	}
	if got := gPro["outputTokenLimit"]; got != float64(65536) {
		t.Fatalf("expected surface inherited outputTokenLimit=65536, got %v", got)
	}
	if got := gPro["thinking"]; got != true {
		t.Fatalf("expected surface inherited thinking=true, got %v", got)
	}

	unk := byGenName["models/unknown-cap-model"]
	if unk == nil {
		t.Fatalf("missing models/unknown-cap-model in %s", wGenAI.Body.String())
	}
	for _, omitted := range []string{"inputTokenLimit", "outputTokenLimit", "thinking"} {
		if _, present := unk[omitted]; present {
			t.Fatalf("unknown capability %q must be omitted, not zero/false: %v", omitted, unk)
		}
	}

	// 2. OpenAI /v1/models
	wOAI := f.do(http.MethodGet, "/ap/ide/v1/models", "")
	if wOAI.Code != http.StatusOK {
		t.Fatalf("v1/models openai: %d %s", wOAI.Code, wOAI.Body.String())
	}
	oaiBody := decodeJSON(t, wOAI)
	byOAI := map[string]map[string]any{}
	for _, item := range oaiBody["data"].([]any) {
		m := item.(map[string]any)
		byOAI[m["id"].(string)] = m
	}
	claudeCaps, _ := byOAI["claude"]["capabilities"].(map[string]any)
	if claudeCaps["input_token_limit"] != float64(200000) || claudeCaps["output_token_limit"] != float64(16384) || claudeCaps["thinking_supported"] != false {
		t.Fatalf("expected explicit claude capabilities including thinking_supported=false, got %v", byOAI["claude"])
	}
	gProCaps, _ := byOAI["gemini-pro"]["capabilities"].(map[string]any)
	if gProCaps["input_token_limit"] != float64(1500000) || gProCaps["output_token_limit"] != float64(65536) || gProCaps["thinking_supported"] != true || gProCaps["default_tier"] != "pro" {
		t.Fatalf("expected merged gemini-pro capabilities, got %v", byOAI["gemini-pro"])
	}
	if unkOAI := byOAI["unknown-cap-model"]; unkOAI["capabilities"] != nil {
		t.Fatalf("expected unknown capabilities omitted on /v1/models, got %v", unkOAI)
	}

	// 3. Anthropic /v1/models with anthropic-version header
	wAnth := f.do(http.MethodGet, "/ap/ide/v1/models", "", "anthropic-version", "2023-06-01")
	if wAnth.Code != http.StatusOK {
		t.Fatalf("v1/models anthropic: %d %s", wAnth.Code, wAnth.Body.String())
	}
	anthBody := decodeJSON(t, wAnth)
	byAnth := map[string]map[string]any{}
	for _, item := range anthBody["data"].([]any) {
		m := item.(map[string]any)
		byAnth[m["id"].(string)] = m
	}
	anthCaps, _ := byAnth["claude"]["capabilities"].(map[string]any)
	if anthCaps["input_token_limit"] != float64(200000) || anthCaps["output_token_limit"] != float64(16384) || anthCaps["thinking_supported"] != false {
		t.Fatalf("expected anthropic /v1/models capabilities object, got %v", byAnth["claude"])
	}
	if unkAnth := byAnth["unknown-cap-model"]; unkAnth["capabilities"] != nil {
		t.Fatalf("expected unknown Anthropic capabilities omitted, got %v", unkAnth)
	}
}

func TestModelListingPropagatesRegisteredClientCallerKindToAccessPolicy(t *testing.T) {
	f := newAPFixture(t)
	reg := clientplex.Registration{
		ID:               "client-agy-cli",
		ProfileID:        "antigravity",
		Mode:             "gateway",
		Protocol:         clientplex.GenAI,
		DestinationRef:   "ide",
		PrincipalBinding: "principal:any",
		AuthMode:         "gateway-key",
	}
	putAPFixtureResource(t, f.store, clientplex.Kind, "client-agy-cli", reg)

	ap := apSpec()
	ap.CallerKinds = []string{CallerUser, CallerClient}
	ap.Models = []AccessPointModel{
		{Name: "gemini-pro", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"},
		{Name: "claude", SurfaceRef: "claude", NativeModel: "claude-sonnet-4-5"},
	}
	putAPFixtureResource(t, f.store, AccessPointKind, "ide", ap)

	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:            "deny-claude-for-clients",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{
			{
				ID:     "deny-client-claude",
				Planes: []string{accesspolicy.PlaneModel},
				Effect: accesspolicy.EffectDeny,
				When:   `caller.kind == "client" && model.alias == "claude"`,
			},
		},
	})

	clientCaller := apUser("alice")
	clientCaller.AuthorizedParty = "client-agy-cli"
	f.as(clientCaller, "llm:model:*")

	wOAI := f.do(http.MethodGet, "/ap/ide/v1/models", "")
	if wOAI.Code != http.StatusOK {
		t.Fatalf("v1/models failed: %d %s", wOAI.Code, wOAI.Body.String())
	}
	oai := decodeJSON(t, wOAI)
	items := oai["data"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != "gemini-pro" {
		t.Fatalf("expected client caller.kind policy to hide claude on /v1/models, got %s", wOAI.Body.String())
	}

	wGen := f.do(http.MethodGet, "/ap/ide/v1beta/models", "")
	if wGen.Code != http.StatusOK {
		t.Fatalf("v1beta/models failed: %d %s", wGen.Code, wGen.Body.String())
	}
	gen := decodeJSON(t, wGen)
	gItems := gen["models"].([]any)
	if len(gItems) != 1 || gItems[0].(map[string]any)["name"] != "models/gemini-pro" {
		t.Fatalf("expected client caller.kind policy to keep gemini-pro on /v1beta/models, got %s", wGen.Body.String())
	}
}
