package capability

import (
	"errors"
	"strings"
	"testing"
)

func TestConstructorsAndFormatCanonical(t *testing.T) {
	cases := []struct {
		name string
		uri  URI
		want string
	}{
		{"model", ForModel("acme", "gpt-4o-mini"), "aiplex://acme/model/gpt-4o-mini"},
		{"tool", ForTool("acme", "github"), "aiplex://acme/tool/github"},
		{"skill", ForSkill("acme", "dev-repo-audit"), "aiplex://acme/skill/dev-repo-audit"},
		{"agent", ForAgent("acme", "a2aplex:local-agent"), "aiplex://acme/agent/a2aplex:local-agent"},
		{"memory", ForMemory("acme", "workspace-mem"), "aiplex://acme/memory/workspace-mem"},
		{"access-point", ForAccessPoint("acme", "eng-prod"), "aiplex://acme/access-point/eng-prod"},
		{"budget", ForBudget("acme", "monthly-cap"), "aiplex://acme/budget/monthly-cap"},
		{"policy", ForPolicy("acme", "interns-no-opus"), "aiplex://acme/policy/interns-no-opus"},
		{"run", ForRun("acme", "run_123"), "aiplex://acme/run/run_123"},
		{"workspace", ForWorkspace("acme", "ws-main"), "aiplex://acme/workspace/ws-main"},
		{"approval", ForApproval("acme", "elev-1"), "aiplex://acme/approval/elev-1"},
		{"alert", ForAlert("acme", "wh-1"), "aiplex://acme/alert/wh-1"},
		{"deployment", ForDeployment("acme", "plan-1"), "aiplex://acme/deployment/plan-1"},
		{"delegation", ForDelegation("acme", "del-1"), "aiplex://acme/delegation/del-1"},
		{"client", ForClient("acme", "cli-1"), "aiplex://acme/client/cli-1"},
	}

	if len(cases) != len(SupportedPlanes()) {
		t.Fatalf("test cases cover %d planes, SupportedPlanes has %d", len(cases), len(SupportedPlanes()))
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.uri.String(); got != tc.want {
				t.Fatalf("String() = %q, want %q", got, tc.want)
			}
			if got := FormatCanonical(tc.uri.Tenant, tc.uri.Plane, tc.uri.ID); got != tc.want {
				t.Fatalf("FormatCanonical() = %q, want %q", got, tc.want)
			}
			parsed, err := Parse(tc.want)
			if err != nil {
				t.Fatalf("Parse(%q) unexpected error: %v", tc.want, err)
			}
			if parsed != tc.uri {
				t.Fatalf("Parse(%q) = %+v, want %+v", tc.want, parsed, tc.uri)
			}
		})
	}
}

func TestRoundTripSubresourcesAndVersions(t *testing.T) {
	cases := []URI{
		ForModel("acme", "gpt-4o").WithVersion("2026-01-01"),
		ForTool("acme", "github").WithSubresource("issues"),
		ForTool("acme", "github").WithSubresource("issues/create").WithVersion("v1.2.3+build1"),
		ForAgent("__platform__", "bot-1").WithSubresource("identities/gha").WithVersion("sha256:abc123"),
		ForWorkspace("org.prod", "repo-1").WithSubresource("src/main.go"),
	}

	for _, tc := range cases {
		formatted, err := tc.Canonical()
		if err != nil {
			t.Fatalf("Canonical(%+v) failed: %v", tc, err)
		}
		if formatted != tc.String() {
			t.Fatalf("Canonical() = %q != String() = %q", formatted, tc.String())
		}
		parsed, err := Parse(formatted)
		if err != nil {
			t.Fatalf("Parse(%q) failed: %v", formatted, err)
		}
		if parsed != tc {
			t.Fatalf("round-trip mismatch: got %+v, want %+v", parsed, tc)
		}
	}
}

func TestParseAndValidateRejectInvalidInputs(t *testing.T) {
	tooLongID := strings.Repeat("a", MaxURILength)
	maxValidID := strings.Repeat("a", MaxURILength-len("aiplex://t/model/"))

	if _, err := Parse("aiplex://t/model/" + maxValidID); err != nil {
		t.Fatalf("exact MaxURILength URI should be valid, got: %v", err)
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"wrong scheme", "https://acme/model/gpt-4"},
		{"uppercase scheme", "AIPLEX://acme/model/gpt-4"},
		{"missing scheme", "acme/model/gpt-4"},
		{"missing plane and id", "aiplex://acme"},
		{"missing id", "aiplex://acme/model"},
		{"empty tenant", "aiplex:///model/gpt-4"},
		{"empty plane", "aiplex://acme//gpt-4"},
		{"empty id", "aiplex://acme/model/"},
		{"trailing slash", "aiplex://acme/model/gpt-4/"},
		{"empty subresource segment", "aiplex://acme/tool/gh//issues"},
		{"trailing slash in subresource", "aiplex://acme/tool/gh/issues/"},
		{"unsupported plane", "aiplex://acme/unknown/id"},
		{"underscore plane", "aiplex://acme/access_point/eng"},
		{"dot segment", "aiplex://acme/model/."},
		{"dotdot id", "aiplex://acme/model/.."},
		{"dotdot tenant", "aiplex://../model/gpt-4"},
		{"dotdot subresource", "aiplex://acme/workspace/ws1/a/../b"},
		{"embedded dotdot", "aiplex://acme/model/foo..bar"},
		{"dotdot version", "aiplex://acme/model/gpt-4@v1..v2"},
		{"empty version", "aiplex://acme/model/gpt-4@"},
		{"multiple at", "aiplex://acme/model/gpt-4@v1@v2"},
		{"at in tenant", "aiplex://acme@v1/model/gpt-4"},
		{"at before slash", "aiplex://acme/model/gpt-4@v1/sub"},
		{"empty subresource before at", "aiplex://acme/model/gpt-4/@v1"},
		{"space in id", "aiplex://acme/model/gpt 4"},
		{"leading space", " aiplex://acme/model/gpt-4"},
		{"trailing newline", "aiplex://acme/model/gpt-4\n"},
		{"tab", "aiplex://acme/model/gpt\t4"},
		{"nul byte", "aiplex://acme/model/gpt\x004"},
		{"non-ascii", "aiplex://acme/model/café"},
		{"query string", "aiplex://acme/model/gpt-4?x=1"},
		{"fragment", "aiplex://acme/model/gpt-4#sec"},
		{"percent encoding", "aiplex://acme/model/%2e%2e"},
		{"backslash", `aiplex://acme/model/a\b`},
		{"wildcard", "aiplex://acme/model/*"},
		{"colon in tenant", "aiplex://acme:123/model/gpt-4"},
		{"exceeds max length", "aiplex://acme/model/" + tooLongID},
	}

	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			u, err := Parse(tc.raw)
			if err == nil {
				t.Fatalf("Parse(%q) succeeded with %+v, want error", tc.raw, u)
			}
			if !errors.Is(err, ErrInvalidURI) {
				t.Fatalf("Parse(%q) error = %v, want ErrInvalidURI", tc.raw, err)
			}
		})
	}

	badStructs := []URI{
		{Tenant: "", Plane: PlaneModel, ID: "gpt-4"},
		{Tenant: "acme", Plane: "bad-plane", ID: "gpt-4"},
		{Tenant: "acme", Plane: PlaneModel, ID: "gpt-4", Subresource: "/leading"},
		{Tenant: "acme", Plane: PlaneModel, ID: "gpt-4", Subresource: "trailing/"},
		{Tenant: "acme", Plane: PlaneModel, ID: "gpt-4", Subresource: "a//b"},
		{Tenant: "acme", Plane: PlaneModel, ID: "gpt-4", Subresource: "a@b"},
		{Tenant: "acme", Plane: PlaneModel, ID: "gpt-4", Version: "v1/2"},
		{Tenant: "acme", Plane: PlaneModel, ID: "gpt-4", Version: "v1@2"},
		{Tenant: "acme", Plane: PlaneModel, ID: tooLongID},
	}
	for i, u := range badStructs {
		if err := u.Validate(); !errors.Is(err, ErrInvalidURI) {
			t.Fatalf("badStructs[%d] Validate() = %v, want ErrInvalidURI", i, err)
		}
		if s := u.String(); s != "" {
			t.Fatalf("badStructs[%d] String() = %q, want empty", i, s)
		}
	}

	if got := FormatCanonical("acme", "bad", "id"); got != "" {
		t.Fatalf("FormatCanonical invalid plane = %q, want empty", got)
	}
	if got := FormatCanonical("../evil", PlaneModel, "id"); got != "" {
		t.Fatalf("FormatCanonical traversal = %q, want empty", got)
	}
}
