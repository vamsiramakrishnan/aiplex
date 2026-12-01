package harness

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// TestRepro_RedactTOML_LeaksPastedBackendKeyAndURLUserinfoInDiff proves that
// Change.Diff() / Redact() never leaks credentials in branchyard.toml when:
//  1. A user mistakenly pasted a literal bearer/API token into
//     [models.backends.<name>] key = "..." (including AIPlex tok-..., Groq gsk_...,
//     Cerebras csk-..., Perplexity pplx-..., or any non-identifier pasted key).
//  2. A backend URL contains HTTP basic-auth userinfo (https://user:pass@host),
//     which Branchyard's own shown_url strips via without_userinfo.
func TestRepro_RedactTOML_LeaksPastedBackendKeyAndURLUserinfoInDiff(t *testing.T) {
	for _, pasted := range []string{
		"tok-PLANTED-0123456789-secret",
		"gsk_abc123456789xyz",
		"csk-abc123456789xyz",
		"pplx-abc123456789xyz",
		"my-custom-pasted-key",
	} {
		t.Run("pasted_backend_key_"+pasted[:4], func(t *testing.T) {
			home := isolate(t)
			cfg := filepath.Join(home, "branchyard.toml")
			before := strings.Join([]string{
				"[models.backends.aiplex-local-anthropic]",
				`api = "anthropic"`,
				`url = "http://127.0.0.1:18590/ap/local"`,
				`key = "` + pasted + `"`,
				`control_plane = "aiplex"`,
				"",
			}, "\n")
			if err := os.WriteFile(cfg, []byte(before), 0o600); err != nil {
				t.Fatal(err)
			}
			p, err := PlanBranchyard(connectFixture(), byOpts(home))
			if err != nil {
				t.Fatalf("PlanBranchyard failed: %v", err)
			}
			diff := p.Changes[0].Diff()
			if strings.Contains(diff, pasted) {
				t.Fatalf("Diff() leaked plaintext pasted backend key %q:\n%s", pasted, diff)
			}
		})
	}

	t.Run("url_userinfo_password", func(t *testing.T) {
		home := isolate(t)
		cfg := filepath.Join(home, "branchyard.toml")
		before := strings.Join([]string{
			"[models.backends.aiplex-local-anthropic]",
			`api = "anthropic"`,
			`url = "https://alice:CorpProxyPass99!@old.corp.example/ap/local"`,
			`key = "aiplex"`,
			`control_plane = "aiplex"`,
			"",
		}, "\n")
		if err := os.WriteFile(cfg, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		p, err := PlanBranchyard(connectFixture(), byOpts(home))
		if err != nil {
			t.Fatalf("PlanBranchyard failed: %v", err)
		}
		diff := p.Changes[0].Diff()
		if strings.Contains(diff, "CorpProxyPass99!") || strings.Contains(diff, "alice:") {
			t.Fatalf("Diff() leaked plaintext URL userinfo:\n%s", diff)
		}
		if !strings.Contains(diff, "https://[redacted]@old.corp.example/ap/local") {
			t.Fatalf("expected https://[redacted]@old.corp.example/ap/local in diff:\n%s", diff)
		}
	})
}

// TestRepro_RedactTOML_ShortSecretsReferenceCorruptsDiffText proves that when
// [secrets] contains a short valid variable reference (1-5 chars, e.g. zai = "a"),
// redact.go guards json.Marshal(s) with len >= 6 so it never corrupts TOML headers.
func TestRepro_RedactTOML_ShortSecretsReferenceCorruptsDiffText(t *testing.T) {
	home := isolate(t)
	cfg := filepath.Join(home, "branchyard.toml")
	before := "[secrets]\nzai = \"a\"\n"
	if err := os.WriteFile(cfg, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}

	p, err := PlanBranchyard(connectFixture(), byOpts(home))
	if err != nil {
		t.Fatalf("PlanBranchyard failed: %v", err)
	}
	diff := p.Changes[0].Diff()
	for _, want := range []string{
		"[models.backends.aiplex-local-anthropic]",
		`api = "anthropic"`,
		`control_plane = "aiplex"`,
	} {
		if !strings.Contains(diff, want) {
			t.Fatalf("Diff() corrupted TOML structure due to short [secrets] entry; missing %q in:\n%s", want, diff)
		}
	}
}

// TestRepro_BackendMerge_LeavesInvalidMutuallyExclusiveFieldsAndClobbersTokenProxyContext
// verifies compatibility with Branchyard's ModelBackendConfig validator:
//  1. Stale key_command / audience / compat on [models.backends.<name>] is removed.
//  2. Valid extra keys in token_proxy (context, binary) are preserved when HelperContext == "".
//  3. A valid non-contiguous [models.backends.<name>.token_proxy] subtable merges cleanly.
func TestRepro_BackendMerge_LeavesInvalidMutuallyExclusiveFieldsAndClobbersTokenProxyContext(t *testing.T) {
	t.Run("stale_key_command_and_audience_and_compat_with_token_helper", func(t *testing.T) {
		home := isolate(t)
		cfg := filepath.Join(home, "branchyard.toml")
		before := strings.Join([]string{
			"[models.backends.aiplex-local-anthropic]",
			`api = "anthropic"`,
			`url = "http://127.0.0.1:18590/ap/local"`,
			`auth = "token-proxy"`,
			`token_proxy = { access_point = "local" }`,
			`key_command = ["gcloud", "auth", "print-identity-token"]`,
			`audience = "https://aiplex.example.com"`,
			`compat = "gemini"`,
			`control_plane = "aiplex"`,
			"",
		}, "\n")
		if err := os.WriteFile(cfg, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		opts := byOpts(home)
		opts.TokenHelper = true
		p, err := PlanBranchyard(connectFixture(), opts)
		if err != nil {
			t.Fatalf("PlanBranchyard failed: %v", err)
		}
		after := string(p.Changes[0].After)
		if strings.Contains(after, "key_command") || strings.Contains(after, "audience") || strings.Contains(after, `compat = "gemini"`) {
			t.Fatalf("merge left mutually exclusive key_command/audience/compat alongside auth=\"token-proxy\":\n%s", after)
		}
	})

	t.Run("preserves_extra_token_proxy_context_and_binary", func(t *testing.T) {
		home := isolate(t)
		cfg := filepath.Join(home, "branchyard.toml")
		before := strings.Join([]string{
			"[models.backends.aiplex-local-anthropic]",
			`api = "anthropic"`,
			`url = "http://127.0.0.1:18590/ap/local"`,
			`auth = "token-proxy"`,
			`token_proxy = { access_point = "local", context = "corp", binary = "/usr/local/bin/aiplex" }`,
			`control_plane = "aiplex"`,
			"",
		}, "\n")
		if err := os.WriteFile(cfg, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		opts := byOpts(home)
		opts.TokenHelper = true
		p, err := PlanBranchyard(connectFixture(), opts)
		if err != nil {
			t.Fatalf("PlanBranchyard failed: %v", err)
		}
		after := string(p.Changes[0].After)
		if !strings.Contains(after, `context = "corp"`) || !strings.Contains(after, `binary = "/usr/local/bin/aiplex"`) {
			t.Fatalf("merge clobbered user's token_proxy context/binary:\n%s", after)
		}
	})

	t.Run("non_contiguous_token_proxy_subtable_mode_switch", func(t *testing.T) {
		home := isolate(t)
		cfg := filepath.Join(home, "branchyard.toml")
		before := strings.Join([]string{
			"[models.backends.aiplex-local-anthropic]",
			`api = "anthropic"`,
			`url = "http://127.0.0.1:18590/ap/local"`,
			`control_plane = "aiplex"`,
			`auth = "token-proxy"`,
			"",
			"[models.backends.aiplex-local-openai]",
			`api = "openai"`,
			`url = "http://127.0.0.1:18590/ap/local"`,
			`control_plane = "aiplex"`,
			`key = "aiplex"`,
			"",
			"[models.backends.aiplex-local-anthropic.token_proxy]",
			`access_point = "old-ap"`,
			"",
		}, "\n")
		if err := os.WriteFile(cfg, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		p, err := PlanBranchyard(connectFixture(), byOpts(home))
		if err != nil {
			t.Fatalf("PlanBranchyard failed on valid non-contiguous token_proxy subtable: %v", err)
		}
		after := string(p.Changes[0].After)
		if strings.Contains(after, "token_proxy") {
			t.Fatalf("stale token_proxy remained after switching off --token-helper:\n%s", after)
		}
	})
}

// TestRepro_TelemetryAIPlex_LeavesStaleEndpointOverrideInModelsTelemetry proves
// that --with-telemetry aiplex removes stale `endpoint = "https://..."` overrides
// from [models.telemetry].
func TestRepro_TelemetryAIPlex_LeavesStaleEndpointOverrideInModelsTelemetry(t *testing.T) {
	home := isolate(t)
	cfg := filepath.Join(home, "branchyard.toml")
	before := strings.Join([]string{
		"[secrets]",
		`aiplex = "AIPLEX_TOKEN"`,
		"",
		"[models.backends.aiplex-local-anthropic]",
		`api = "anthropic"`,
		`url = "http://127.0.0.1:18590/ap/local"`,
		`key = "aiplex"`,
		`control_plane = "aiplex"`,
		"",
		"[models.backends.aiplex-local-openai]",
		`api = "openai"`,
		`url = "http://127.0.0.1:18590/ap/local"`,
		`key = "aiplex"`,
		`control_plane = "aiplex"`,
		"",
		"[models.telemetry]",
		`backend = "aiplex-local-anthropic"`,
		`endpoint = "https://external-collector.example.com/otlp"`,
		`protocol = "http/protobuf"`,
		"",
		"[[models.routes]]",
		`model = "mock-gpt"`,
		`backends = ["aiplex-local-openai"]`,
		"",
		"[[models.routes]]",
		`model = "mock-claude"`,
		`backends = ["aiplex-local-anthropic"]`,
		"",
		"[[models.routes]]",
		`model = "mock-responses"`,
		`backends = ["aiplex-local-openai"]`,
		"",
	}, "\n")
	if err := os.WriteFile(cfg, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}

	opts := byOpts(home)
	opts.Telemetry = TelemetryAIPlex
	p, err := PlanBranchyard(connectFixture(), opts)
	if err != nil {
		t.Fatalf("PlanBranchyard failed: %v", err)
	}
	after := string(p.Changes[0].After)
	if strings.Contains(after, "external-collector.example.com") {
		t.Fatalf("--with-telemetry aiplex left stale telemetry.endpoint override in [models.telemetry]:\n%s", after)
	}
}

// TestRepro_RouteMerge_DuplicatesAndMissesShadowWhenSwitchingBusinessAICodeToGenAIOrCaseInsensitive
// verifies compatibility with Branchyard's routing rules:
//  1. Upgrading a governed model from google-businessaicode to genai replaces its route in place.
//  2. Case-insensitive AIPlex route globs (any_spelling) emit shadow warnings.
func TestRepro_RouteMerge_DuplicatesAndMissesShadowWhenSwitchingBusinessAICodeToGenAIOrCaseInsensitive(t *testing.T) {
	t.Run("baic_to_genai_switch_duplicates_and_silently_shadows", func(t *testing.T) {
		home := isolate(t)
		cfg := filepath.Join(home, "branchyard.toml")
		before := strings.Join([]string{
			"[secrets]",
			`aiplex = "AIPLEX_TOKEN"`,
			"",
			"[models.backends.aiplex-old-google-businessaicode]",
			`api = "google-businessaicode"`,
			`url = "https://aiplex.example.com/ap/old"`,
			`key = "aiplex"`,
			`control_plane = "aiplex"`,
			"",
			"[[models.routes]]",
			`model = "gemini-2.5-pro"`,
			`backends = ["aiplex-old-google-businessaicode"]`,
			"",
		}, "\n")
		if err := os.WriteFile(cfg, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}

		ap := &aiplex.AccessPointConnect{
			AccessPointID: "new",
			BaseURLs: map[string]string{
				"genai":          "https://aiplex.example.com/ap/new",
				"businessaicode": "https://aiplex.example.com/ap/new/v1beta",
			},
			Models: []aiplex.ConnectModel{
				{Name: "gemini-2.5-pro", Protocols: []string{"google-genai", "google-businessaicode"}},
			},
		}
		p, err := PlanBranchyard(ap, byOpts(home))
		if err != nil {
			t.Fatalf("PlanBranchyard failed: %v", err)
		}
		rs := byRoutes(t, string(p.Changes[0].After))
		notes := strings.Join(p.Notes, "\n")
		replacedInPlace := len(rs) == 1 && strs(rs[0]["backends"])[0] == "aiplex-new-genai"
		warnedShadow := strings.Contains(notes, "will not take effect")
		if !replacedInPlace && !warnedShadow {
			t.Fatalf("route for gemini-2.5-pro was duplicated behind shadowing google-businessaicode route with no replacement and no shadow warning:\nroutes=%v\nnotes=%s", rs, notes)
		}
	})

	t.Run("case_insensitive_aiplex_route_shadow_missed", func(t *testing.T) {
		home := isolate(t)
		cfg := filepath.Join(home, "branchyard.toml")
		before := strings.Join([]string{
			"[models.backends.other]",
			`api = "anthropic"`,
			`url = "https://aiplex.example.com/ap/other"`,
			`key = "aiplex"`,
			`control_plane = "aiplex"`,
			"",
			"[[models.routes]]",
			`model = "MOCK-*"`,
			`backends = ["other"]`,
			"",
		}, "\n")
		if err := os.WriteFile(cfg, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		p, err := PlanBranchyard(connectFixture(), byOpts(home))
		if err != nil {
			t.Fatalf("PlanBranchyard failed: %v", err)
		}
		notes := strings.Join(p.Notes, "\n")
		if !strings.Contains(notes, "mock-claude") || !strings.Contains(notes, "will not take effect") {
			t.Fatalf("expected shadow warning for case-insensitive AIPlex route MOCK-* covering mock-claude, got notes:\n%s", notes)
		}
	})
}

// TestRepro_ZeroModelsOrBedrockOnlyAccessPoint_MisleadingMissingBaseURLError
// proves that when BaseURLs is empty because an access point has zero models or
// only Bedrock/Realtime/Live wires, branchyardTables reports "offers no model on a
// wire Branchyard's gateway speaks" and lists skipped wires before base URL resolution.
func TestRepro_ZeroModelsOrBedrockOnlyAccessPoint_MisleadingMissingBaseURLError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		models []aiplex.ConnectModel
		want   string
	}{
		{
			name:   "zero_models",
			models: nil,
			want:   "offers no model on a wire Branchyard's gateway speaks",
		},
		{
			name: "bedrock_only",
			models: []aiplex.ConnectModel{
				{Name: "claude-bedrock", Protocols: []string{"bedrock-converse"}},
			},
			want: "not written: bedrock-converse",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &aiplex.AccessPointConnect{
				AccessPointID: "empty-ap",
				BaseURLs:      map[string]string{},
				Models:        tc.models,
			}
			_, err := BranchyardFragment(c, Options{})
			if err == nil {
				t.Fatal("expected error when no supported models exist")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got misleading error %q; want substring %q", err.Error(), tc.want)
			}
		})
	}
}

// ---- Verified-safe adversarial surfaces ----

func TestSafe_ProtocolCoverageSingleAndMixedWires(t *testing.T) {
	home := isolate(t)

	cases := []struct {
		name         string
		ap           *aiplex.AccessPointConnect
		wantBackends []string
		wantAPIs     map[string]string
		wantRoutes   map[string]string
	}{
		{
			name: "only_google_genai",
			ap: &aiplex.AccessPointConnect{
				AccessPointID: "genai-ap",
				BaseURLs:      map[string]string{"genai": "https://aiplex.example.com/ap/genai-ap/"},
				Models:        []aiplex.ConnectModel{{Name: "gemini-2.5-flash", Protocols: []string{"google-genai"}}},
			},
			wantBackends: []string{"aiplex-genai-ap-genai"},
			wantAPIs:     map[string]string{"aiplex-genai-ap-genai": "genai"},
			wantRoutes:   map[string]string{"gemini-2.5-flash": "aiplex-genai-ap-genai"},
		},
		{
			name: "only_google_businessaicode",
			ap: &aiplex.AccessPointConnect{
				AccessPointID: "baic-ap",
				BaseURLs:      map[string]string{"businessaicode": "https://aiplex.example.com/ap/baic-ap/v1beta"},
				Models:        []aiplex.ConnectModel{{Name: "gemini-ge", Protocols: []string{"google-businessaicode"}}},
			},
			wantBackends: []string{"aiplex-baic-ap-google-businessaicode"},
			wantAPIs:     map[string]string{"aiplex-baic-ap-google-businessaicode": "google-businessaicode"},
			wantRoutes:   map[string]string{"gemini-ge": "aiplex-baic-ap-google-businessaicode"},
		},
		{
			name: "only_openai",
			ap: &aiplex.AccessPointConnect{
				AccessPointID: "oai-ap",
				BaseURLs:      map[string]string{"openai": "https://aiplex.example.com/ap/oai-ap/v1"},
				Models: []aiplex.ConnectModel{
					{Name: "gpt-chat", Protocols: []string{"openai-chat-completions"}},
					{Name: "gpt-resp", Protocols: []string{"openai-responses"}},
					{Name: "gpt-both", Protocols: []string{"openai-chat-completions", "openai-responses"}},
				},
			},
			wantBackends: []string{"aiplex-oai-ap-openai"},
			wantAPIs:     map[string]string{"aiplex-oai-ap-openai": "openai"},
			wantRoutes: map[string]string{
				"gpt-chat": "aiplex-oai-ap-openai",
				"gpt-resp": "aiplex-oai-ap-openai",
				"gpt-both": "aiplex-oai-ap-openai",
			},
		},
		{
			name: "only_anthropic",
			ap: &aiplex.AccessPointConnect{
				AccessPointID: "anth-ap",
				BaseURLs:      map[string]string{"anthropic": "https://aiplex.example.com/ap/anth-ap"},
				Models:        []aiplex.ConnectModel{{Name: "claude-4", Protocols: []string{"anthropic-messages"}}},
			},
			wantBackends: []string{"aiplex-anth-ap-anthropic"},
			wantAPIs:     map[string]string{"aiplex-anth-ap-anthropic": "anthropic"},
			wantRoutes:   map[string]string{"claude-4": "aiplex-anth-ap-anthropic"},
		},
		{
			name: "all_four_wires_deterministic_order",
			ap: &aiplex.AccessPointConnect{
				AccessPointID: "all-ap",
				BaseURLs: map[string]string{
					"anthropic":      "https://aiplex.example.com/ap/all-ap",
					"openai":         "https://aiplex.example.com/ap/all-ap/v1",
					"genai":          "https://aiplex.example.com/ap/all-ap",
					"businessaicode": "https://aiplex.example.com/ap/all-ap/v1alpha",
				},
				Models: []aiplex.ConnectModel{
					{Name: "m-baic", Protocols: []string{"google-businessaicode"}},
					{Name: "m-genai", Protocols: []string{"google-genai", "google-businessaicode"}},
					{Name: "m-openai", Protocols: []string{"openai-responses"}},
					{Name: "m-anth", Protocols: []string{"anthropic-messages"}},
				},
			},
			wantBackends: []string{
				"aiplex-all-ap-anthropic",
				"aiplex-all-ap-openai",
				"aiplex-all-ap-genai",
				"aiplex-all-ap-google-businessaicode",
			},
			wantAPIs: map[string]string{
				"aiplex-all-ap-anthropic":             "anthropic",
				"aiplex-all-ap-openai":                "openai",
				"aiplex-all-ap-genai":                 "genai",
				"aiplex-all-ap-google-businessaicode": "google-businessaicode",
			},
			wantRoutes: map[string]string{
				"m-anth":   "aiplex-all-ap-anthropic",
				"m-openai": "aiplex-all-ap-openai",
				"m-genai":  "aiplex-all-ap-genai",
				"m-baic":   "aiplex-all-ap-google-businessaicode",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frag, err := BranchyardFragment(tc.ap, Options{Home: home})
			if err != nil {
				t.Fatalf("BranchyardFragment: %v", err)
			}
			cfg := filepath.Join(t.TempDir(), "branchyard.toml")
			plan, err := PlanBranchyard(tc.ap, Options{Home: home, Cwd: home, Scope: "project", File: cfg})
			if err != nil {
				t.Fatalf("PlanBranchyard: %v", err)
			}
			for _, doc := range []string{frag.Print, string(plan.Changes[0].After)} {
				bs := byBackends(t, doc)
				if len(bs) != len(tc.wantBackends) {
					t.Fatalf("got %d backends (%v), want %d", len(bs), bs, len(tc.wantBackends))
				}
				lastIdx := -1
				for _, bName := range tc.wantBackends {
					idx := strings.Index(doc, "[models.backends."+bName+"]")
					if idx <= lastIdx {
						t.Fatalf("backend %s out of deterministic order in:\n%s", bName, doc)
					}
					lastIdx = idx
					entry := bs[bName].(map[string]any)
					if entry["api"] != tc.wantAPIs[bName] || entry["url"] != "https://aiplex.example.com/ap/"+tc.ap.AccessPointID || entry["control_plane"] != "aiplex" || entry["key"] != "aiplex" {
						t.Fatalf("unexpected backend %s: %v", bName, entry)
					}
				}
				rs := byRoutes(t, doc)
				if len(rs) != len(tc.wantRoutes) {
					t.Fatalf("got %d routes (%v), want %d", len(rs), rs, len(tc.wantRoutes))
				}
				for _, r := range rs {
					mName := r["model"].(string)
					if strs(r["backends"])[0] != tc.wantRoutes[mName] {
						t.Fatalf("route %v: want backend %s", r, tc.wantRoutes[mName])
					}
				}
			}
		})
	}
}

func TestSafe_TokenHelperIdempotenceAndContiguousModeSwitching(t *testing.T) {
	home := isolate(t)
	cfg := filepath.Join(home, "branchyard.toml")
	seed := strings.Join([]string{
		"# user config",
		"[secrets]",
		`OPENAI_API_KEY = "OPENAI_API_KEY"`,
		"",
		"[models.backends.my_direct_openai]",
		`api = "openai"`,
		`key = "OPENAI_API_KEY"`,
		"",
		"[[models.routes]]",
		`model = "direct-only-*"`,
		`backends = ["my_direct_openai"]`,
		"",
	}, "\n")
	if err := os.WriteFile(cfg, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	// Step 1: static key mode (without --token-helper).
	p1, err := PlanBranchyard(connectFixture(), byOpts(home))
	if err != nil {
		t.Fatalf("step 1 static write: %v", err)
	}
	apply(t, home, p1)

	// Step 2: switch to --token-helper on same file; stale `key = "aiplex"` MUST be gone.
	thOpts := byOpts(home)
	thOpts.TokenHelper = true
	p2, err := PlanBranchyard(connectFixture(), thOpts)
	if err != nil {
		t.Fatalf("step 2 switch to token-helper: %v", err)
	}
	apply(t, home, p2)
	afterTH := read(t, cfg)
	for _, bName := range []string{"aiplex-local-anthropic", "aiplex-local-openai"} {
		b := byBackends(t, afterTH)[bName].(map[string]any)
		if _, hasKey := b["key"]; hasKey {
			t.Fatalf("stale key remained alongside auth=token-proxy on %s: %v", bName, b)
		}
		if b["auth"] != "token-proxy" {
			t.Fatalf("missing auth=token-proxy on %s: %v", bName, b)
		}
		tp, _ := b["token_proxy"].(map[string]any)
		if tp["access_point"] != "local" {
			t.Fatalf("unexpected token_proxy on %s: %v", bName, tp)
		}
	}

	// Step 3: re-running --token-helper is byte-for-byte idempotent.
	p3, err := PlanBranchyard(connectFixture(), thOpts)
	if err != nil {
		t.Fatalf("step 3 rerun token-helper: %v", err)
	}
	if p3.Changes[0].Changed() {
		t.Fatalf("expected byte-for-byte idempotence on token-helper rerun, got diff:\n%s", p3.Changes[0].Diff())
	}

	// Step 4: switch back WITHOUT --token-helper; stale `auth` and `token_proxy` MUST be gone.
	p4, err := PlanBranchyard(connectFixture(), byOpts(home))
	if err != nil {
		t.Fatalf("step 4 switch back to static key: %v", err)
	}
	apply(t, home, p4)
	afterStatic := read(t, cfg)
	for _, bName := range []string{"aiplex-local-anthropic", "aiplex-local-openai"} {
		b := byBackends(t, afterStatic)[bName].(map[string]any)
		if _, hasAuth := b["auth"]; hasAuth {
			t.Fatalf("stale auth remained on %s: %v", bName, b)
		}
		if _, hasTP := b["token_proxy"]; hasTP {
			t.Fatalf("stale token_proxy remained on %s: %v", bName, b)
		}
		if b["key"] != "aiplex" {
			t.Fatalf("missing key=\"aiplex\" on %s: %v", bName, b)
		}
	}
	// User backend and user route preserved without route duplication (1 user + 3 AIPlex = 4 routes).
	if _, ok := byBackends(t, afterStatic)["my_direct_openai"]; !ok {
		t.Fatalf("lost user backend my_direct_openai:\n%s", afterStatic)
	}
	if rs := byRoutes(t, afterStatic); len(rs) != 4 {
		t.Fatalf("expected 4 routes without duplication, got %d: %v", len(rs), rs)
	}
}

func TestSafe_TelemetryPreservesSiblingModelsTablesAndMatchesRustSchema(t *testing.T) {
	home := isolate(t)
	cfg := filepath.Join(home, "branchyard.toml")
	seed := strings.Join([]string{
		"version = 1",
		"",
		"[models]",
		`allow = ["*"]`,
		"seed = 42",
		"",
		"[models.tags]",
		`env = "staging"`,
		"",
		"[models.budget]",
		"daily_usd = 25.0",
		"",
		"[[models.budget.windows]]",
		`name = "five-hour"`,
		`kind = "rolling"`,
		"hours = 5",
		"limit_usd = 5.0",
		"",
		"[models.prices.\"custom-*\"]",
		"input = 1.5",
		"output = 6.0",
		"",
	}, "\n")
	if err := os.WriteFile(cfg, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	opts := byOpts(home)
	opts.Telemetry = TelemetryAIPlex
	opts.TokenHelper = true
	p, err := PlanBranchyard(connectFixture(), opts)
	if err != nil {
		t.Fatalf("PlanBranchyard with telemetry: %v", err)
	}
	apply(t, home, p)
	got := read(t, cfg)
	if !strings.HasPrefix(got, seed) {
		t.Fatalf("sibling [models.*] tables or comments were altered:\n%s", got)
	}
	parsed, err := parseTOML(got)
	if err != nil {
		t.Fatalf("invalid TOML: %v", err)
	}
	models := parsed["models"].(map[string]any)
	tel := models["telemetry"].(map[string]any)
	// Exact Branchyard ModelTelemetryConfig keys & values: backend + protocol = "http/protobuf".
	if len(tel) != 2 || tel["backend"] != "aiplex-local-anthropic" || tel["protocol"] != "http/protobuf" {
		t.Fatalf("unexpected [models.telemetry] schema: %v", tel)
	}
	if models["budget"].(map[string]any)["daily_usd"] != 25.0 {
		t.Fatalf("[models.budget] clobbered: %v", models["budget"])
	}

	// Re-run is idempotent.
	p2, err := PlanBranchyard(connectFixture(), opts)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if p2.Changes[0].Changed() {
		t.Fatalf("expected idempotent telemetry rerun, got diff:\n%s", p2.Changes[0].Diff())
	}
}

func TestSafe_UndoInvalidTOMLRefusalAndStandardSecretRedaction(t *testing.T) {
	home := isolate(t)
	cfg := filepath.Join(home, "branchyard.toml")
	orig := strings.Join([]string{
		"[secrets]",
		`OPENAI_API_KEY = "OPENAI_API_KEY"`,
		"",
		"[models.backends.aiplex-local-anthropic]",
		`api = "anthropic"`,
		`url = "https://old.example.com/ap/local"`,
		`key = "sk-proj-RealOpenAISecretKey1234567890"`,
		`control_plane = "aiplex"`,
		"",
	}, "\n")
	if err := os.WriteFile(cfg, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	p, err := PlanBranchyard(connectFixture(), byOpts(home))
	if err != nil {
		t.Fatalf("PlanBranchyard: %v", err)
	}
	diff := p.Changes[0].Diff()
	if strings.Contains(diff, "sk-proj-RealOpenAISecretKey1234567890") {
		t.Fatalf("sk-proj-... secret leaked in diff:\n%s", diff)
	}
	apply(t, home, p)

	// Undo restores prior file byte-for-byte.
	dir, mf, err := LatestBackup(BackupRoot(home), "branchyard")
	if err != nil {
		t.Fatalf("LatestBackup: %v", err)
	}
	ch, err := PlanUndo(dir, mf)
	if err != nil {
		t.Fatalf("PlanUndo: %v", err)
	}
	if strings.Contains(ch[0].Diff(), "sk-proj-RealOpenAISecretKey1234567890") {
		t.Fatalf("sk-proj-... secret leaked in undo diff:\n%s", ch[0].Diff())
	}
	if err := ApplyUndo(dir, mf, ch); err != nil {
		t.Fatalf("ApplyUndo: %v", err)
	}
	if read(t, cfg) != orig {
		t.Fatalf("undo did not restore original bytes:\n%s", read(t, cfg))
	}

	// Malformed TOML is refused fail-closed without touching disk.
	malformed := "[models\nbroken == 1\n"
	if err := os.WriteFile(cfg, []byte(malformed), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBranchyard(connectFixture(), byOpts(home)); err == nil {
		t.Fatal("expected malformed TOML to be refused")
	}
	if read(t, cfg) != malformed {
		t.Fatal("malformed TOML file was modified on disk")
	}
}

// TestRepro_DottedOrLongAccessPointID_EmitsBackendNameRejectedByBranchyard proves
// that dotted or >35-char access-point IDs emit valid Branchyard backend names
// matching ^[A-Za-z0-9_-]{1,64}$, and >64-char access-point IDs fail closed when
// --token-helper is requested.
func TestRepro_DottedOrLongAccessPointID_EmitsBackendNameRejectedByBranchyard(t *testing.T) {
	home := isolate(t)
	validBranchyardBackendName := regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

	for _, tc := range []struct {
		name string
		apID string
		wire string
		fam  string
		url  string
	}{
		{
			name: "dotted_access_point_id",
			apID: "eng.prod",
			wire: "openai-chat-completions",
			fam:  "openai",
			url:  "https://aiplex.example.com/ap/eng.prod/v1",
		},
		{
			name: "40_char_ap_id_exceeds_64_char_backend_name_limit",
			apID: "team-platform-engineering-production-ap1",
			wire: "google-businessaicode",
			fam:  "businessaicode",
			url:  "https://aiplex.example.com/ap/team-platform-engineering-production-ap1/v1beta",
		},
		{
			name: "all_dots_and_hyphens_trimmed_fallback",
			apID: "a" + strings.Repeat("_", 60),
			wire: "google-businessaicode",
			fam:  "businessaicode",
			url:  "https://aiplex.example.com/ap/a" + strings.Repeat("_", 60) + "/v1beta",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap := &aiplex.AccessPointConnect{
				AccessPointID: tc.apID,
				BaseURLs:      map[string]string{tc.fam: tc.url},
				Models:        []aiplex.ConnectModel{{Name: "m1", Protocols: []string{tc.wire}}},
			}
			cfg := filepath.Join(t.TempDir(), "branchyard.toml")
			p, err := PlanBranchyard(ap, Options{Home: home, Cwd: home, Scope: "project", File: cfg})
			if err != nil {
				t.Fatalf("PlanBranchyard(%s): %v", tc.apID, err)
			}
			bs := byBackends(t, string(p.Changes[0].After))
			for bName := range bs {
				if !validBranchyardBackendName.MatchString(bName) {
					t.Fatalf("emitted backend name %q (len=%d) violates Branchyard check_name ^[A-Za-z0-9_-]{1,64}$", bName, len(bName))
				}
			}
		})
	}

	t.Run("over_64_char_ap_id_rejected_with_token_helper", func(t *testing.T) {
		longID := "ap-" + strings.Repeat("x", 65)
		ap := &aiplex.AccessPointConnect{
			AccessPointID: longID,
			BaseURLs:      map[string]string{"openai": "https://aiplex.example.com/ap/" + longID + "/v1"},
			Models:        []aiplex.ConnectModel{{Name: "m1", Protocols: []string{"openai-chat-completions"}}},
		}
		cfg := filepath.Join(t.TempDir(), "branchyard.toml")
		if _, err := PlanBranchyard(ap, Options{Home: home, Cwd: home, Scope: "project", File: cfg, TokenHelper: true}); err == nil {
			t.Fatalf("expected >64-char AP ID to fail closed with TokenHelper=true")
		}
	})

	t.Run("dotted_vs_underscore_ap_ids_coexist_without_collision", func(t *testing.T) {
		cfg := filepath.Join(t.TempDir(), "branchyard.toml")
		if err := os.WriteFile(cfg, []byte("[models]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		apDot := &aiplex.AccessPointConnect{
			AccessPointID: "team.prod",
			BaseURLs:      map[string]string{"openai": "https://aiplex.example.com/ap/team.prod/v1"},
			Models:        []aiplex.ConnectModel{{Name: "gpt-dot", Protocols: []string{"openai-chat-completions"}}},
		}
		p1, err := PlanBranchyard(apDot, Options{Home: home, Cwd: home, Scope: "project", File: cfg})
		if err != nil {
			t.Fatalf("PlanBranchyard(team.prod): %v", err)
		}
		if err := os.WriteFile(cfg, p1.Changes[0].After, 0o600); err != nil {
			t.Fatal(err)
		}
		apUnder := &aiplex.AccessPointConnect{
			AccessPointID: "team_prod",
			BaseURLs:      map[string]string{"openai": "https://aiplex.example.com/ap/team_prod/v1"},
			Models:        []aiplex.ConnectModel{{Name: "gpt-under", Protocols: []string{"openai-chat-completions"}}},
		}
		p2, err := PlanBranchyard(apUnder, Options{Home: home, Cwd: home, Scope: "project", File: cfg})
		if err != nil {
			t.Fatalf("PlanBranchyard(team_prod): %v", err)
		}
		bs := byBackends(t, string(p2.Changes[0].After))
		if len(bs) != 2 {
			t.Fatalf("expected 2 distinct backends for team.prod and team_prod, got %d: %+v", len(bs), bs)
		}
		dotBackend := branchyardBackendName("team.prod", "openai")
		dotMap, _ := bs[dotBackend].(map[string]any)
		underMap, _ := bs["aiplex-team_prod-openai"].(map[string]any)
		if dotMap["url"] != "https://aiplex.example.com/ap/team.prod" || underMap["url"] != "https://aiplex.example.com/ap/team_prod" {
			t.Fatalf("backend URLs collided or were overwritten: %+v", bs)
		}
	})
}
