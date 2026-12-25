package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

func makeUnsignedTestJWTWithExp(t *testing.T, exp time.Time) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payloadBytes, err := json.Marshal(map[string]any{
		"sub": "user-1",
		"exp": exp.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	sig := base64.RawURLEncoding.EncodeToString([]byte("sig"))
	return hdr + "." + payload + "." + sig
}

func countExpandedNodes(v any) int {
	switch x := v.(type) {
	case map[string]any:
		n := 1
		for _, child := range x {
			n += countExpandedNodes(child)
		}
		return n
	case []any:
		n := 1
		for _, child := range x {
			n += countExpandedNodes(child)
		}
		return n
	default:
		return 1
	}
}

// TestRepro_YAMLMerge_DuplicateMergeKeysAndInvalidMergeValuesSilentlyAccepted proves that
// yamlNodeToValue rejects duplicate `<<:` merge keys in the same YAML mapping and
// non-mapping `<<:` merge values.
func TestRepro_YAMLMerge_DuplicateMergeKeysAndInvalidMergeValuesSilentlyAccepted(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "duplicate <<: keys in same mapping",
			yaml: `x-a: &a
  identity_ref: wif-a
x-b: &b
  billing_project: proj-b
surface:
  id: dup-merge
  protocol: google-businessaicode
  origin: https://businessaicode.googleapis.com
  api_version: v1beta
  project: p
  location: global
  models: [gemini-2.5-pro]
  business_ai_code: {user_tier: gcp-ge-standard-tier}
<<: *a
<<: *b
`,
		},
		{
			name: "invalid scalar string <<: merge target",
			yaml: `surface:
  id: bad-merge-str
  protocol: google-businessaicode
  origin: https://businessaicode.googleapis.com
  api_version: v1beta
  project: p
  location: global
  models: [gemini-2.5-pro]
  business_ai_code: {user_tier: gcp-ge-standard-tier}
  <<: "not-a-map"
identity_ref: wif
`,
		},
		{
			name: "invalid sequence element in <<: merge target",
			yaml: `x-base: &base
  location: global
surface:
  id: bad-merge-seq
  protocol: google-businessaicode
  origin: https://businessaicode.googleapis.com
  api_version: v1beta
  project: p
  models: [gemini-2.5-pro]
  business_ai_code: {user_tier: gcp-ge-standard-tier}
  <<: [*base, 123]
identity_ref: wif
`,
		},
	}

	var failures []string
	for _, tc := range cases {
		spec, err := llmxReadSpec(strings.NewReader(tc.yaml))
		if err == nil {
			failures = append(failures, fmt.Sprintf("%s: expected error, got nil (decoded surface.id=%q identity_ref=%q billing_project=%q)",
				tc.name, spec.Surface.ID, spec.IdentityRef, spec.BillingProject))
		}
	}
	if len(failures) > 0 {
		t.Fatalf("yamlNodeToValue failed open on invalid/duplicate YAML merge keys:\n- %s", strings.Join(failures, "\n- "))
	}
}

// TestRepro_YAMLScalarKeyCollisions_OctalHexBoolNullAndMultiDocAccepted proves that:
//  1. yamlNodeToValue requires string (`!!str`) mapping keys, rejecting `0x1`+`1`,
//     `True`+`true`, and `~`+`null` non-string YAML keys.
//  2. llmxReadSpec enforces single-document YAML decoding, rejecting trailing `---` documents.
func TestRepro_YAMLScalarKeyCollisions_OctalHexBoolNullAndMultiDocAccepted(t *testing.T) {
	var failures []string

	scalarCollisionCases := []struct {
		name string
		yaml string
	}{
		{
			name: "hex int 0x1 and decimal int 1 key collision",
			yaml: `surface:
  id: int-collide
  protocol: openai-chat
  origin: https://api.openai.com
  models: [gpt-4o-mini]
  provider:
    id: openai
    0x1: alpha
    1: beta
auth:
  type: bearer
  secret_ref: key-ref
`,
		},
		{
			name: "boolean True and true key collision",
			yaml: `surface:
  id: bool-collide
  protocol: openai-chat
  origin: https://api.openai.com
  models: [gpt-4o-mini]
  provider:
    id: openai
    True: alpha
    true: beta
auth:
  type: bearer
  secret_ref: key-ref
`,
		},
		{
			name: "null ~ and null key collision",
			yaml: `surface:
  id: null-collide
  protocol: openai-chat
  origin: https://api.openai.com
  models: [gpt-4o-mini]
  provider:
    id: openai
    ~: alpha
    null: beta
auth:
  type: bearer
  secret_ref: key-ref
`,
		},
	}

	for _, tc := range scalarCollisionCases {
		spec, err := llmxReadSpec(strings.NewReader(tc.yaml))
		if err == nil {
			failures = append(failures, fmt.Sprintf("%s: expected duplicate/non-string YAML key error, got nil (extra=%v)", tc.name, spec.Surface.Provider.Extra))
		}
	}

	multiDoc := `surface:
  id: first-surface
  protocol: openai-chat
  origin: https://api.openai.com
  models: [gpt-4o-mini]
auth:
  type: bearer
  secret_ref: key-one
---
surface:
  id: second-surface-ignored
  protocol: anthropic-messages
  origin: https://api.anthropic.com
  models: [claude-sonnet-4-5]
auth:
  type: bearer
  secret_ref: key-two
`
	if spec, err := llmxReadSpec(strings.NewReader(multiDoc)); err == nil {
		failures = append(failures, fmt.Sprintf("multi-document YAML: expected single-document error, got nil (silently kept only surface.id=%q and dropped second document)", spec.Surface.ID))
	}

	if len(failures) > 0 {
		t.Fatalf("llmxReadSpec / yamlNodeToValue scalar key collision & multi-doc bugs:\n- %s", strings.Join(failures, "\n- "))
	}
}

// TestRepro_YAMLAnchorBomb_ExponentialAliasExpansionBypassesDepthLimit proves that
// yamlNodeToValue caps cumulative expanded nodes to defeat billion-laughs alias bombs.
func TestRepro_YAMLAnchorBomb_ExponentialAliasExpansionBypassesDepthLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString("a0: &a0 {leaf: x}\n")
	for i := 1; i <= 13; i++ {
		fmt.Fprintf(&b, "a%d: &a%d {left: *a%d, right: *a%d}\n", i, i, i-1, i-1)
	}
	b.WriteString(`surface:
  id: bomb-surface
  protocol: openai-chat
  origin: https://api.openai.com
  models: [gpt-4o-mini]
  extra_bomb: *a13
auth:
  type: bearer
  secret_ref: openai-key
`)
	payload := b.String()
	if len(payload) > 1024 {
		t.Fatalf("expected compact <1KiB input, got %d bytes", len(payload))
	}

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(payload), &doc); err != nil {
		t.Fatalf("unexpected yaml.Node syntax error: %v", err)
	}
	val, err := yamlNodeToValue(&doc, 0)
	if err == nil {
		nodes := countExpandedNodes(val)
		t.Fatalf("expected yamlNodeToValue to reject exponential alias expansion bomb (%d-byte YAML), got nil error with %d expanded nodes", len(payload), nodes)
	}
}

// A file is bounded by its size. Only what aliases add is counted, because a
// small file can ask for any number of values that way.
func TestSpecFilesHoldAnyNumberOfValues(t *testing.T) {
	list := func(n int, item string) string { return strings.Repeat("- "+item+"\n", n) }
	for _, tc := range []struct {
		name, yaml string
		ok         bool
	}{
		{"written out", list(20_000, "{principal_id: alice, amount: '5'}"), true},
		{"9,999 through aliases", "- &row {principal_id: alice, amount: '5'}\n" + list(3_333, "*row"), true},
		{"10,002 through aliases", "- &row {principal_id: alice, amount: '5'}\n" + list(3_334, "*row"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := spReadSpecMax("-", strings.NewReader(tc.yaml), 16<<20)
			if (err == nil) != tc.ok {
				t.Fatalf("%d bytes: %v", len(raw), err)
			}
			if !tc.ok && !strings.Contains(err.Error(), "aliases expand to more than 10000 values") {
				t.Fatal(err)
			}
		})
	}
}

// TestRepro_OtherCLISpecLoaders_MultiDocYAMLAndJSONDuplicateKeysSilentlyAccepted proves that
// spReadSpec, loadManifest, and readSpecFile reject multi-document YAML and duplicate JSON keys.
func TestRepro_OtherCLISpecLoaders_MultiDocYAMLAndJSONDuplicateKeysSilentlyAccepted(t *testing.T) {
	var failures []string

	// 1. spReadSpec (`spec.go`) rejects trailing YAML documents after `---`.
	rawOut, err := spReadSpec("-", strings.NewReader("id: first-ap\n---\nid: second-ap-dropped\n"))
	if err == nil {
		failures = append(failures, fmt.Sprintf("spReadSpec accepted multi-document YAML and silently dropped second document, returning %s", string(rawOut)))
	}

	// 2. loadManifest (`cmd_manifest.go`) on `.json` rejects duplicate `client_id` keys.
	manifestJSON := filepath.Join(t.TempDir(), "manifest.json")
	if wErr := os.WriteFile(manifestJSON, []byte(`{"version":"v1","agents":[{"client_id":"trusted-agent","client_id":"rogue-agent","display_name":"Agent"}]}`), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if m, mErr := loadManifest(manifestJSON); mErr == nil {
		failures = append(failures, fmt.Sprintf("loadManifest(.json) accepted duplicate JSON key client_id, silently keeping %q", m.Agents[0].ClientID))
	}

	// 3. readSpecFile (`cmd_hooks.go`) on `.json` rejects duplicate `id` keys.
	hookJSON := filepath.Join(t.TempDir(), "hook.json")
	if wErr := os.WriteFile(hookJSON, []byte(`{"id":"policy-a","id":"policy-b"}`), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	var hookTarget struct {
		ID string `json:"id"`
	}
	if hErr := readSpecFile(hookJSON, &hookTarget); hErr == nil {
		failures = append(failures, fmt.Sprintf("readSpecFile(.json) accepted duplicate JSON key id, silently keeping %q", hookTarget.ID))
	}

	if len(failures) > 0 {
		t.Fatalf("CLI spec/manifest/hook loaders failed open on multi-doc YAML and duplicate JSON keys:\n- %s", strings.Join(failures, "\n- "))
	}
}

// TestRepro_AccessPointsApply_PreservesAgentsTelemetryAckVerbsAndMaxTelemetryBodyBytes
// verifies that `aiplex access-points get -o yaml | aiplex access-points apply -f -`
// preserves agents, telemetry_ack_verbs (including explicit empty []), and max_telemetry_body_bytes.
func TestRepro_AccessPointsApply_PreservesAgentsTelemetryAckVerbsAndMaxTelemetryBodyBytes(t *testing.T) {
	storedRecord := `{"tenant_id":"t","kind":"access-point","id":"ide","revision":4,"spec":{"id":"ide","caller_kinds":["user"],"subjects":{},"models":[{"name":"gemini","surface_ref":"baic","native_model":"gemini-2.5-pro"}],"agents":[{"name":"corp-agent","connection_ref":"gem-ent"}],"telemetry_ack_verbs":[],"max_telemetry_body_bytes":2048}}`
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/access-points/ide": storedRecord,
		"PUT /api/v1/access-points/ide": storedRecord,
	})
	output = "yaml"
	yamlOut, err := runSP(t, "", accessPointsCmd(), "get", "ide")
	if err != nil {
		t.Fatalf("access-points get -o yaml: %v\n%s", err, yamlOut)
	}
	output = "table"
	calls = nil
	if applyOut, err := runSP(t, yamlOut, accessPointsCmd(), "apply", "-f", "-"); err != nil {
		t.Fatalf("access-points apply -f -: %v\n%s", err, applyOut)
	}
	var put spCall
	for _, c := range calls {
		if c.method == http.MethodPut {
			put = c
		}
	}
	for _, want := range []string{
		`"agents":[{"name":"corp-agent","connection_ref":"gem-ent"}]`,
		`"telemetry_ack_verbs":[]`,
		`"max_telemetry_body_bytes":2048`,
	} {
		if !strings.Contains(put.body, want) {
			t.Fatalf("access-points apply -f dropped %s from PUT body: %s", want, put.body)
		}
	}
}

// TestRepro_LLMSurfacesReadSpec_CaseMismatchedPolicyFieldsSilentlyDropped proves that
// case-mismatched spellings of canonical policy fields (`Allowed_User_Tiers`, `Max_Body_Bytes`)
// are rejected fail-closed instead of silently stripped.
func TestRepro_LLMSurfacesReadSpec_CaseMismatchedPolicyFieldsSilentlyDropped(t *testing.T) {
	opsRaw, _ := json.Marshal(modelapi.Operations())
	var putBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/llm/operations":
			_, _ = w.Write(opsRaw)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/llm/surfaces/baic-case":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"not found"}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/llm/surfaces/baic-case":
			putBody, _ = io.ReadAll(r.Body)
			dec := json.NewDecoder(strings.NewReader(string(putBody)))
			dec.DisallowUnknownFields()
			var conn modelapi.Connection
			if err := dec.Decode(&conn); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"INVALID_ARGUMENT","message":` + strconv_Quote(err.Error()) + `}}`))
				return
			}
			_, _ = w.Write([]byte(`{"tenant_id":"t","kind":"model-surface","id":"baic-case","revision":1,"spec":` + string(putBody) + `}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	specFile := filepath.Join(t.TempDir(), "case-mismatch.yaml")
	err := os.WriteFile(specFile, []byte(`surface:
  id: baic-case
  protocol: google-businessaicode
  origin: https://businessaicode.googleapis.com
  api_version: v1beta
  project: corp-proj
  location: global
  models: [gemini-2.5-pro]
  operations: [businessaicode.generateContent]
  business_ai_code:
    user_tier: gcp-ge-enterprise-tier
    Allowed_User_Tiers: [gcp-ge-enterprise-tier]
  limits:
    Max_Body_Bytes: 65536
identity_ref: gcp-wif
`), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	_, applyErr := runLLMX(t, server, "table", "llm", "surfaces", "apply", "-f", specFile)
	if applyErr == nil {
		t.Fatalf("expected apply -f with case-mismatched Allowed_User_Tiers and Max_Body_Bytes to fail closed, but it succeeded after silently stripping both fields; sent wire JSON: %s", string(putBody))
	}
}

func strconv_Quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// TestRepro_TokenProxy_NonPositiveRefreshIntervalAndExpiredTokenCommandAccepted proves that:
//  1. Non-positive `--refresh-interval` fails closed with a usage error.
//  2. `--token-command` returning an already-expired JWT fails closed with exitAuth before opening listener.
func TestRepro_TokenProxy_NonPositiveRefreshIntervalAndExpiredTokenCommandAccepted(t *testing.T) {
	var failures []string

	// 1. Negative and zero --refresh-interval must fail closed as a usage error.
	for _, badInterval := range []string{"0s", "-5s"} {
		cmd := newTestRootCmd(t)
		cmd.SilenceErrors = true
		cmd.SilenceUsage = true
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{
			"--url", "http://127.0.0.1:8080",
			"auth", "token-proxy", "local",
			"--listen", "127.0.0.1:0",
			"--refresh-interval", badInterval,
			"--token-command", "exit 1",
		})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "refresh-interval") {
			failures = append(failures, fmt.Sprintf("--refresh-interval %s: expected usage validation error mentioning --refresh-interval, got %v", badInterval, err))
		}
	}

	// 2. --token-command returning an already-expired JWT must fail closed BEFORE opening listener.
	expiredJWT := makeUnsignedTestJWTWithExp(t, time.Now().Add(-1*time.Minute))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pr, pw := io.Pipe()
	defer pr.Close()

	cmd := newTestRootCmd(t)
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetOut(pw)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{
		"--url", "http://127.0.0.1:8080",
		"auth", "token-proxy", "local",
		"--listen", "127.0.0.1:0",
		"--token-command", "printf '%s' '" + expiredJWT + "'",
	})

	errCh := make(chan error, 1)
	go func() {
		defer pw.Close()
		errCh <- cmd.ExecuteContext(ctx)
	}()

	lineCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(pr)
		if sc.Scan() {
			lineCh <- sc.Text()
		}
	}()

	select {
	case execErr := <-errCh:
		if execErr == nil {
			failures = append(failures, "--token-command with expired JWT exited nil instead of failing closed with exitAuth")
		} else if exitCodeOf(execErr) != exitAuth {
			failures = append(failures, fmt.Sprintf("--token-command with expired JWT exited %d, want exitAuth (%d): %v", exitCodeOf(execErr), exitAuth, execErr))
		}
	case line := <-lineCh:
		cancel()
		<-errCh
		failures = append(failures, fmt.Sprintf("--token-command with already-expired JWT opened traffic (%q) instead of failing closed with exitAuth before listening", line))
	case <-time.After(5 * time.Second):
		cancel()
		<-errCh
		failures = append(failures, "timed out waiting for token-proxy startup")
	}

	if len(failures) > 0 {
		t.Fatalf("token-proxy refresh/expiry validation failures:\n- %s", strings.Join(failures, "\n- "))
	}
}

// TestSafe_YAMLNestedDuplicateKeysAndStringIntKeyCollisionRejected verifies that yamlNodeToValue
// rejects exact-string scalar collisions (`1` + `"1"`, `true` + `"true"`, `null` + `"null"`),
// nested duplicates inside sequences of maps and sub-blocks (`limits`, `business_ai_code`, `extra`),
// non-scalar keys, and cyclic aliases (`*self`).
func TestSafe_YAMLNestedDuplicateKeysAndStringIntKeyCollisionRejected(t *testing.T) {
	rejectedCases := []struct {
		name string
		yaml string
	}{
		{
			name: "int 1 and string \"1\" collision",
			yaml: "surface:\n  id: s\n  1: a\n  \"1\": b\n",
		},
		{
			name: "bool true and string \"true\" collision",
			yaml: "surface:\n  id: s\n  true: a\n  \"true\": b\n",
		},
		{
			name: "null and string \"null\" collision",
			yaml: "surface:\n  id: s\n  null: a\n  \"null\": b\n",
		},
		{
			name: "duplicate key inside sequence of maps",
			yaml: `surface:
  id: s
  protocol: openai-chat
  origin: https://api.openai.com
  operations:
    - id: openai.v1.chat-completions
      method: POST
      method: GET
`,
		},
		{
			name: "duplicate key inside limits block",
			yaml: `surface:
  id: s
  protocol: openai-chat
  origin: https://api.openai.com
  limits:
    max_body_bytes: 1024
    max_body_bytes: 2048
`,
		},
		{
			name: "cyclic self-merge alias",
			yaml: `x-loop: &loop
  <<: *loop
surface:
  <<: *loop
  id: s
`,
		},
		{
			name: "sequence mapping key",
			yaml: "surface:\n  [a, b]: val\n  id: s\n",
		},
	}

	for _, tc := range rejectedCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := llmxReadSpec(strings.NewReader(tc.yaml)); err == nil {
				t.Fatalf("expected %s to fail closed, got nil error", tc.name)
			}
		})
	}
}

// TestSafe_YAMLMergeSequencePrecedenceFollowsSpec verifies that `<<: [*a, *b]` honors YAML 1.1
// merge key precedence (explicit key > *a > *b) and still rejects duplicate keys inside merged anchors.
func TestSafe_YAMLMergeSequencePrecedenceFollowsSpec(t *testing.T) {
	spec, err := llmxReadSpec(strings.NewReader(`x-first: &first
  identity_ref: wif-from-first
  billing_project: proj-from-first
  network_profile_ref: net-from-first
x-second: &second
  identity_ref: wif-from-second
  billing_project: proj-from-second
surface:
  id: merge-precedence
  protocol: google-businessaicode
  origin: https://businessaicode.googleapis.com
  api_version: v1beta
  project: corp-p
  location: global
  models: [gemini-2.5-pro]
  business_ai_code: {user_tier: gcp-ge-standard-tier}
<<: [*first, *second]
identity_ref: wif-explicit
`))
	if err != nil {
		t.Fatalf("unexpected error on valid <<: [*first, *second] merge: %v", err)
	}
	if spec.IdentityRef != "wif-explicit" {
		t.Fatalf("expected explicit key to win over merge, got %q", spec.IdentityRef)
	}
	if spec.BillingProject != "proj-from-first" {
		t.Fatalf("expected earlier anchor *first in [*first, *second] to win over *second, got %q", spec.BillingProject)
	}
	if spec.NetworkProfileRef != "net-from-first" {
		t.Fatalf("expected unique key from *first to merge, got %q", spec.NetworkProfileRef)
	}

	// Duplicate key inside an anchor must still fail closed.
	_, dupErr := llmxReadSpec(strings.NewReader(`x-bad: &bad
  location: us
  location: eu
surface:
  <<: *bad
  id: dup-anchor
  protocol: google-businessaicode
  origin: https://businessaicode.googleapis.com
`))
	if dupErr == nil || !strings.Contains(dupErr.Error(), `duplicate YAML mapping key "location"`) {
		t.Fatalf("expected duplicate key inside merged anchor to fail closed, got %v", dupErr)
	}
}

// TestSafe_ComputeNextRefreshDelay_FloorAndExplicitBounds verifies that computeNextRefreshDelay
// enforces a >= 1s floor when exp is imminent or already past (preventing 0ms CPU spin loops) and
// honors explicit --refresh-interval on long-lived tokens while capping default refresh at 4m.
func TestSafe_ComputeNextRefreshDelay_FloorAndExplicitBounds(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name            string
		refreshInterval time.Duration
		explicit        bool
		exp             time.Time
		minWant         time.Duration
		maxWant         time.Duration
	}{
		{"expired -10s default", 4 * time.Minute, false, now.Add(-10 * time.Second), time.Second, time.Second},
		{"expired 0s explicit", 5 * time.Minute, true, now, time.Second, time.Second},
		{"short 100ms default", 4 * time.Minute, false, now.Add(100 * time.Millisecond), time.Second, time.Second},
		{"short 1s explicit", 5 * time.Minute, true, now.Add(1 * time.Second), time.Second, time.Second},
		{"short 5s default", 4 * time.Minute, false, now.Add(5 * time.Second), 2 * time.Second, 3 * time.Second},
		{"long 24h explicit 5m", 5 * time.Minute, true, now.Add(24 * time.Hour), 5 * time.Minute, 5 * time.Minute},
		{"long 720h explicit 15m", 15 * time.Minute, true, now.Add(720 * time.Hour), 15 * time.Minute, 15 * time.Minute},
		{"long 720h default 4m", 4 * time.Minute, false, now.Add(720 * time.Hour), 4 * time.Minute, 4 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := computeNextRefreshDelay(tc.refreshInterval, tc.explicit, tc.exp)
			if got < tc.minWant || got > tc.maxWant {
				t.Fatalf("computeNextRefreshDelay(%s, explicit=%v) = %s, want in [%s, %s]",
					tc.refreshInterval, tc.explicit, got, tc.minWant, tc.maxWant)
			}
		})
	}
}
