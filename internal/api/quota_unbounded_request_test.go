package api

import (
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// The refusal names what the profile does not allow, so that a developer can tell
// a server-side tool from a missing output limit.
func TestUnboundedRequestNamesTheReason(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	cfg := quotaHostTestConfig(now)
	for _, native := range []string{"uncached_input_tokens", "cached_tokens", "output_tokens", "thought_tokens"} {
		cfg.Tenants[0].Policy.Meters[native] = quotaplex.Meter{ID: native, Unit: "tokens"}
		cfg.Bindings[0].Meters[native] = native
	}
	cfg.Bindings[0].Profile = quotaProfileGeminiAgentic
	host, err := NewQuotaHost(t.Context(), cfg, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, &quotaHostTestBounds{input: 100, expiry: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	const contents = `"contents":[{"role":"user","parts":[{"text":"hello"}]}]`
	for name, tc := range map[string]struct{ body, want string }{
		"server tool":     {`{` + contents + `,"tools":[{"googleSearch":{}}],"generationConfig":{"maxOutputTokens":3}}`, "tools"},
		"no output limit": {`{` + contents + `}`, "generationConfig"},
		"video":           {`{"contents":[{"role":"user","parts":[{"videoMetadata":{}}]}],"generationConfig":{"maxOutputTokens":3}}`, "media"},
	} {
		t.Run(name, func(t *testing.T) {
			r, in := quotaHostTestInvocation(quotaHostTestIdentity(t, now, nil), "refused", tc.body)
			_, err := host.Prepare(r.Context(), r, in)
			if status := quotaHostTestStatus(t, err, 400); status.Code != "QUOTA_UNBOUNDED_REQUEST" || !strings.Contains(status.Message, tc.want) {
				t.Errorf("%q does not name %q", status.Message, tc.want)
			}
		})
	}
}
