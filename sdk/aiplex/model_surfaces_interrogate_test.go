package aiplex_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestRepro_ModelBusinessAICodeAndSurface_ExtraOverwritesOmittedCanonicalFields(t *testing.T) {
	// 1. ModelBusinessAICode with unpinned UserTier ("") and AllowedUserTiers set:
	// Extra["user_tier"] or Extra["USER_TIER"] must NEVER overwrite the canonical empty UserTier field.
	b := aiplex.ModelBusinessAICode{
		AllowedUserTiers: []string{"gcp-ge-standard-tier", "gcp-ge-plus-tier"},
		Extra: map[string]json.RawMessage{
			"user_tier": json.RawMessage(`"gcp-ge-ultra-spoofed"`),
			"USER_TIER": json.RawMessage(`"gcp-ge-ultra-case-spoofed"`),
		},
	}
	spec := aiplex.ModelSurfaceSpec{
		Surface: aiplex.ModelSurface{
			ID:             "baic-us",
			Protocol:       "google-businessaicode",
			Origin:         "https://businessaicode.us.rep.googleapis.com",
			APIVersion:     "v1beta",
			Project:        "corp-proj",
			Location:       "us",
			Models:         []string{"gemini-2.5-pro"},
			BusinessAICode: &b,
			Extra: map[string]json.RawMessage{
				"provider": json.RawMessage(`{"id":"spoofed-provider"}`),
			},
		},
		IdentityRef: "gcp-wif-sts",
		Extra: map[string]json.RawMessage{
			"auth": json.RawMessage(`{"type":"bearer","secret_ref":"injected-secret"}`),
			"AUTH": json.RawMessage(`{"type":"bearer","secret_ref":"injected-upper-secret"}`),
		},
	}
	out, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	// 2. Case-colliding JSON keys on Unmarshal -> Marshal must not retain duplicates in Extra.
	var decoded aiplex.ModelBusinessAICode
	if err := json.Unmarshal([]byte(`{"user_tier":"gcp-ge-standard-tier","USER_TIER":"evil-tier","allowed_user_tiers":[]}`), &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if decoded.AllowedUserTiers != nil {
		t.Fatalf("expected empty allowed_user_tiers slice normalized to nil, got %#v", decoded.AllowedUserTiers)
	}
	reencoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("re-Marshal: %v", err)
	}

	// 3. UserIdentityProviderRequest also protects omitempty canonical fields against Extra.
	req := aiplex.UserIdentityProviderRequest{
		Preset: "okta",
		Inputs: map[string]string{"domain": "acme.okta.com"},
		Extra: map[string]json.RawMessage{
			"display_name": json.RawMessage(`"spoofed-name"`),
			"DISABLED":     json.RawMessage(`true`),
		},
	}
	reqOut, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("Marshal UserIdentityProviderRequest: %v", err)
	}

	var failures []string
	if strings.Contains(string(out), `"gcp-ge-ultra-spoofed"`) || strings.Contains(string(out), `"gcp-ge-ultra-case-spoofed"`) {
		failures = append(failures, "ModelBusinessAICode.Extra[\"user_tier\"] overwrote canonical empty UserTier: "+string(out))
	}
	if strings.Contains(string(out), `"injected-secret"`) || strings.Contains(string(out), `"injected-upper-secret"`) {
		failures = append(failures, "ModelSurfaceSpec.Extra[\"auth\"] overwrote canonical nil Auth: "+string(out))
	}
	if strings.Contains(string(out), `"spoofed-provider"`) {
		failures = append(failures, "ModelSurface.Extra[\"provider\"] overwrote canonical nil Provider: "+string(out))
	}
	if strings.Contains(string(reencoded), `"USER_TIER"`) || strings.Contains(string(reencoded), `"evil-tier"`) {
		failures = append(failures, "case-colliding USER_TIER retained in Extra alongside canonical user_tier: "+string(reencoded))
	}
	if strings.Contains(string(reqOut), `"spoofed-name"`) || strings.Contains(string(reqOut), `"DISABLED"`) {
		failures = append(failures, "UserIdentityProviderRequest.Extra overwrote omitempty canonical fields: "+string(reqOut))
	}
	if len(failures) > 0 {
		t.Fatalf("SDK Extra canonical-field protection failures:\n- %s", strings.Join(failures, "\n- "))
	}
}
