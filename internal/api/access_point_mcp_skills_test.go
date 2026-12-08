package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func createTestSharedSkill(t *testing.T, f *apFixture, ownerSubject, id, name, desc string, vis sharing.Visibility, grants []sharing.Grant, files []skillsplex.SkillFile) (*skillsplex.Skill, *skillsplex.SkillVersion) {
	t.Helper()
	svc := f.h.skillsPlexService()
	if svc == nil {
		t.Fatal("skillsPlexService is nil")
	}
	ownerPrincipal := auth.CanonicalPrincipalID(apIssuer, "people", ownerSubject)
	caller := sharing.Caller{
		TenantID:    "tenant",
		PrincipalID: ownerPrincipal,
		CallerKind:  CallerUser,
	}
	sk, ver, err := svc.Create(context.Background(), caller, skillsplex.CreateInput{
		ID:          id,
		Name:        id,
		Description: desc,
		Visibility:  vis,
		Grants:      grants,
		Version:     "v1",
		Files:       files,
	})
	if err != nil {
		t.Fatalf("create skill %q: %v", id, err)
	}
	return sk, ver
}

func sha256HexPrefixed(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func TestAccessPointMCPSkillsInitializeAdvertisement(t *testing.T) {
	f := newAPFixture(t)
	_ = attachLedger(t, f.h)

	// 1. Aggregate /ap/ide/mcp advertises tools, resources, and io.modelcontextprotocol/skills (SEP-2640).
	w := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("aggregate initialize status = %d: %s", w.Code, w.Body.String())
	}
	res, _ := decodeJSON(t, w)["result"].(map[string]any)
	caps, _ := res["capabilities"].(map[string]any)
	if _, ok := caps["resources"].(map[string]any); !ok {
		t.Fatalf("aggregate initialize missing resources capability: %+v", caps)
	}
	exts, _ := caps["extensions"].(map[string]any)
	skillsExt, _ := exts[sep2640ExtensionKey].(map[string]any)
	if skillsExt["directoryRead"] != true {
		t.Fatalf("aggregate initialize missing %s directoryRead capability: %+v", sep2640ExtensionKey, caps)
	}
	if _, ok := caps["tools"]; !ok {
		t.Fatalf("aggregate initialize missing tools capability: %+v", caps)
	}

	// 2. Per-connection /ap/ide/mcp/github must NOT advertise SEP-2640 skills or aggregate resources.
	wc := mcpPost(f, "/ap/ide/mcp/github", `{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if wc.Code != http.StatusOK {
		t.Fatalf("per-connection initialize status = %d: %s", wc.Code, wc.Body.String())
	}
	cRes, _ := decodeJSON(t, wc)["result"].(map[string]any)
	cCaps, _ := cRes["capabilities"].(map[string]any)
	if _, hasExt := cCaps["extensions"]; hasExt {
		t.Fatalf("per-connection initialize must not advertise extensions: %+v", cCaps)
	}
	if _, hasRes := cCaps["resources"]; hasRes {
		t.Fatalf("per-connection initialize must not advertise resources: %+v", cCaps)
	}

	// 3. When skillsplex module is disabled (mcplex enabled), SEP-2640 capabilities are omitted and skills/list is MODULE_DISABLED.
	f.h.EnabledModules = map[string]bool{"mcplex": true, "skillsplex": false}
	wOff := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":3,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	offRes, _ := decodeJSON(t, wOff)["result"].(map[string]any)
	offCaps, _ := offRes["capabilities"].(map[string]any)
	if _, hasExt := offCaps["extensions"]; hasExt {
		t.Fatalf("disabled skillsplex must not advertise SEP-2640 extensions: %+v", offCaps)
	}
	wDenied := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":4,"method":"skills/list"}`)
	if wDenied.Code != http.StatusNotFound || wDenied.Header().Get(errorcode.Header) != "MODULE_DISABLED" {
		t.Fatalf("expected 404 MODULE_DISABLED for skills/list when skillsplex disabled, got %d (%s): %s", wDenied.Code, wDenied.Header().Get(errorcode.Header), wDenied.Body.String())
	}

	// 4. When mcplex is disabled and skillsplex is enabled, aggregate MCP stays open ONLY for SEP-2640 methods.
	f.h.EnabledModules = map[string]bool{"mcplex": false, "skillsplex": true}
	wSkillsOnly := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":5,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if wSkillsOnly.Code != http.StatusOK {
		t.Fatalf("skills-only aggregate initialize failed: %d %s", wSkillsOnly.Code, wSkillsOnly.Body.String())
	}
	soRes, _ := decodeJSON(t, wSkillsOnly)["result"].(map[string]any)
	soCaps, _ := soRes["capabilities"].(map[string]any)
	if _, hasTools := soCaps["tools"]; hasTools {
		t.Fatalf("skills-only aggregate initialize must omit tools capability: %+v", soCaps)
	}
	if _, hasExt := soCaps["extensions"]; !hasExt {
		t.Fatalf("skills-only aggregate initialize missing extensions capability: %+v", soCaps)
	}
	wToolsOff := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":6,"method":"tools/list"}`)
	if wToolsOff.Code != http.StatusNotFound || wToolsOff.Header().Get(errorcode.Header) != "MODULE_DISABLED" {
		t.Fatalf("tools/list with mcplex disabled got %d (%s): %s", wToolsOff.Code, wToolsOff.Header().Get(errorcode.Header), wToolsOff.Body.String())
	}
}

func TestAccessPointMCPSkillsListPaginationAndFiltering(t *testing.T) {
	f := newAPFixture(t)
	f.access.Roles = nil
	_ = attachLedger(t, f.h)
	bobPrincipal := auth.CanonicalPrincipalID(apIssuer, "people", "bob")
	alicePrincipal := auth.CanonicalPrincipalID(apIssuer, "people", "alice")

	// Visible skill 1: raw-skill has NO frontmatter originally -> normalized SKILL.md frontmatter + matching sha256.
	createTestSharedSkill(t, f, "alice", "alpha-skill", "Alpha Skill", "Analyze code safely", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# Alpha Instructions\nUse careful checks.\n"},
		{Path: "refs/guide.md", Content: "## Guide\nAlways verify outputs.\n"},
		{Path: "scripts/run.sh", Content: "#!/bin/sh\necho ok\n"},
	})
	// Visible skill 2: already valid frontmatter -> kept verbatim!
	validMD := "---\nname: beta-skill\ndescription: Beta helper\nlicense: Apache-2.0\n---\n\n# Beta\n"
	createTestSharedSkill(t, f, "alice", "beta-skill", "Beta Skill", "Beta helper", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: validMD},
	})
	// Visible skill 3: shared to alice directly.
	createTestSharedSkill(t, f, "bob", "gamma-skill", "Gamma Skill", "Shared guide", sharing.VisibilityShared, []sharing.Grant{
		{SubjectKind: sharing.SubjectPrincipal, Subject: alicePrincipal, Verbs: []sharing.Verb{sharing.VerbRead, sharing.VerbUse}},
	}, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# Gamma\n"},
	})
	// Private skill owned by bob (hidden from alice).
	createTestSharedSkill(t, f, "bob", "bob-private", "Bob Private", "Secret", sharing.VisibilityPrivate, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# Secret\n"},
	})
	// Quarantined skill (hidden).
	qSk, _ := createTestSharedSkill(t, f, "alice", "quarantined-skill", "Quarantined", "Unsafe", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# Bad\n"},
	})
	ts := f.h.trustService()
	adminCaller := sharing.Caller{TenantID: "tenant", PrincipalID: bobPrincipal, CallerKind: CallerUser, IsAdmin: true}
	if _, err := ts.Quarantine(context.Background(), adminCaller, usageledger.PlaneSkills, qSk.ID, "", "supply chain incident"); err != nil {
		t.Fatalf("quarantine failed: %v", err)
	}
	// Access point rule hiding rule-hidden-skill + MinSkillTrustTier filtering emerging vs unverified when set.
	createTestSharedSkill(t, f, "alice", "rule-hidden-skill", "Hidden By AP Rule", "Blocked", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# Hidden\n"},
	})
	// AccessPolicy (PlaneSkill) hiding ap-policy-blocked skill.
	createTestSharedSkill(t, f, "alice", "ap-policy-blocked", "Policy Blocked", "Blocked by CEL", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# Denied\n"},
	})

	rec, err := f.store.Get(context.Background(), "tenant", AccessPointKind, "ide")
	if err != nil {
		t.Fatal(err)
	}
	ap := apSpec()
	ap.SkillRules = []toolpolicy.Rule{{ID: "hide-rule-skill", Effect: toolpolicy.Deny, When: `tool.name == "rule-hidden-skill"`}}
	rawAP, _ := json.Marshal(ap)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: AccessPointKind, ID: "ide", Spec: rawAP}, rec.Revision); err != nil {
		t.Fatal(err)
	}

	src := auth.MembershipSource(apIssuer, "people")
	putTenantAccessPolicy(t, f.store, "tenant", accesspolicy.Policy{
		ID:     "deny-blocked-skill",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneSkill},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{{
			ID:       "deny-ap-policy-blocked",
			Planes:   []string{accesspolicy.PlaneSkill},
			Effect:   accesspolicy.EffectDeny,
			Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: src, ID: "platform-eng"}}},
			Targets:  accesspolicy.TargetSpec{Skills: []string{"ap-policy-blocked"}},
		}},
	})

	// Paginate with limit=1 across all visible skills (should be alpha-skill, beta-skill, gamma-skill cleanly across 3 pages).
	var gotNames []string
	var alphaProj sep2640Skill
	var betaProj sep2640Skill
	cursor := ""
	for page := 0; page < 5; page++ {
		params := `"limit":1`
		if cursor != "" {
			params += `,"cursor":"` + cursor + `"`
		}
		w := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":10,"method":"skills/list","params":{`+params+`}}`)
		if w.Code != http.StatusOK {
			t.Fatalf("page %d status=%d body=%s", page, w.Code, w.Body.String())
		}
		var rpcResp struct {
			Result *sep2640ListResult `json:"result"`
			Error  any                `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &rpcResp); err != nil || rpcResp.Error != nil || rpcResp.Result == nil {
			t.Fatalf("page %d decode failed: %v err=%v body=%s", page, err, rpcResp.Error, w.Body.String())
		}
		res := rpcResp.Result
		if res.ResultType != "complete" || res.TTLMS != 300000 || res.CacheScope != "private" {
			t.Fatalf("page %d cache fields wrong: %+v", page, res)
		}
		if len(res.Skills) != 1 {
			t.Fatalf("page %d expected 1 skill, got %d (%+v)", page, len(res.Skills), res.Skills)
		}
		sk := res.Skills[0]
		gotNames = append(gotNames, sk.Name)
		if sk.Name == "alpha-skill" {
			alphaProj = sk
		}
		if sk.Name == "beta-skill" {
			betaProj = sk
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	if !slices.Equal(gotNames, []string{"alpha-skill", "beta-skill", "gamma-skill"}) {
		t.Fatalf("unexpected skill list %v, want [alpha-skill beta-skill gamma-skill]", gotNames)
	}
	if len(alphaProj.Manifest.Files) != 3 {
		t.Fatalf("alpha manifest truncated across pages: %+v", alphaProj.Manifest.Files)
	}

	// Read alpha-skill/SKILL.md and verify normalized YAML frontmatter and byte-exact SHA256/size match.
	wRead := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":11,"method":"resources/read","params":{"uri":"skill://alpha-skill/SKILL.md"}}`)
	if wRead.Code != http.StatusOK {
		t.Fatalf("alpha SKILL.md read failed: %d %s", wRead.Code, wRead.Body.String())
	}
	var readResp struct {
		Result struct {
			Contents []sep2640ResourceContent `json:"contents"`
		} `json:"result"`
	}
	if err := json.Unmarshal(wRead.Body.Bytes(), &readResp); err != nil || len(readResp.Result.Contents) != 1 {
		t.Fatalf("alpha read decode failed: %v %s", err, wRead.Body.String())
	}
	content := readResp.Result.Contents[0]
	if !strings.HasPrefix(content.Text, "---\nname: alpha-skill\ndescription: ") {
		t.Fatalf("normalized SKILL.md missing YAML frontmatter: %q", content.Text)
	}
	if alphaProj.Manifest.Files[0].Path != "SKILL.md" ||
		alphaProj.Manifest.Files[0].SHA256 != sha256HexPrefixed(content.Text) ||
		alphaProj.Manifest.Files[0].Size != int64(len(content.Text)) ||
		alphaProj.Manifest.Files[0].MIMEType != "text/markdown" {
		t.Fatalf("alpha manifest SKILL.md hash/size/mime mismatch: manifest=%+v actualLen=%d", alphaProj.Manifest.Files[0], len(content.Text))
	}

	// Verify beta-skill (already valid frontmatter) preserved verbatim bytes and hash!
	if betaProj.Manifest.Files[0].SHA256 != sha256HexPrefixed(validMD) || betaProj.Manifest.Files[0].Size != int64(len(validMD)) {
		t.Fatalf("valid SKILL.md was unexpectedly rewritten: %+v", betaProj.Manifest.Files[0])
	}

	// Invalid cursor / limit / unknown params rejected with -32602.
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":12,"method":"skills/list","params":{"cursor":"not-base64"}}`,
		`{"jsonrpc":"2.0","id":13,"method":"skills/list","params":{"limit":0}}`,
		`{"jsonrpc":"2.0","id":14,"method":"skills/list","params":{"extra":1}}`,
	} {
		wb := mcpPost(f, "/ap/ide/mcp", body)
		errObj, _ := decodeJSON(t, wb)["error"].(map[string]any)
		if errObj == nil || errObj["code"] != float64(rpcInvalidParams) {
			t.Fatalf("expected -32602 for %s, got %s", body, wb.Body.String())
		}
	}
}

func TestAccessPointMCPSkillsGetUnlistedAndFailClosed(t *testing.T) {
	f := newAPFixture(t)
	f.access.Roles = nil
	_ = attachLedger(t, f.h)
	alicePrincipal := auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	bobPrincipal := auth.CanonicalPrincipalID(apIssuer, "people", "bob")

	// Shared skill explicitly granted to alice (even with shared visibility & custom tags).
	createTestSharedSkill(t, f, "bob", "unlisted-skill", "Unlisted Helper", "Granted directly to Alice", sharing.VisibilityShared, []sharing.Grant{
		{SubjectKind: sharing.SubjectPrincipal, Subject: alicePrincipal, Verbs: []sharing.Verb{sharing.VerbRead, sharing.VerbUse}},
	}, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "---\nname: unlisted-skill\ndescription: Directly shared\n---\nBody\n"},
	})
	// Private skill belonging to bob (alice has no grant).
	createTestSharedSkill(t, f, "bob", "bob-only", "Bob Only", "Private", sharing.VisibilityPrivate, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# Private\n"},
	})
	// Quarantined skill.
	createTestSharedSkill(t, f, "alice", "q-get-skill", "Q Get", "Quarantined", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# Q\n"},
	})
	ts := f.h.trustService()
	adminCaller := sharing.Caller{TenantID: "tenant", PrincipalID: bobPrincipal, CallerKind: CallerUser, IsAdmin: true}
	if _, err := ts.Quarantine(context.Background(), adminCaller, usageledger.PlaneSkills, "q-get-skill", "", "compromised"); err != nil {
		t.Fatal(err)
	}

	// Get by name works.
	wg := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":1,"method":"skills/get","params":{"name":"unlisted-skill"}}`)
	var got struct {
		Result *sep2640GetResult `json:"result"`
		Error  any               `json:"error"`
	}
	if err := json.Unmarshal(wg.Body.Bytes(), &got); err != nil || got.Error != nil || got.Result == nil || got.Result.Skill.Name != "unlisted-skill" || got.Result.TTLMS != 300000 || got.Result.CacheScope != "private" {
		t.Fatalf("skills/get by name failed: %s", wg.Body.String())
	}

	// Get by canonical skill:// URI also works.
	wgu := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":2,"method":"skills/get","params":{"uri":"skill://unlisted-skill"}}`)
	if wgu.Code != http.StatusOK || !strings.Contains(wgu.Body.String(), `"uri":"skill://unlisted-skill"`) {
		t.Fatalf("skills/get by URI failed: %s", wgu.Body.String())
	}

	// Forbidden private skill -> -32001.
	wf := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":3,"method":"skills/get","params":{"name":"bob-only"}}`)
	if errObj, _ := decodeJSON(t, wf)["error"].(map[string]any); errObj == nil || errObj["code"] != float64(toolexec.RPCForbidden) {
		t.Fatalf("expected -32001 on private skill, got %s", wf.Body.String())
	}

	// Quarantined skill -> -32001.
	wq := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":4,"method":"skills/get","params":{"name":"q-get-skill"}}`)
	if errObj, _ := decodeJSON(t, wq)["error"].(map[string]any); errObj == nil || errObj["code"] != float64(toolexec.RPCForbidden) {
		t.Fatalf("expected -32001 on quarantined skill, got %s", wq.Body.String())
	}

	// Missing skill -> -32602.
	wm := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":5,"method":"skills/get","params":{"name":"missing-skill"}}`)
	if errObj, _ := decodeJSON(t, wm)["error"].(map[string]any); errObj == nil || errObj["code"] != float64(rpcInvalidParams) {
		t.Fatalf("expected -32602 on missing skill, got %s", wm.Body.String())
	}
}

func TestAccessPointMCPSkillsResourceReadLedgerAndQuota(t *testing.T) {
	f := newAPFixture(t)
	records := attachLedger(t, f.h)
	_, ver := createTestSharedSkill(t, f, "alice", "ledger-skill", "Ledger Skill", "Read via MCP", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "---\nname: ledger-skill\ndescription: Read via MCP\n---\nHello world.\n"},
		{Path: "refs/guide.md", Content: "Guide text\n"},
	})

	// 1. Configure QuotaPlex with Limit=1 on PlaneSkills requests.
	policy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "skills-quota", Revision: 1,
		EffectiveAt: apQuotaNow.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Budgets: []quotaplex.BudgetRule{{
			ID:      "tenant-skills-requests",
			Scope:   quotaplex.Scope{Kind: "tenant"},
			Match:   quotaplex.Match{Plane: usageledger.PlaneSkills},
			MeterID: "requests",
			Limit:   1,
			Period:  quotaplex.Period{Kind: "fixed", Start: apQuotaNow.Add(-time.Hour), End: apQuotaNow.Add(time.Hour)},
		}},
	}
	quota, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants:  []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{{ID: "github-search", TenantID: "tenant", Plane: "mcplex", ResourceID: "github", OperationID: "tools/call:search", Profile: "request-count", FundingAccountID: "team", Provider: "mcp", Meters: map[string]string{"requests": "requests"}}},
	}, quotaplex.NewMemoryStore(), func() time.Time { return apQuotaNow }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = quota
	identity := apUser("alice", "platform-eng")
	identity.VerifiedEvidence = &models.IdentityEvidence{Issuer: apIssuer, PoolID: "people", Subject: "alice", IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(), LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{"platform-eng"}}
	f.as(identity, apAllScopes...)
	access := f.access
	f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) { return access, nil }

	// First resources/read succeeds, sets attempt header, and writes PlaneSkills SourceManaged ledger record.
	w1 := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"skill://ledger-skill/refs/guide.md"}}`)
	if w1.Code != http.StatusOK || w1.Header().Get("X-Aiplex-Attempt-ID") == "" {
		t.Fatalf("first resources/read failed: %d hdr=%v body=%s", w1.Code, w1.Header(), w1.Body.String())
	}
	var readOut struct {
		Result struct {
			Contents []sep2640ResourceContent `json:"contents"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &readOut); err != nil || len(readOut.Result.Contents) != 1 {
		t.Fatalf("decode first resources/read failed: %v %s", err, w1.Body.String())
	}
	c := readOut.Result.Contents[0]
	if c.Text != "Guide text\n" || c.MIMEType != "text/markdown" || c.Meta["sha256"] != sha256HexPrefixed("Guide text\n") || c.Meta["io.aiplex/digest"] != ver.Digest {
		t.Fatalf("unexpected resources/read content: %+v", c)
	}

	recs := records()
	foundManaged := false
	for _, r := range recs {
		if r.Plane == usageledger.PlaneSkills && r.Source == usageledger.SourceManaged && r.Operation == "skills/mcp_read" {
			foundManaged = true
			if r.ResourceID != "ledger-skill" || r.ResourceVersion != ver.Version || r.ResourceDigest != ver.Digest || r.AccessPointID != "ide" || r.CallerKind != CallerUser || r.Status != usageledger.StatusOK {
				t.Fatalf("managed skills/mcp_read record mismatch: %+v", r)
			}
		}
	}
	if !foundManaged {
		t.Fatalf("expected PlaneSkills SourceManaged skills/mcp_read record, got %+v", recs)
	}

	// Second resources/read exhausts tenant skills budget (limit=1) -> -32003 rpcQuotaExceeded!
	w2 := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"skill://ledger-skill/SKILL.md"}}`)
	errObj, _ := decodeJSON(t, w2)["error"].(map[string]any)
	if errObj == nil || errObj["code"] != float64(rpcQuotaExceeded) {
		t.Fatalf("expected -32003 quota exceeded on second read, got %s", w2.Body.String())
	}

	// QoS enabled with nil h.Quota fails closed BEFORE file lookup (even on missing file!).
	f.h.Quota = nil
	setQoS(f, &AccessPointQoS{Class: "interactive", Limits: &AccessPointLimit{Concurrency: 2}})
	wq := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"skill://ledger-skill/does-not-exist.md"}}`)
	if wq.Header().Get(errorcode.Header) != "QUOTA_UNAVAILABLE" {
		t.Fatalf("expected QUOTA_UNAVAILABLE before file lookup when QoS set & Quota nil, got %s: %s", wq.Header().Get(errorcode.Header), wq.Body.String())
	}
}

func TestAccessPointMCPSkillsDirectoryRead(t *testing.T) {
	f := newAPFixture(t)
	_ = attachLedger(t, f.h)
	createTestSharedSkill(t, f, "alice", "dir-skill", "Dir Skill", "Tree structure", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "---\nname: dir-skill\ndescription: Tree\n---\nRoot\n"},
		{Path: "empty.txt", Content: ""},
		{Path: "refs/guide.md", Content: "guide\n"},
		{Path: "refs/deep/nested.py", Content: "print('hi')\n"},
	})

	// Root directory: direct children only (SKILL.md, empty.txt with size=0, refs as inode/directory, NOT deep or nested.py).
	wRoot := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":1,"method":"resources/directory/read","params":{"uri":"skill://dir-skill"}}`)
	var rootRes struct {
		Result *sep2640DirectoryResult `json:"result"`
		Error  any                     `json:"error"`
	}
	if err := json.Unmarshal(wRoot.Body.Bytes(), &rootRes); err != nil || rootRes.Error != nil || rootRes.Result == nil {
		t.Fatalf("directory/read root failed: %v %s", err, wRoot.Body.String())
	}
	if rootRes.Result.MIMEType != "inode/directory" || len(rootRes.Result.Entries) != 3 {
		t.Fatalf("unexpected root entries: %+v", rootRes.Result)
	}
	byName := map[string]sep2640DirectoryEntry{}
	for _, e := range rootRes.Result.Entries {
		byName[e.Name] = e
	}
	if byName["refs"].MIMEType != "inode/directory" || byName["refs"].Size != nil || byName["refs"].SHA256 != "" {
		t.Fatalf("subdir entry must be inode/directory without size/sha256: %+v", byName["refs"])
	}
	if byName["empty.txt"].Size == nil || *byName["empty.txt"].Size != 0 {
		t.Fatalf("empty.txt must preserve size=0 pointer: %+v", byName["empty.txt"])
	}
	if _, leaked := byName["deep"]; leaked {
		t.Fatalf("grandchild leaked into root directory listing: %+v", byName)
	}

	// Subdir read: skill://dir-skill/refs
	wSub := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":2,"method":"resources/directory/read","params":{"uri":"skill://dir-skill/refs"}}`)
	var subRes struct {
		Result *sep2640DirectoryResult `json:"result"`
	}
	if err := json.Unmarshal(wSub.Body.Bytes(), &subRes); err != nil || len(subRes.Result.Entries) != 2 {
		t.Fatalf("subdir read failed: %s", wSub.Body.String())
	}

	// Trailing slash and nonexistent directory -> -32602.
	for _, uri := range []string{"skill://dir-skill/", "skill://dir-skill/refs/", "skill://dir-skill/missing"} {
		wb := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":3,"method":"resources/directory/read","params":{"uri":"`+uri+`"}}`)
		errObj, _ := decodeJSON(t, wb)["error"].(map[string]any)
		if errObj == nil || errObj["code"] != float64(rpcInvalidParams) {
			t.Fatalf("expected -32602 for %q, got %s", uri, wb.Body.String())
		}
	}
}

func TestAccessPointMCPPreservesAggregateResourcesListAndConnectionPrimitives(t *testing.T) {
	f := newAPFixture(t)
	_ = attachLedger(t, f.h)
	createTestSharedSkill(t, f, "alice", "any-skill", "Any", "Desc", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# Any\n"},
	})

	// Aggregate /ap/ide/mcp resources/list remains -32601 METHOD_NOT_FOUND.
	wList := mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":1,"method":"resources/list"}`)
	if wList.Code != http.StatusOK || wList.Header().Get(errorcode.Header) != "METHOD_NOT_FOUND" {
		t.Fatalf("aggregate resources/list got %d (%s): %s", wList.Code, wList.Header().Get(errorcode.Header), wList.Body.String())
	}
	if errObj, _ := decodeJSON(t, wList)["error"].(map[string]any); errObj == nil || errObj["code"] != float64(rpcMethodNotFound) {
		t.Fatalf("expected -32601 on aggregate resources/list, got %s", wList.Body.String())
	}

	// Per-connection /ap/ide/mcp/github rejects skills/list, skills/get, resources/directory/read with -32601.
	for _, m := range []string{"skills/list", "skills/get", "resources/directory/read"} {
		wc := mcpPost(f, "/ap/ide/mcp/github", `{"jsonrpc":"2.0","id":2,"method":"`+m+`"}`)
		if errObj, _ := decodeJSON(t, wc)["error"].(map[string]any); errObj == nil || errObj["code"] != float64(rpcMethodNotFound) {
			t.Fatalf("per-connection %s expected -32601, got %s", m, wc.Body.String())
		}
	}

	// Per-connection /ap/ide/mcp/github resources/read still routes to upstream connection.
	before := len(f.upstreamCalls())
	wConnRead := mcpPost(f, "/ap/ide/mcp/github", `{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"file:///README.md"}}`)
	if wConnRead.Code != http.StatusOK || len(f.upstreamCalls()) != before+1 {
		t.Fatalf("per-connection resources/read did not route upstream: %d calls=%d body=%s", wConnRead.Code, len(f.upstreamCalls()), wConnRead.Body.String())
	}
}
