package aiplex

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSharingAndTrustSDKMethods(t *testing.T) {
	var seenMethod, seenPath, seenQuery, seenIfMatch string
	var seenBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethod = r.Method
		seenPath = r.URL.Path
		seenQuery = r.URL.RawQuery
		seenIfMatch = r.Header.Get("If-Match")
		seenBody = nil
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &seenBody)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/usage/records":
			_, _ = w.Write([]byte(`{"records":[]}`))
		case r.URL.Path == "/ap/ide-team/skills" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"access_point_id":"ide-team","servers":[],"shared_skills":[{"id":"code-review","name":"code-review","latest_version":"1.0.0","latest_digest":"sha256:abc","trust":{"tier":"trusted","total_managed_uses":25}}]}`))
		case r.URL.Path == "/ap/ide-team/skills/code-review/bundle":
			_, _ = w.Write([]byte(`{"id":"code-review","name":"code-review","version":"1.0.0","digest":"sha256:abc","request_id":"req-1","trust":{"tier":"trusted"},"files":[{"path":"SKILL.md","content":"---"}]}`))
		case r.URL.Path == "/api/v1/skills/code-review/shares":
			_, _ = w.Write([]byte(`{"id":"code-review","name":"code-review","revision":3,"visibility":"group","trust":{"tier":"trusted"}}`))
		case r.URL.Path == "/api/v1/skills/code-review/trust":
			_, _ = w.Write([]byte(`{"tier":"verified","attested":true,"total_managed_uses":30}`))
		case r.URL.Path == "/ap/ide-team/agents/reviewer/invoke":
			if seenBody["operation"] == "stream-op" {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: ok\n\n"))
				return
			}
			_, _ = w.Write([]byte(`{"agent_id":"reviewer","version":"1.0.0","digest":"sha256:def","request_id":"req-2","output":"LGTM","trust":{"tier":"emerging"}}`))
		case r.URL.Path == "/api/v1/a2a/connections/bedrock/shares":
			_, _ = w.Write([]byte(`{"connection_id":"bedrock","tenant_id":"t","visibility":"shared","revision":2,"trust":{"tier":"unverified"}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, WithToken("tok-1"))
	ctx := context.Background()

	// 1. UsageFilter query encoding for skillsplex/resource_digest/parent_request_id.
	if _, err := c.QueryUsageRecords(ctx, UsageRecordsQuery{
		UsageFilter: UsageFilter{
			Plane:           "skillsplex",
			SkillName:       "code-review",
			ResourceID:      "code-review",
			Operation:       "skills/bundle",
			ResourceDigest:  "sha256:abc",
			ParentRequestID: "req-parent",
		},
	}); err != nil {
		t.Fatalf("QueryUsageRecords: %v", err)
	}
	for _, want := range []string{"plane=skillsplex", "skill=code-review", "resource_id=code-review", "operation=skills%2Fbundle", "resource_digest=sha256%3Aabc", "parent_request_id=req-parent"} {
		if !strings.Contains(seenQuery, want) {
			t.Errorf("query %q missing %q", seenQuery, want)
		}
	}

	// 2. Access-point skill discovery & bundle pull.
	skills, err := c.ListSharedSkills(ctx, ListSharedSkillsOptions{AccessPoint: "ide-team", MinTrustTier: "emerging", Tags: map[string]string{"lang": "go"}})
	if err != nil || len(skills) != 1 || skills[0].ID != "code-review" || skills[0].Trust.Tier != "trusted" {
		t.Fatalf("ListSharedSkills: %v %+v", err, skills)
	}
	if seenPath != "/ap/ide-team/skills" || !strings.Contains(seenQuery, "min_trust_tier=emerging") || !strings.Contains(seenQuery, "tag.lang=go") {
		t.Fatalf("unexpected skill list path/query: %s?%s", seenPath, seenQuery)
	}

	bundle, err := c.GetSharedSkillBundle(ctx, "code-review", GetSkillBundleOptions{AccessPoint: "ide-team", Version: "1.0.0", Digest: "sha256:abc"})
	if err != nil || bundle.Digest != "sha256:abc" || len(bundle.Files) != 1 {
		t.Fatalf("GetSharedSkillBundle: %v %+v", err, bundle)
	}
	if seenPath != "/ap/ide-team/skills/code-review/bundle" || !strings.Contains(seenQuery, "version=1.0.0") || !strings.Contains(seenQuery, "digest=sha256%3Aabc") {
		t.Fatalf("unexpected bundle path/query: %s?%s", seenPath, seenQuery)
	}

	// 3. Shares CAS header + trust target query.
	updated, err := c.UpdateSharedSkillShares(ctx, "code-review", UpdateSharesInput{
		ExpectedRevision: 2,
		Visibility:       "group",
		Grants:           []ResourceGrant{{SubjectKind: "group", Subject: "eng", Verbs: []ResourceVerb{"read", "use"}}},
	})
	if err != nil || updated.Revision != 3 || seenMethod != http.MethodPut || seenIfMatch != "2" {
		t.Fatalf("UpdateSharedSkillShares: err=%v rev=%v ifMatch=%q", err, updated, seenIfMatch)
	}

	ts, err := c.GetSharedSkillTrust(ctx, "code-review", TrustTargetQuery{Version: "1.0.0"})
	if err != nil || !ts.Attested || seenQuery != "version=1.0.0" {
		t.Fatalf("GetSharedSkillTrust: %v %+v (%s)", err, ts, seenQuery)
	}

	// 4. SharedAgent invocation & streaming InvokeAccessPointAgent & connection shares.
	inv, err := c.InvokeSharedAgent(ctx, "reviewer", SharedAgentInvokeInput{AccessPoint: "ide-team", Input: "check diff", Version: "1.0.0"})
	if err != nil || inv.Output != "LGTM" || seenQuery != "version=1.0.0" {
		t.Fatalf("InvokeSharedAgent: %v %+v (%s)", err, inv, seenQuery)
	}

	streamResp, err := c.InvokeAccessPointAgent(ctx, "ide-team", "reviewer", InvokeAgentRequest{Operation: "stream-op", Payload: json.RawMessage(`{"x":1}`)})
	if err != nil {
		t.Fatalf("InvokeAccessPointAgent: %v", err)
	}
	raw, _ := io.ReadAll(streamResp.Body)
	_ = streamResp.Body.Close()
	if string(raw) != "data: ok\n\n" {
		t.Fatalf("stream body = %q", string(raw))
	}

	connShares, err := c.UpdateAgentConnectionShares(ctx, "bedrock", UpdateSharesInput{Visibility: "shared"})
	if err != nil || connShares.ConnectionID != "bedrock" {
		t.Fatalf("UpdateAgentConnectionShares: %v %+v", err, connShares)
	}

	// 5. Path-traversal IDs rejected locally before network call.
	if _, err := c.GetSharedSkillBundle(ctx, "../escape", GetSkillBundleOptions{}); err == nil {
		t.Fatal("expected InputError on traversal skill ID")
	}
}
