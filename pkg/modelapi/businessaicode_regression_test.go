package modelapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
)

type strictTokenBAICLease struct {
	testBAICLease
}

func (*strictTokenBAICLease) MeteringProfile() string { return "gemini-agentic-text" }

type memTestCache struct {
	mu sync.Mutex
	m  map[string]*CachedResponse
}

func (c *memTestCache) Lookup(_ context.Context, _ HookExchange, body []byte) (*CachedResponse, CacheStore) {
	key := string(body)
	c.mu.Lock()
	hit := c.m[key]
	c.mu.Unlock()
	if hit != nil {
		return hit, nil
	}
	return nil, func(status int, header http.Header, data []byte) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.m == nil {
			c.m = map[string]*CachedResponse{}
		}
		c.m[key] = &CachedResponse{Status: status, Header: header.Clone(), Body: append([]byte(nil), data...)}
	}
}

type geminiRedactingHooks struct {
	resolved hooks.Resolved
}

func newGeminiRedactingHooks() *geminiRedactingHooks {
	p := hooks.Policy{
		ID:        "baic-pii",
		Scope:     hooks.Scope{Kind: hooks.ScopeTenant},
		Streaming: hooks.StreamingBuffer,
		Hooks: []hooks.Hook{{
			ID:     "mask-keys",
			Type:   hooks.TypeRedact,
			Phases: []string{hooks.PhaseRequest, hooks.PhaseResponse},
			Redact: &hooks.RedactConfig{
				Rules: []hooks.RedactRule{{ID: "key", Pattern: `sk-[A-Za-z0-9]{8,}`, Action: hooks.ActionMask}},
			},
		}},
	}
	return &geminiRedactingHooks{resolved: hooks.Resolve([]hooks.Policy{p}, hooks.Target{Plane: hooks.PlaneModels})}
}

func (h *geminiRedactingHooks) Request(ctx context.Context, _ HookExchange, body []byte) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, true, nil
	}
	content, err := hooks.ExtractRequest(hooks.FormatGemini, body)
	out := hooks.Run(ctx, hooks.Runtime{}, h.resolved, hooks.Meta{Plane: hooks.PlaneModels}, hooks.PhaseRequest, content, err)
	if out.Refused() {
		return nil, false, &HookRefusal{Status: out.Status, Code: out.Code, Message: out.Message}
	}
	if out.Action == hooks.Transform {
		return out.Body, true, nil
	}
	return body, true, nil
}

func (h *geminiRedactingHooks) Response(ctx context.Context, _ HookExchange, mediaType string, body []byte) ([]byte, error) {
	content, err := hooks.ExtractResponse(hooks.FormatGemini, mediaType, body)
	out := hooks.Run(ctx, hooks.Runtime{}, h.resolved, hooks.Meta{Plane: hooks.PlaneModels}, hooks.PhaseResponse, content, err)
	if out.Refused() {
		return nil, &HookRefusal{Status: out.Status, Code: out.Code, Message: out.Message}
	}
	if out.Action == hooks.Transform {
		return out.Body, nil
	}
	return body, nil
}

func newInterrogateBAICGateway(t *testing.T, upstream *httptest.Server, billingProject string, cache ResponseCache, leaseFn func() execution.Lease) *Gateway {
	t.Helper()
	ops, err := SelectOperations(
		BusinessAICodeGenerateOperation,
		BusinessAICodeStreamGenerateOperation,
		BusinessAICodeFetchLicensesOperation,
		BusinessAICodeSelfAssignLicenseOperation,
	)
	if err != nil {
		t.Fatalf("SelectOperations: %v", err)
	}
	s := Surface{
		ID:         "baic-interrogate",
		Protocol:   ProtocolBusinessAICode,
		Origin:     upstream.URL,
		APIVersion: "v1beta",
		Project:    "corp-proj",
		Location:   "global",
		Models:     []string{"gemini-2.5-pro", "claude-opus-4-5"},
		Operations: ops,
		BusinessAICode: &BusinessAICodeConfig{
			UserTier:        "gcp-ge-standard-tier",
			ClientUserAgent: "antigravity/cli/1.2.15 (aidev_client; auth_method=gcp)",
		},
	}
	upHeaders := http.Header{}
	if billingProject != "" {
		upHeaders.Set("X-Goog-User-Project", billingProject)
	}
	var execPrep ExecutionPreparer
	if leaseFn != nil {
		execPrep = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
			return leaseFn(), nil
		})
	}
	gw, err := NewGateway(s, Options{
		UpstreamHeaders:   upHeaders,
		HTTPClient:        upstream.Client(),
		AllowHTTPForTests: true,
		Cache:             cache,
		TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "gcp-wif-token", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "p1", ResourceID: "baic-interrogate"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		Execution: execPrep,
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	return gw
}

func TestBusinessAICodeSurfaceOriginModelsAndCloneRegression(t *testing.T) {
	ops, err := SelectOperations(
		BusinessAICodeGenerateOperation,
		BusinessAICodeFetchLicensesOperation,
		BusinessAICodeSendGlobalTelemetryOperation,
	)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		location string
		origin   string
	}{
		{"trailing_fqdn_dot_on_us", "us", "https://businessaicode.googleapis.com."},
		{"trailing_fqdn_dot_on_global", "global", "https://businessaicode.googleapis.com."},
		{"plain_http_non_loopback", "global", "http://businessaicode.googleapis.com"},
		{"origin_with_path", "global", "https://businessaicode-psc.p.googleapis.com/v1"},
		{"origin_with_userinfo", "global", "https://user@businessaicode.googleapis.com"},
		{"trailing_colon_on_global", "global", "https://businessaicode.googleapis.com:"},
	}
	for _, tc := range cases {
		s := Surface{
			ID:             "baic-bad",
			Protocol:       ProtocolBusinessAICode,
			Origin:         tc.origin,
			APIVersion:     "v1beta",
			Project:        "ge-prod",
			Location:       tc.location,
			Models:         []string{"gemini-3.8-flash-low"},
			Operations:     ops,
			BusinessAICode: &BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
		}
		if err := s.Validate(); err == nil {
			t.Errorf("%s: observed Validate() = nil for Location=%q Origin=%q; expected fail-closed validation error", tc.name, tc.location, tc.origin)
		}
	}

	genOnlyOps, _ := SelectOperations(BusinessAICodeGenerateOperation)
	trailingHyphen := Surface{
		ID:             "baic-hyphen",
		Protocol:       ProtocolBusinessAICode,
		Origin:         "https://businessaicode.us-.rep.googleapis.com",
		APIVersion:     "v1beta",
		Project:        "ge-prod",
		Location:       "us-",
		Models:         []string{"gemini-3.8-flash-low"},
		Operations:     genOnlyOps,
		BusinessAICode: &BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
	}
	if err := trailingHyphen.Validate(); err == nil {
		t.Errorf("trailing_hyphen_location: observed Validate() = nil for Location=\"us-\"; expected error")
	}

	// sendGlobalTelemetry and fetchLicenses must fail closed on non-global location even with loopback HTTP or regional HTTPS origin.
	globalTelOnly, _ := SelectOperations(BusinessAICodeGenerateOperation, BusinessAICodeSendGlobalTelemetryOperation)
	for _, orig := range []string{"https://businessaicode.us.rep.googleapis.com", "http://127.0.0.1:8080"} {
		regionalGlobalTel := Surface{
			ID:             "baic-us-globtel",
			Protocol:       ProtocolBusinessAICode,
			Origin:         orig,
			APIVersion:     "v1beta",
			Project:        "ge-prod",
			Location:       "us",
			Models:         []string{"gemini-3.8-flash-low"},
			Operations:     globalTelOnly,
			BusinessAICode: &BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
		}
		if err := regionalGlobalTel.Validate(); err == nil {
			t.Errorf("regional_sendGlobalTelemetry (%s): observed Validate() = nil on Location=\"us\"", orig)
		}
	}

	// Model validation: reject whitespace, control/NUL chars, and duplicates.
	for _, badModels := range [][]string{
		{" gemini-2.5-pro "},
		{"gemini-2.5-pro\x00"},
		{"gemini 2.5"},
		{"gemini-2.5-pro", "gemini-2.5-pro"},
	} {
		s := Surface{
			ID:             "baic-models",
			Protocol:       ProtocolBusinessAICode,
			Origin:         "https://businessaicode.googleapis.com",
			APIVersion:     "v1beta",
			Project:        "corp-proj",
			Location:       "global",
			Models:         badModels,
			Operations:     genOnlyOps,
			BusinessAICode: &BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
		}
		if err := s.Validate(); err == nil {
			t.Errorf("models=%q: expected validation error", badModels)
		}
	}

	// Shallow slice alias when len == 0 && cap > 0 in cloneBusinessAICode & CanonicalSurface.
	backing := []string{"gcp-ge-standard-tier"}
	emptyCapSlice := backing[:0]
	s2 := Surface{
		ID:         "baic-cap",
		Protocol:   ProtocolBusinessAICode,
		Origin:     "https://businessaicode.googleapis.com",
		APIVersion: "v1beta",
		Project:    "corp-proj",
		Location:   "global",
		Models:     []string{"gemini-2.5-pro"},
		Operations: genOnlyOps,
		BusinessAICode: &BusinessAICodeConfig{
			UserTier:         "gcp-ge-standard-tier",
			AllowedUserTiers: emptyCapSlice,
		},
	}
	reg, err := NewRegistry(s2)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	got, _ := reg.Get("baic-cap")
	canon := CanonicalSurface(s2)
	backing[0] = "mutated-tier"
	if got.BusinessAICode.AllowedUserTiers != nil || cap(got.BusinessAICode.AllowedUserTiers) != 0 {
		t.Fatalf("expected nil AllowedUserTiers in registry clone, got %#v (cap=%d)", got.BusinessAICode.AllowedUserTiers, cap(got.BusinessAICode.AllowedUserTiers))
	}
	if canon.BusinessAICode.AllowedUserTiers != nil || !reflect.DeepEqual(canon, got) {
		t.Fatalf("CanonicalSurface mismatch: %#v vs %#v", canon, got)
	}

	// IsBusinessAICodeControlOperation contract.
	for _, op := range BusinessAICodeOperations() {
		wantControl := op.ID != BusinessAICodeGenerateOperation && op.ID != BusinessAICodeStreamGenerateOperation
		if gotControl := IsBusinessAICodeControlOperation(op); gotControl != wantControl {
			t.Errorf("IsBusinessAICodeControlOperation(%s) = %v, want %v", op.ID, gotControl, wantControl)
		}
	}
}

func TestBusinessAICodeAllowedUserTiersNullContentsAndSelfAssignLicense(t *testing.T) {
	ops, _ := SelectOperations(BusinessAICodeGenerateOperation, BusinessAICodeSelfAssignLicenseOperation)
	allowlistOnly := Surface{
		ID:             "baic-allowlist",
		Protocol:       ProtocolBusinessAICode,
		Origin:         "https://businessaicode.googleapis.com",
		APIVersion:     "v1beta",
		Project:        "ge-prod",
		Location:       "global",
		Models:         []string{"gemini-3.8-flash-low"},
		Operations:     ops,
		BusinessAICode: &BusinessAICodeConfig{AllowedUserTiers: []string{"gcp-ge-standard-tier", "gcp-ge-plus-tier"}},
	}
	out, err := TranslateGenAIToBusinessAICode(allowlistOnly, "gemini-3.8-flash-low", []byte(`{"entitlement":{"userTier":"gcp-ge-standard-tier"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	if err != nil || !strings.Contains(string(out), `"gcp-ge-standard-tier"`) {
		t.Fatalf("AllowedUserTiers caller tier failed: err=%v out=%s", err, string(out))
	}
	if _, err := TranslateGenAIToBusinessAICode(allowlistOnly, "gemini-3.8-flash-low", []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)); err == nil {
		t.Fatal("expected unpinned surface without caller entitlement.userTier to fail closed")
	}

	pinned := allowlistOnly
	pinned.BusinessAICode = &BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", AllowedUserTiers: []string{"gcp-ge-plus-tier"}}
	for _, badContents := range []string{`{"contents":null}`, `{"contents":{}}`, `{"contents":"hi"}`, `{}`} {
		if _, err := TranslateGenAIToBusinessAICode(pinned, "gemini-3.8-flash-low", []byte(badContents)); err == nil {
			t.Fatalf("TranslateGenAI accepted %s", badContents)
		}
		gw := Gateway{surface: pinned}
		md := Metadata{}
		raw := `{"aicode":{"experience":"gemini-3.8-flash-low"},"entitlement":{"userTier":"gcp-ge-plus-tier"}`
		if badContents != `{}` {
			raw += "," + strings.TrimPrefix(strings.TrimSuffix(badContents, "}"), "{")
		}
		raw += `}`
		if _, err := gw.validateBusinessAICodeBody(ops[0], &md, []byte(raw)); err == nil {
			t.Fatalf("validateBusinessAICodeBody accepted %s", raw)
		}
	}

	// selfAssignLicense body and tier enforcement.
	selfAssignOp := ops[1]
	gwPinned := Gateway{surface: pinned}
	gwAllowlist := Gateway{surface: allowlistOnly}
	md := Metadata{}
	stamped, err := gwPinned.validateBusinessAICodeBody(selfAssignOp, &md, nil)
	if err != nil || string(stamped) != `{"userTier":"gcp-ge-plus-tier"}` {
		t.Fatalf("pinned empty selfAssignLicense: err=%v out=%s", err, stamped)
	}
	if _, err := gwAllowlist.validateBusinessAICodeBody(selfAssignOp, &md, nil); err == nil {
		t.Fatal("expected empty selfAssignLicense on unpinned AllowedUserTiers surface to fail closed")
	}
	stampedAllow, err := gwAllowlist.validateBusinessAICodeBody(selfAssignOp, &md, []byte(`{"entitlement":{"userTier":"gcp-ge-standard-tier"}}`))
	if err != nil || string(stampedAllow) != `{"userTier":"gcp-ge-standard-tier"}` {
		t.Fatalf("allowlist selfAssignLicense: err=%v out=%s", err, stampedAllow)
	}
	for _, badSelfAssign := range []struct {
		body       string
		wantStatus int
	}{
		{`{"userTier":"gcp-ge-ultra-unapproved"}`, http.StatusForbidden},
		{`{"entitlement":{"userTier":"gcp-ge-ultra-unapproved"}}`, http.StatusForbidden},
		{`{"userTier":"gcp-ge-plus-tier","project":"victim"}`, http.StatusBadRequest},
		{`{"userTier":"gcp-ge-plus-tier","extra":1}`, http.StatusBadRequest},
		{`{"userTier":"gcp-ge-plus-tier","entitlement":{"userTier":"gcp-ge-standard-tier"}}`, http.StatusBadRequest},
	} {
		_, err := gwPinned.validateBusinessAICodeBody(selfAssignOp, &md, []byte(badSelfAssign.body))
		if err == nil {
			t.Fatalf("selfAssignLicense accepted %s", badSelfAssign.body)
		}
		rec := httptest.NewRecorder()
		writeProviderRequestError(rec, err)
		if rec.Code != badSelfAssign.wantStatus {
			t.Fatalf("selfAssignLicense %s: got HTTP %d, want %d", badSelfAssign.body, rec.Code, badSelfAssign.wantStatus)
		}
	}
}

func TestBusinessAICodeQueryAllowlistHeadersAndDataURIs(t *testing.T) {
	var mu sync.Mutex
	var seenHeaders []http.Header
	var seenQueries []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenHeaders = append(seenHeaders, r.Header.Clone())
		seenQueries = append(seenQueries, r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}}`)
	}))
	defer upstream.Close()

	cache := &memTestCache{}
	var admitCalls atomic.Int32
	ops, _ := SelectOperations(
		BusinessAICodeGenerateOperation,
		BusinessAICodeStreamGenerateOperation,
		BusinessAICodeFetchLicensesOperation,
	)
	s := Surface{
		ID:           "baic-sec",
		Protocol:     ProtocolBusinessAICode,
		Origin:       upstream.URL,
		APIVersion:   "v1beta",
		Project:      "corp-proj",
		Location:     "global",
		DataPrefixes: []string{"gs://allowed-bucket/team"},
		Models:       []string{"gemini-2.5-pro", "claude-opus-4-5"},
		Operations:   ops,
		BusinessAICode: &BusinessAICodeConfig{
			UserTier:                   "gcp-ge-standard-tier",
			ClientUserAgent:            "corp-aidev/3.0 (aidev_client; auth_method=gcp)",
			UserAgentPolicy:            UserAgentPolicyRequireSubstring,
			RequiredUserAgentSubstring: "auth_method=gcp",
		},
	}
	upHeaders := http.Header{}
	upHeaders.Set("X-Goog-User-Project", "operator-project")
	gw, err := NewGateway(s, Options{
		UpstreamHeaders:   upHeaders,
		HTTPClient:        upstream.Client(),
		AllowHTTPForTests: true,
		Cache:             cache,
		Admit: func(context.Context, contracts.RequestContext, Operation, Metadata) error {
			admitCalls.Add(1)
			return nil
		},
		TokenSource: TokenSourceFunc(func(context.Context) (string, error) { return "gcp-wif-token", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "p1", ResourceID: "baic-sec"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	body := `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`

	// 1. Query smuggling on fetchLicenses, generateContent, and streamGenerateContent is rejected 400 BEFORE Admit.
	for _, badTarget := range []string{
		"/v1beta:fetchLicenses?project=other-gcp-proj&$userProject=victim-billing&Key=AIzaLeaked&fields=licenses.tier",
		"/v1beta/projects/corp-proj/locations/global:generateContent?$userProject=victim-project&userProject=victim-project&fields=candidates&$alt=proto&OAuth_Token=secret-tok",
		"/v1beta/projects/corp-proj/locations/global:generateContent?alt=sse",
		"/v1beta/projects/corp-proj/locations/global:streamGenerateContent?alt=proto",
		"/v1beta/projects/corp-proj/locations/global:streamGenerateContent?alt=sse&alt=json",
		"/v1beta/projects/corp-proj/locations/global:streamGenerateContent?alt=sse&fields=candidates",
		"/v1beta/projects/corp-proj/locations/global:streamGenerateContent?alt=sse;userProject=victim",
	} {
		beforeAdmit := admitCalls.Load()
		method := http.MethodPost
		var reqBody io.Reader = strings.NewReader(body)
		if strings.Contains(badTarget, "fetchLicenses") {
			method = http.MethodGet
			reqBody = nil
		}
		req := httptest.NewRequest(method, badTarget, reqBody)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || admitCalls.Load() != beforeAdmit {
			t.Fatalf("%s: got HTTP %d (admit delta=%d), want 400 before admission", badTarget, rec.Code, admitCalls.Load()-beforeAdmit)
		}
	}

	// 2. Multi-value / invalid User-Agent and X-Aicode-* headers fail 400 BEFORE Admit.
	badHeaderCases := []http.Header{
		{"User-Agent": {"antigravity/1.2.15 (aidev_client; auth_method=gcp)", "smuggled-second-ua/9.9"}},
		{"User-Agent": {"bad\x00ua"}},
		{"X-Aicode-Trajectory-Id": {"traj-1", "traj-2"}},
		{"X-Aicode-Trajectory-Id": {"", "traj-2"}},
		{"X-Aicode-Request-Id": {strings.Repeat("a", 257)}},
	}
	for _, h := range badHeaderCases {
		beforeAdmit := admitCalls.Load()
		req := httptest.NewRequest(http.MethodPost, "/v1beta/projects/corp-proj/locations/global:generateContent", strings.NewReader(body))
		req.Header = h.Clone()
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || admitCalls.Load() != beforeAdmit {
			t.Fatalf("headers=%v: got HTTP %d (admit delta=%d), want 400 before admission", h, rec.Code, admitCalls.Load()-beforeAdmit)
		}
	}

	// 3. Valid request with SDK User-Agent lacking auth_method=gcp replaces User-Agent, strips caller X-Goog-User-Project, and populates cache.
	reqValid := httptest.NewRequest(http.MethodPost, "/v1beta/projects/corp-proj/locations/global:generateContent", strings.NewReader(body))
	reqValid.Header.Set("Content-Type", "application/json")
	reqValid.Header.Set("User-Agent", "google-genai-sdk/1.0.0")
	reqValid.Header.Set("X-Goog-User-Project", "victim-project")
	recValid := httptest.NewRecorder()
	gw.ServeHTTP(recValid, reqValid)
	if recValid.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d %s", recValid.Code, recValid.Body.String())
	}

	// 4. Subsequent request hitting the cached body with invalid X-Aicode-Trajectory-Id or bad query STILL fails 400 before cache hit!
	reqCacheBadHdr := httptest.NewRequest(http.MethodPost, "/v1beta/projects/corp-proj/locations/global:generateContent", strings.NewReader(body))
	reqCacheBadHdr.Header.Set("Content-Type", "application/json")
	reqCacheBadHdr.Header["X-Aicode-Trajectory-Id"] = []string{"traj-1", "bad space!"}
	recCacheBadHdr := httptest.NewRecorder()
	gw.ServeHTTP(recCacheBadHdr, reqCacheBadHdr)
	if recCacheBadHdr.Code != http.StatusBadRequest {
		t.Fatalf("invalid header bypassed validation on cached body: got %d", recCacheBadHdr.Code)
	}

	// 5. ?alt=json and ?alt=sse are allowed on streamGenerateContent.
	for _, okAlt := range []string{"alt=sse", "alt=json"} {
		reqStream := httptest.NewRequest(http.MethodPost, "/v1beta/projects/corp-proj/locations/global:streamGenerateContent?"+okAlt, strings.NewReader(body))
		reqStream.Header.Set("Content-Type", "application/json")
		recStream := httptest.NewRecorder()
		gw.ServeHTTP(recStream, reqStream)
		if recStream.Code != http.StatusOK {
			t.Fatalf("streamGenerateContent?%s failed: %d %s", okAlt, recStream.Code, recStream.Body.String())
		}
	}

	// 6. Case-insensitive GS:// DataURI enforcement.
	upperUnauthGS := `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"role":"user","parts":[{"fileData":{"fileUri":"GS://unauthorized-bucket/secret.pdf"}}]}]}`
	recGS := httptest.NewRecorder()
	gw.ServeHTTP(recGS, httptest.NewRequest(http.MethodPost, "/v1beta/projects/corp-proj/locations/global:generateContent", strings.NewReader(upperUnauthGS)))
	if recGS.Code != http.StatusForbidden {
		t.Fatalf("uppercase GS:// outside DataPrefixes: got %d, want 403", recGS.Code)
	}
	upperAuthGS := `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"role":"user","parts":[{"fileData":{"fileUri":"GS://allowed-bucket/team/doc.pdf"}}]}]}`
	recAuthGS := httptest.NewRecorder()
	gw.ServeHTTP(recAuthGS, httptest.NewRequest(http.MethodPost, "/v1beta/projects/corp-proj/locations/global:generateContent", strings.NewReader(upperAuthGS)))
	if recAuthGS.Code != http.StatusOK {
		t.Fatalf("uppercase GS:// inside DataPrefixes: got %d, want 200 (%s)", recAuthGS.Code, recAuthGS.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenHeaders) == 0 {
		t.Fatal("expected upstream calls")
	}
	if got := seenHeaders[0].Values("User-Agent"); len(got) != 1 || !strings.Contains(got[0], "auth_method=gcp") {
		t.Fatalf("expected replaced User-Agent with auth_method=gcp, got %v", got)
	}
	if got := seenHeaders[0].Values("X-Goog-User-Project"); len(got) != 1 || got[0] != "operator-project" {
		t.Fatalf("expected pinned X-Goog-User-Project=[operator-project], got %v", got)
	}
	if seenQueries[0] != "" {
		t.Fatalf("expected empty upstream query on generateContent, got %q", seenQueries[0])
	}
}

func TestBusinessAICodeMeteringGroundingProto3ZeroArrayAndSSEErrors(t *testing.T) {
	var mode string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "zero_candidates":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"MAX_TOKENS","content":{"role":"model","parts":[{"thought":true,"text":"thinking..."}]}}],"usageMetadata":{"promptTokenCount":20,"thoughtsTokenCount":10,"totalTokenCount":30}}}`)
		case "array_trailing_usage":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}},{"response":{"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}}]`)
		case "sse_trailing_error":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+`{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"partial"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}}`+"\n\n")
			_, _ = io.WriteString(w, "data: "+`{"error":{"code":500,"message":"Internal stream failure","status":"INTERNAL"}}`+"\n\n")
		case "sse_normal":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+`{"response":{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"chunk1"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}}`+"\n\n")
			_, _ = io.WriteString(w, "data: "+`{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"chunk2"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12},"modelVersion":"gemini-3.8-flash-low-001"}}`+"\n\n")
		case "grounding_queries":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"grounded"}]},"groundingMetadata":{"webSearchQueries":["enterprise query"]}}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":5,"totalTokenCount":25}}}`)
		}
	}))
	defer up.Close()

	ops, _ := SelectOperations(BusinessAICodeGenerateOperation, BusinessAICodeStreamGenerateOperation)
	s := Surface{
		ID:             "baic-meter",
		Protocol:       ProtocolBusinessAICode,
		Origin:         up.URL,
		APIVersion:     "v1beta",
		Project:        "ge-prod",
		Location:       "global",
		Models:         []string{"gemini-3.8-flash-low"},
		Operations:     ops,
		BusinessAICode: &BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
	}

	// Direct billedToolCalls with toolUsePromptTokenCount omitted must fail strict token settlement.
	gwDirect := &Gateway{surface: s}
	billedOnly := []byte(`{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"grounded"}]}}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":5,"totalTokenCount":25,"billedToolCalls":[{"tool":"GOOGLE_SEARCH","searchQueryCount":2}]}}}`)
	runDirect := &executionRun{lease: &strictTokenBAICLease{}, ctx: context.Background()}
	if settled, err := gwDirect.observeControlledJSON(Owner{}, ops[0], billedOnly, runDirect); err == nil || settled {
		t.Fatalf("normalizeGeminiFinal billedToolCalls: got settled=%v err=%v, want fail-closed error", settled, err)
	}

	var lastStrictLease *strictTokenBAICLease
	gwStrict, err := NewGateway(s, Options{
		HTTPClient:        up.Client(),
		AllowHTTPForTests: true,
		TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "tok", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "baic-meter"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		Execution: ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
			lastStrictLease = &strictTokenBAICLease{}
			return lastStrictLease, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}

	validBody := `{"aicode":{"experience":"gemini-3.8-flash-low"},"entitlement":{"userTier":"gcp-ge-plus-tier"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`

	// 1. Proto3 omitted candidatesTokenCount=0 settles cleanly with output_tokens=0, thought_tokens=10, and unfabricated ModelVersion="".
	mode = "zero_candidates"
	rec := httptest.NewRecorder()
	gwStrict.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(validBody)))
	if rec.Code != http.StatusOK || !lastStrictLease.result.Terminal {
		t.Fatalf("proto3 zero candidates: HTTP %d (%s), result=%+v", rec.Code, rec.Body.String(), lastStrictLease.result)
	}
	obsZero := lastStrictLease.observations[len(lastStrictLease.observations)-1]
	if obsZero.Counters["output_tokens"] != 0 || obsZero.Counters["thought_tokens"] != 10 || obsZero.Counters["uncached_input_tokens"] != 20 || obsZero.ModelVersion != "" {
		t.Fatalf("unexpected zero-candidate settlement: %+v", obsZero)
	}

	// 2. JSON-array stream with trailing usage-only element settles 200 OK.
	mode = "array_trailing_usage"
	recArr := httptest.NewRecorder()
	gwStrict.ServeHTTP(recArr, httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:streamGenerateContent", strings.NewReader(validBody)))
	if recArr.Code != http.StatusOK || !lastStrictLease.result.Terminal {
		t.Fatalf("array trailing usage: HTTP %d (%s), result=%+v", recArr.Code, recArr.Body.String(), lastStrictLease.result)
	}

	// 3. Controlled SSE stream with trailing {"error":{...}} frame fails closed (Terminal=false, Err!=nil).
	mode = "sse_trailing_error"
	recSSE := httptest.NewRecorder()
	gwStrict.ServeHTTP(recSSE, httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:streamGenerateContent?alt=sse", strings.NewReader(validBody)))
	if lastStrictLease.result.Terminal || lastStrictLease.result.Err == nil {
		t.Fatalf("controlled SSE trailing error settled as Terminal: %+v", lastStrictLease.result)
	}

	// 4. Uncontrolled gateway (copySSE + observeJSON): intermediate chunks have Terminal=false, trailing error prevents Terminal=true, and grounding + proto3 defaults work.
	var mu sync.Mutex
	var legacyObs []UsageObservation
	gwUncontrolled, err := NewGateway(s, Options{
		HTTPClient:        up.Client(),
		AllowHTTPForTests: true,
		TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "tok", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "baic-meter"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		Observe: func(_ context.Context, _ Owner, o UsageObservation) {
			mu.Lock()
			legacyObs = append(legacyObs, o)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	mode = "sse_normal"
	legacyObs = nil
	recUnctrlOK := httptest.NewRecorder()
	gwUncontrolled.ServeHTTP(recUnctrlOK, httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:streamGenerateContent?alt=sse", strings.NewReader(validBody)))
	if len(legacyObs) != 2 || legacyObs[0].Terminal || !legacyObs[1].Terminal || legacyObs[1].ModelVersion != "gemini-3.8-flash-low-001" || legacyObs[1].Counters["cached_tokens"] != 0 {
		t.Fatalf("unexpected uncontrolled normal SSE observations: %+v", legacyObs)
	}

	mode = "sse_trailing_error"
	legacyObs = nil
	recUnctrlErr := httptest.NewRecorder()
	gwUncontrolled.ServeHTTP(recUnctrlErr, httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:streamGenerateContent?alt=sse", strings.NewReader(validBody)))
	for _, o := range legacyObs {
		if o.Terminal {
			t.Fatalf("uncontrolled SSE with trailing error marked observation Terminal=true: %+v", o)
		}
	}

	mode = "grounding_queries"
	legacyObs = nil
	recGround := httptest.NewRecorder()
	gwUncontrolled.ServeHTTP(recGround, httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(validBody)))
	if len(legacyObs) != 1 || legacyObs[0].Counters["server_tool_google_search_requests"] != 1 || legacyObs[0].Counters["server_tool_calls"] != 1 {
		t.Fatalf("wrapped BAIC grounding queries lost: %+v", legacyObs)
	}
}

func TestBusinessAICodeUnwrapAndContentHooksAcrossAllPaths(t *testing.T) {
	// Unit checks on UnwrapBusinessAICodeJSON.
	wrapped := []byte(`{"response":{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hi"}]}}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":1,"totalTokenCount":6}},"traceId":"tr-10","modelVersion":"gemini-2.5-pro","responseId":"resp-10"}`)
	unwrapped := UnwrapBusinessAICodeJSON(wrapped)
	var doc map[string]any
	if err := json.Unmarshal(unwrapped, &doc); err != nil {
		t.Fatalf("unmarshal unwrapped: %v", err)
	}
	if doc["response"] != nil || doc["candidates"] == nil || doc["traceId"] != "tr-10" || doc["modelVersion"] != "gemini-2.5-pro" || doc["responseId"] != "resp-10" {
		t.Fatalf("unexpected unwrapped object: %s", unwrapped)
	}
	// Inner fields win over outer fields.
	override := []byte(`{"response":{"candidates":[],"modelVersion":"inner-v"},"modelVersion":"outer-v"}`)
	var ovDoc map[string]any
	_ = json.Unmarshal(UnwrapBusinessAICodeJSON(override), &ovDoc)
	if ovDoc["modelVersion"] != "inner-v" {
		t.Fatalf("outer modelVersion overwrote inner: %v", ovDoc)
	}
	// Array unwrapping.
	arrWrapped := []byte(`[` + string(wrapped) + `]`)
	var arrDoc []map[string]any
	if err := json.Unmarshal(UnwrapBusinessAICodeJSON(arrWrapped), &arrDoc); err != nil || len(arrDoc) != 1 || arrDoc[0]["candidates"] == nil {
		t.Fatalf("unexpected unwrapped array: %s", UnwrapBusinessAICodeJSON(arrWrapped))
	}

	// End-to-end Gateway paths with ContentHooks + Cache + WithUnwrapBusinessAICodeResponse.
	const leak = "sk-LEAKABLE12345678"
	var mode string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "unary_secret":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"secret `+leak+` end"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4,"totalTokenCount":14}},"traceId":"tr-u"}`)
		case "sse_secret":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"response\":{\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"key sk-LEAK\"}]}}]},\"traceId\":\"tr-s\"}\n\n")
			_, _ = io.WriteString(w, "data: {\"response\":{\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ABLE12345678 ok\"}]}}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":4,\"totalTokenCount\":14}},\"traceId\":\"tr-s\"}\n\n")
		case "unary_uninspectable":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"response":{"candidates":[],"sneaky":"`+leak+`"}}`)
		}
	}))
	defer up.Close()

	ops, _ := SelectOperations(BusinessAICodeGenerateOperation, BusinessAICodeStreamGenerateOperation)
	s := Surface{
		ID:             "baic-hooks",
		Protocol:       ProtocolBusinessAICode,
		Origin:         up.URL,
		APIVersion:     "v1beta",
		Project:        "ge-prod",
		Location:       "global",
		Models:         []string{"gemini-2.5-pro"},
		Operations:     ops,
		BusinessAICode: &BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
	}

	cache := &memTestCache{}
	gwHooked, err := NewGateway(s, Options{
		HTTPClient:        up.Client(),
		AllowHTTPForTests: true,
		Cache:             cache,
		Hooks:             newGeminiRedactingHooks(),
		TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "tok", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "baic-hooks"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		Execution: ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
			return &strictTokenBAICLease{}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}

	reqBody := `{"aicode":{"experience":"gemini-2.5-pro"},"entitlement":{"userTier":"gcp-ge-plus-tier"},"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`

	// 1. Native WireBusinessAICode unary call: secret masked inside {"response": {...}} AND raw response cached.
	mode = "unary_secret"
	reqNative := httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(reqBody))
	recNative := httptest.NewRecorder()
	gwHooked.ServeHTTP(recNative, reqNative)
	if recNative.Code != http.StatusOK || strings.Contains(recNative.Body.String(), leak) || !strings.Contains(recNative.Body.String(), `"response":{`) {
		t.Fatalf("native hooked unary failed: %d %s", recNative.Code, recNative.Body.String())
	}

	// 2. WireGenAI cache hit on the same cached entry: secret masked AND unwrapped into top-level {"candidates": [...]}!
	reqGenAICache := httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(reqBody))
	reqGenAICache = reqGenAICache.WithContext(WithUnwrapBusinessAICodeResponse(reqGenAICache.Context()))
	recGenAICache := httptest.NewRecorder()
	gwHooked.ServeHTTP(recGenAICache, reqGenAICache)
	if recGenAICache.Code != http.StatusOK || strings.Contains(recGenAICache.Body.String(), leak) || strings.Contains(recGenAICache.Body.String(), `"response":{`) || !strings.Contains(recGenAICache.Body.String(), `"candidates":[`) {
		t.Fatalf("GenAI hooked cache hit failed: %d %s", recGenAICache.Code, recGenAICache.Body.String())
	}

	// 3. WireGenAI hooked SSE stream: split secret redacted AND each SSE data frame unwrapped!
	mode = "sse_secret"
	reqGenAISSE := httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:streamGenerateContent?alt=sse", strings.NewReader(reqBody))
	reqGenAISSE = reqGenAISSE.WithContext(WithUnwrapBusinessAICodeResponse(reqGenAISSE.Context()))
	recGenAISSE := httptest.NewRecorder()
	gwHooked.ServeHTTP(recGenAISSE, reqGenAISSE)
	if recGenAISSE.Code != http.StatusOK || strings.Contains(recGenAISSE.Body.String(), "sk-LEAK") || strings.Contains(recGenAISSE.Body.String(), "ABLE1234") || strings.Contains(recGenAISSE.Body.String(), `"response":{`) || !strings.Contains(recGenAISSE.Body.String(), `"candidates":[`) {
		t.Fatalf("GenAI hooked SSE failed: %d %s", recGenAISSE.Code, recGenAISSE.Body.String())
	}

	// 4. Uninspectable wrapped response with unknown inner key fails closed (403) without leaking secret.
	mode = "unary_uninspectable"
	reqUninsp := httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(`{"aicode":{"experience":"gemini-2.5-pro"},"entitlement":{"userTier":"gcp-ge-plus-tier"},"contents":[{"role":"user","parts":[{"text":"other"}]}]}`))
	recUninsp := httptest.NewRecorder()
	gwHooked.ServeHTTP(recUninsp, reqUninsp)
	if recUninsp.Code < 400 || strings.Contains(recUninsp.Body.String(), leak) {
		t.Fatalf("uninspectable wrapped response leaked: %d %s", recUninsp.Code, recUninsp.Body.String())
	}

	// 5. Unhooked Gateway (both controlled and uncontrolled) unwraps unary and SSE when WithUnwrapBusinessAICodeResponse is set.
	for _, withLease := range []bool{true, false} {
		var execOpt ExecutionPreparer
		if withLease {
			execOpt = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
				return &strictTokenBAICLease{}, nil
			})
		}
		gwPlain, err := NewGateway(s, Options{
			HTTPClient:        up.Client(),
			AllowHTTPForTests: true,
			TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "tok", nil }),
			Context: func(*http.Request) (contracts.RequestContext, error) {
				return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "baic-hooks"}, nil
			},
			Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
			Execution: execOpt,
		})
		if err != nil {
			t.Fatal(err)
		}
		mode = "unary_secret"
		ru := httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(reqBody))
		ru = ru.WithContext(WithUnwrapBusinessAICodeResponse(ru.Context()))
		wu := httptest.NewRecorder()
		gwPlain.ServeHTTP(wu, ru)
		if wu.Code != http.StatusOK || strings.Contains(wu.Body.String(), `"response":{`) || !strings.Contains(wu.Body.String(), `"candidates":[`) {
			t.Fatalf("withLease=%v unary unwrap failed: %d %s", withLease, wu.Code, wu.Body.String())
		}

		mode = "sse_secret"
		rs := httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:streamGenerateContent?alt=sse", strings.NewReader(reqBody))
		rs = rs.WithContext(WithUnwrapBusinessAICodeResponse(rs.Context()))
		ws := httptest.NewRecorder()
		gwPlain.ServeHTTP(ws, rs)
		if ws.Code != http.StatusOK || strings.Contains(ws.Body.String(), `"response":{`) || !strings.Contains(ws.Body.String(), `"candidates":[`) {
			t.Fatalf("withLease=%v SSE unwrap failed: %d %s", withLease, ws.Code, ws.Body.String())
		}
	}
}

func TestBusinessAICodeJSONSmugglingAttacksRejected(t *testing.T) {
	ops, err := SelectOperations(BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	s := Surface{
		ID:             "baic-safe",
		Protocol:       ProtocolBusinessAICode,
		Origin:         "https://businessaicode.googleapis.com",
		APIVersion:     "v1beta",
		Project:        "ge-prod",
		Location:       "global",
		Models:         []string{"gemini-3.8-flash-low"},
		Operations:     ops,
		BusinessAICode: &BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
	}
	gw := &Gateway{surface: s}

	attacks := []struct {
		name string
		body string
	}{
		{"duplicate_top_level_aicode", `{"aicode":{"experience":"gemini-3.8-flash-low"},"aicode":{"experience":"claude-opus-5-5"},"contents":[{"parts":[{"text":"hi"}]}]}`},
		{"duplicate_unicode_escaped_aicode", `{"aicode":{"experience":"gemini-3.8-flash-low"},"a\u0069code":{"experience":"claude-opus-5-5"},"contents":[{"parts":[{"text":"hi"}]}]}`},
		{"duplicate_nested_experience", `{"aicode":{"experience":"gemini-3.8-flash-low","experience":"claude-opus-5-5"},"contents":[{"parts":[{"text":"hi"}]}]}`},
		{"duplicate_nested_userTier", `{"aicode":{"experience":"gemini-3.8-flash-low"},"entitlement":{"userTier":"gcp-ge-standard-tier","userTier":"gcp-ge-plus-tier"},"contents":[{"parts":[{"text":"hi"}]}]}`},
		{"extra_nested_field_in_aicode", `{"aicode":{"experience":"gemini-3.8-flash-low","project":"victim"},"contents":[{"parts":[{"text":"hi"}]}]}`},
		{"extra_nested_field_in_entitlement", `{"aicode":{"experience":"gemini-3.8-flash-low"},"entitlement":{"userTier":"gcp-ge-standard-tier","billing":"victim"},"contents":[{"parts":[{"text":"hi"}]}]}`},
		{"case_colliding_AICode", `{"AICode":{"experience":"claude-opus-5-5"},"aicode":{"experience":"gemini-3.8-flash-low"},"contents":[{"parts":[{"text":"hi"}]}]}`},
		{"top_level_project_field", `{"aicode":{"experience":"gemini-3.8-flash-low"},"project":"victim","contents":[{"parts":[{"text":"hi"}]}]}`},
		{"trailing_json_object", `{"aicode":{"experience":"gemini-3.8-flash-low"},"contents":[{"parts":[{"text":"hi"}]}]}{"aicode":{"experience":"claude-opus-5-5"}}`},
	}

	for _, tc := range attacks {
		md := Metadata{}
		if _, err := gw.validateBusinessAICodeBody(ops[0], &md, []byte(tc.body)); err == nil {
			t.Fatalf("validateBusinessAICodeBody unexpectedly accepted %s", tc.name)
		}
		out, err := TranslateGenAIToBusinessAICode(s, "gemini-3.8-flash-low", []byte(tc.body))
		if tc.name == "top_level_project_field" {
			if err == nil && (strings.Contains(string(out), "project") || strings.Contains(string(out), "victim")) {
				t.Fatalf("TranslateGenAIToBusinessAICode retained top-level project: %s", string(out))
			}
			continue
		}
		if err == nil {
			t.Fatalf("TranslateGenAIToBusinessAICode unexpectedly accepted %s", tc.name)
		}
	}
}

func TestBusinessAICodeUserAgentPoliciesAndSurfaceLimits(t *testing.T) {
	ops, err := SelectOperations(BusinessAICodeGenerateOperation, BusinessAICodeStreamGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	base := Surface{
		ID:             "baic-ua",
		Protocol:       ProtocolBusinessAICode,
		Origin:         "https://businessaicode-psc.p.googleapis.com:8443",
		APIVersion:     "v1",
		Project:        "ge-prod",
		Location:       "us-central1",
		Models:         []string{"gemini-2.5-pro"},
		Operations:     ops,
		BusinessAICode: &BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("PSC v1 regional surface validate: %v", err)
	}

	// Reject unknown UserAgentPolicy or missing ClientUserAgent / RequiredUserAgentSubstring.
	for _, badCfg := range []*BusinessAICodeConfig{
		{UserTier: "gcp-ge-plus-tier", UserAgentPolicy: "bogus"},
		{UserTier: "gcp-ge-plus-tier", UserAgentPolicy: UserAgentPolicyOverride},
		{UserTier: "gcp-ge-plus-tier", UserAgentPolicy: UserAgentPolicyRequireSubstring, ClientUserAgent: "corp/1.0"},
		{UserTier: "gcp-ge-plus-tier", ClientUserAgent: "corp/1.0", RequiredUserAgentSubstring: "bad\x00sub"},
	} {
		s := cloneSurface(base)
		s.BusinessAICode = badCfg
		if err := s.Validate(); err == nil {
			t.Fatalf("expected invalid BusinessAICodeConfig %+v to fail validation", badCfg)
		}
	}

	// Verify runtime User-Agent policy matrix.
	for _, tc := range []struct {
		name   string
		cfg    BusinessAICodeConfig
		inUA   string
		wantUA string
	}{
		{
			name:   "empty_client_ua_preserves_caller",
			cfg:    BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
			inUA:   "caller-sdk/1.0",
			wantUA: "caller-sdk/1.0",
		},
		{
			name:   "empty_client_ua_omits_when_absent",
			cfg:    BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
			inUA:   "",
			wantUA: "",
		},
		{
			name:   "default_policy_fills_empty_and_preserves_present",
			cfg:    BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", ClientUserAgent: "pinned-default/1.0", UserAgentPolicy: UserAgentPolicyDefault},
			inUA:   "caller-sdk/1.0",
			wantUA: "caller-sdk/1.0",
		},
		{
			name:   "default_policy_fills_when_empty",
			cfg:    BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", ClientUserAgent: "pinned-default/1.0"},
			inUA:   "",
			wantUA: "pinned-default/1.0",
		},
		{
			name:   "override_policy_replaces_caller",
			cfg:    BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", ClientUserAgent: "pinned-override/2.0", UserAgentPolicy: UserAgentPolicyOverride},
			inUA:   "caller-sdk/1.0",
			wantUA: "pinned-override/2.0",
		},
		{
			name:   "passthrough_policy_ignores_configured_ua",
			cfg:    BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", ClientUserAgent: "pinned-ignored/2.0", UserAgentPolicy: UserAgentPolicyPassthrough},
			inUA:   "caller-sdk/1.0",
			wantUA: "caller-sdk/1.0",
		},
		{
			name:   "require_substring_preserves_matching_caller",
			cfg:    BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", ClientUserAgent: "pinned-sub/1.0 (req=ok)", UserAgentPolicy: UserAgentPolicyRequireSubstring, RequiredUserAgentSubstring: "req=ok"},
			inUA:   "custom/9.9 (req=ok)",
			wantUA: "custom/9.9 (req=ok)",
		},
	} {
		s := cloneSurface(base)
		s.BusinessAICode = &tc.cfg
		in := http.Header{}
		if tc.inUA != "" {
			in.Set("User-Agent", tc.inUA)
		}
		out := forwardRequestHeaders(in)
		if err := applyBusinessAICodeHeaders(s, out, in); err != nil {
			t.Fatalf("%s: applyBusinessAICodeHeaders error: %v", tc.name, err)
		}
		if got := out.Get("User-Agent"); got != tc.wantUA {
			t.Fatalf("%s: got User-Agent=%q, want %q", tc.name, got, tc.wantUA)
		}
	}

	// Verify Surface.Limits cloning, validation, MaxBodyBytes, and MaxSSEFrameBytes enforcement.
	var sseFrame string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sseFrame)
	}))
	defer up.Close()

	limSurface := cloneSurface(base)
	limSurface.Origin = up.URL
	limSurface.Limits = &SurfaceLimits{
		MaxBodyBytes:     256,
		MaxSSEFrameBytes: 180,
		MaxStreamSeconds: 60,
	}
	cloned := CanonicalSurface(limSurface)
	limSurface.Limits.MaxBodyBytes = 999999
	if cloned.Limits == nil || cloned.Limits.MaxBodyBytes != 256 || cloned.Limits.MaxSSEFrameBytes != 180 || cloned.Limits.MaxStreamSeconds != 60 {
		t.Fatalf("Surface.Limits was not deep-cloned: %+v", cloned.Limits)
	}

	var lastLease *strictTokenBAICLease
	gwLim, err := NewGateway(cloned, Options{
		HTTPClient:        up.Client(),
		AllowHTTPForTests: true,
		TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "tok", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "baic-ua"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		Execution: ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
			lastLease = &strictTokenBAICLease{}
			return lastLease, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewGateway with Limits: %v", err)
	}

	// Oversized request body (> 256 bytes) is rejected 400 before dispatch.
	bigBody := `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"role":"user","parts":[{"text":"` + strings.Repeat("x", 300) + `"}]}]}`
	recBig := httptest.NewRecorder()
	gwLim.ServeHTTP(recBig, httptest.NewRequest(http.MethodPost, "/v1/projects/ge-prod/locations/us-central1:generateContent", strings.NewReader(bigBody)))
	if recBig.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for body > SurfaceLimits.MaxBodyBytes, got %d", recBig.Code)
	}

	// Oversized SSE frame (> 180 bytes) fails controlled SSE observation bound.
	sseFrame = "data: {\"response\":{\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"" + strings.Repeat("z", 200) + "\"}]}}],\"usageMetadata\":{\"promptTokenCount\":1,\"candidatesTokenCount\":1,\"totalTokenCount\":2}}}\n\n"
	smallBody := `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hi"}]}]}`
	recSSE := httptest.NewRecorder()
	gwLim.ServeHTTP(recSSE, httptest.NewRequest(http.MethodPost, "/v1/projects/ge-prod/locations/us-central1:streamGenerateContent?alt=sse", strings.NewReader(smallBody)))
	if lastLease == nil || lastLease.result.Terminal || lastLease.result.Err == nil || !strings.Contains(lastLease.result.Err.Error(), "SSE observation bound exceeded") {
		t.Fatalf("expected SSE observation bound exceeded, got %+v", lastLease)
	}
}
