package fleet

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func fieldOf(t *testing.T, err error) string {
	t.Helper()
	var fe *FieldError
	if !errors.As(err, &fe) {
		t.Fatalf("want FieldError, got %v", err)
	}
	return fe.Field
}

func TestIDs(t *testing.T) {
	if !ValidID("a") || !ValidID("canary-1") || ValidID("-a") || ValidID("A") || ValidID("") || ValidID(strings.Repeat("a", 64)) {
		t.Fatal("ValidID")
	}
	if !ValidOS("macos") || ValidOS("darwin") {
		t.Fatal("ValidOS")
	}
	if !ValidDigest(dg("a")) || ValidDigest(dg("A")) || ValidDigest("abc") {
		t.Fatal("ValidDigest")
	}
	p := "principal-" + dg("1")
	if !ValidPrincipalID(p) || ValidPrincipalID("principal-x") {
		t.Fatal("ValidPrincipalID")
	}
	a, b := DeviceID("t1", p), DeviceID("t2", p)
	if a != DeviceID("t1", p) || a == b || !ValidDeviceID(a) || ValidDeviceID("dev-zz") {
		t.Fatalf("DeviceID %s %s", a, b)
	}
	if ClaimID("canary", "macos") != "canary.macos" {
		t.Fatal("ClaimID")
	}
	if k := ReceiptKeyFor(p, "r-0001"); len(k) != 32 || k == ReceiptKeyFor(p, "r-0002") {
		t.Fatal("ReceiptKeyFor")
	}
	if !ValidRequestID("req_1:a.b") || ValidRequestID("") || ValidRequestID("a b") {
		t.Fatal("ValidRequestID")
	}
	if !ValidReceiptID("12345678") || ValidReceiptID("1234567") {
		t.Fatal("ValidReceiptID")
	}
}

func TestDecodeRing(t *testing.T) {
	ok := `{"id":"canary","display_name":"C","gate":{"min_verified_percent":100,"min_verified_devices":1,"max_failed_devices":0}}`
	if _, err := DecodeRing("canary", []byte(ok)); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, id, body, field string }{
		{"id mismatch", "other", ok, "id"},
		{"unknown field", "canary", `{"id":"canary","bogus":1,"gate":{}}`, "bogus"},
		{"trailing", "canary", ok + ` {}`, ""},
		{"percent zero", "canary", `{"id":"canary","gate":{"min_verified_percent":0,"min_verified_devices":1}}`, "gate.min_verified_percent"},
		{"percent 101", "canary", `{"id":"canary","gate":{"min_verified_percent":101,"min_verified_devices":1}}`, "gate.min_verified_percent"},
		{"devices zero", "canary", `{"id":"canary","gate":{"min_verified_percent":1,"min_verified_devices":0}}`, "gate.min_verified_devices"},
		{"failed negative", "canary", `{"id":"canary","gate":{"min_verified_percent":1,"min_verified_devices":1,"max_failed_devices":-1}}`, "gate.max_failed_devices"},
		{"bad name", "canary", `{"id":"canary","display_name":" x","gate":{"min_verified_percent":1,"min_verified_devices":1}}`, "display_name"},
		{"bad id", "Canary", `{"id":"Canary","gate":{"min_verified_percent":1,"min_verified_devices":1}}`, "id"},
		{"wrong type", "canary", `{"id":"canary","gate":{"min_verified_percent":"x"}}`, "gate.min_verified_percent"},
	}
	for _, c := range cases {
		_, err := DecodeRing(c.id, []byte(c.body))
		if err == nil {
			t.Errorf("%s: want error", c.name)
			continue
		}
		if c.field != "" && fieldOf(t, err) != c.field {
			t.Errorf("%s: field %q err %v", c.name, fieldOf(t, err), err)
		}
	}
}

func TestRolloutValidate(t *testing.T) {
	if err := testRollout().Validate(); err != nil {
		t.Fatal(err)
	}
	st := testRollout()
	st.Status = &RolloutStatus{State: StateActive}
	if err := st.Validate(); err != nil {
		t.Fatalf("Validate must ignore status: %v", err)
	}
	mut := []struct {
		name  string
		f     func(*Rollout)
		field string
	}{
		{"id", func(r *Rollout) { r.ID = "X" }, "id"},
		{"name", func(r *Rollout) { r.DisplayName = "a\nb" }, "display_name"},
		{"access point", func(r *Rollout) { r.AccessPoint = "" }, "access_point"},
		{"no bundles", func(r *Rollout) { r.Bundles = nil }, "bundles"},
		{"too many bundles", func(r *Rollout) { r.Bundles = make([]Bundle, 4) }, "bundles"},
		{"dup os", func(r *Rollout) { r.Bundles = append(r.Bundles, Bundle{OS: OSMacOS, Digest: dg("c")}) }, "bundles[1].os"},
		{"bad os", func(r *Rollout) { r.Bundles[0].OS = "plan9" }, "bundles[0].os"},
		{"bad digest", func(r *Rollout) { r.Bundles[0].Digest = "xyz" }, "bundles[0].digest"},
		{"bad previous", func(r *Rollout) { r.Bundles[0].PreviousDigest = "xyz" }, "bundles[0].previous_digest"},
		{"same previous", func(r *Rollout) { r.Bundles[0].PreviousDigest = r.Bundles[0].Digest }, "bundles[0].previous_digest"},
		{"no rings", func(r *Rollout) { r.Rings = nil }, "rings"},
		{"too many rings", func(r *Rollout) { r.Rings = []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} }, "rings"},
		{"dup ring", func(r *Rollout) { r.Rings = []string{"a", "a"} }, "rings[1]"},
		{"bad ring", func(r *Rollout) { r.Rings = []string{"a", "B"} }, "rings[1]"},
		{"no evidence", func(r *Rollout) { r.RequiredEvidence = nil }, "required_evidence"},
		{"bad kind", func(r *Rollout) { r.RequiredEvidence = []EvidenceKind{EvidenceFiles, "x"} }, "required_evidence[1]"},
		{"dup kind", func(r *Rollout) { r.RequiredEvidence = []EvidenceKind{EvidenceFiles, EvidenceFiles} }, "required_evidence[1]"},
		{"no files", func(r *Rollout) { r.RequiredEvidence = []EvidenceKind{EvidenceSignIn} }, "required_evidence"},
		{"stale low", func(r *Rollout) { r.Freshness.StaleAfterSeconds = 10 }, "freshness.stale_after_seconds"},
		{"stale high", func(r *Rollout) { r.Freshness.StaleAfterSeconds = 31 * 86400 }, "freshness.stale_after_seconds"},
		{"offline low", func(r *Rollout) { r.Freshness.OfflineAfterSeconds = 100 }, "freshness.offline_after_seconds"},
		{"offline high", func(r *Rollout) { r.Freshness.OfflineAfterSeconds = 91 * 86400 }, "freshness.offline_after_seconds"},
	}
	for _, c := range mut {
		r := testRollout()
		c.f(&r)
		err := r.Validate()
		if err == nil || fieldOf(t, err) != c.field {
			t.Errorf("%s: want field %q, got %v", c.name, c.field, err)
		}
	}
}

func TestDecodeRollout(t *testing.T) {
	good, _ := json.Marshal(testRollout())
	if _, err := DecodeRollout("r1", good); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeRollout("other", good); err == nil || fieldOf(t, err) != "id" {
		t.Fatalf("id mismatch: %v", err)
	}
	withStatus := testRollout()
	withStatus.Status = &RolloutStatus{State: StateActive}
	b, _ := json.Marshal(withStatus)
	if _, err := DecodeRollout("r1", b); err == nil || fieldOf(t, err) != "status" {
		t.Fatalf("status: %v", err)
	}
	if _, err := DecodeRollout("r1", []byte(strings.Replace(string(good), `"id"`, `"zzz":1,"id"`, 1))); err == nil || fieldOf(t, err) != "zzz" {
		t.Fatalf("unknown field: %v", err)
	}
	if _, err := DecodeRollout("r1", append(good, []byte(`{}`)...)); err == nil {
		t.Fatal("trailing data")
	}
}

func TestDecodeEnrollUpdateDecision(t *testing.T) {
	if _, err := DecodeEnroll([]byte(`{"agent":"fleet-devices","binding":"laptop-1","ring":"canary","os":"macos"}`)); err != nil {
		t.Fatal(err)
	}
	for body, field := range map[string]string{
		`{"binding":"b","ring":"canary","os":"macos"}`:                                                        "agent",
		`{"agent":"a b","binding":"b","ring":"canary","os":"macos"}`:                                          "agent",
		`{"agent":"` + strings.Repeat("a", 129) + `","binding":"b","ring":"canary","os":"macos"}`:             "agent",
		`{"agent":"a","ring":"canary","os":"macos"}`:                                                          "binding",
		`{"agent":"a","binding":"Bad_ID","ring":"canary","os":"macos"}`:                                       "binding",
		`{"agent":"a","binding":"b","ring":"Bad","os":"macos"}`:                                               "ring",
		`{"agent":"a","binding":"b","ring":"canary","os":"beos"}`:                                             "os",
		`{"agent":"a","binding":"b","ring":"canary","os":"macos","x":1}`:                                      "x",
		`{"principal_id":"principal-` + dg("1") + `","agent":"a","binding":"b","ring":"canary","os":"macos"}`: "principal_id",
	} {
		if _, err := DecodeEnroll([]byte(body)); err == nil || fieldOf(t, err) != field {
			t.Errorf("%s: %v", body, err)
		}
	}
	if _, err := DecodeDeviceUpdate([]byte(`{"ring":"early","os":"linux"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeDeviceUpdate([]byte(`{"ring":"early","os":"x"}`)); err == nil || fieldOf(t, err) != "os" {
		t.Fatal(err)
	}
	if _, err := DecodeDeviceUpdate([]byte(`{"ring":"","os":"linux"}`)); err == nil || fieldOf(t, err) != "ring" {
		t.Fatal(err)
	}
	for _, a := range []string{"promote", "pause", "resume", "rollback", "complete"} {
		if _, err := DecodeDecision([]byte(`{"action":"` + a + `","reason":"ok"}`)); err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
	for body, field := range map[string]string{
		`{"action":"create","reason":"ok"}`:                                "action",
		`{"action":"promote"}`:                                             "reason",
		`{"action":"promote","reason":" x"}`:                               "reason",
		`{"action":"promote","reason":"` + strings.Repeat("x", 513) + `"}`: "reason",
	} {
		if _, err := DecodeDecision([]byte(body)); err == nil || fieldOf(t, err) != field {
			t.Errorf("%s: %v", body, err)
		}
	}
}

func goodReceipts() map[EvidenceKind]Receipt {
	return map[EvidenceKind]Receipt{
		EvidenceFiles:         filesReceipt("receipt-1", t0, dg("a"), FileCurrent),
		EvidenceSignIn:        {ReceiptID: "receipt-2", Kind: EvidenceSignIn, ObservedAt: t0, SignIn: &SignInReport{true, true, URLSourceContext}},
		EvidenceInference:     {ReceiptID: "receipt-3", Kind: EvidenceInference, ObservedAt: t0, Inference: &ExchangeReport{RequestID: "req-1", Harness: HarnessCodex}},
		EvidenceContentPolicy: {ReceiptID: "receipt-4", Kind: EvidenceContentPolicy, ObservedAt: t0, ContentPolicy: &ExchangeReport{RequestID: "req-2"}},
		EvidenceNetwork:       {ReceiptID: "receipt-5", Kind: EvidenceNetwork, ObservedAt: t0, Network: &NetworkReport{Provider: ProviderOpenAI, Outcome: NetworkBlocked}},
	}
}

func TestReceiptShape(t *testing.T) {
	for k, r := range goodReceipts() {
		if err := r.ValidateShape(); err != nil {
			t.Errorf("%s: %v", k, err)
		}
		raw, _ := json.Marshal(r)
		if _, err := DecodeReceipt(raw); err != nil {
			t.Errorf("decode %s: %v", k, err)
		}
	}
	long := make([]FileDecision, MaxFileDecisions+1)
	for i := range long {
		long[i] = FileDecision{Path: "/p" + strings.Repeat("x", i), Action: FileCurrent}
	}
	mut := []struct {
		name  string
		kind  EvidenceKind
		f     func(*Receipt)
		field string
	}{
		{"receipt id", EvidenceFiles, func(r *Receipt) { r.ReceiptID = "short" }, "receipt_id"},
		{"kind", EvidenceFiles, func(r *Receipt) { r.Kind = "x" }, "kind"},
		{"missing member", EvidenceFiles, func(r *Receipt) { r.Files = nil }, "files"},
		{"extra member", EvidenceFiles, func(r *Receipt) { r.Network = &NetworkReport{} }, "network"},
		{"observed", EvidenceFiles, func(r *Receipt) { r.ObservedAt = time.Time{} }, "observed_at"},
		{"device id", EvidenceFiles, func(r *Receipt) { r.DeviceID = "dev-1" }, "device_id"},
		{"presence", EvidenceSignIn, func(r *Receipt) { r.PresenceCode = "fpc_1" }, "presence_code"},
		{"stage", EvidenceFiles, func(r *Receipt) { r.Files.Stage = "x" }, "files.stage"},
		{"files reason", EvidenceFiles, func(r *Receipt) { r.Files.Reason = "NOPE" }, "files.reason"},
		{"digest", EvidenceFiles, func(r *Receipt) { r.Files.Digest = "" }, "files.digest"},
		{"previous", EvidenceFiles, func(r *Receipt) { r.Files.PreviousDigest = "x" }, "files.previous_digest"},
		{"too many decisions", EvidenceFiles, func(r *Receipt) { r.Files.Decisions = long }, "files.decisions"},
		{"dup path", EvidenceFiles, func(r *Receipt) { r.Files.Decisions = append(r.Files.Decisions, r.Files.Decisions[0]) }, "files.decisions[1].path"},
		{"empty path", EvidenceFiles, func(r *Receipt) { r.Files.Decisions[0].Path = "" }, "files.decisions[0].path"},
		{"long path", EvidenceFiles, func(r *Receipt) { r.Files.Decisions[0].Path = strings.Repeat("a", 513) }, "files.decisions[0].path"},
		{"control path", EvidenceFiles, func(r *Receipt) { r.Files.Decisions[0].Path = "/a\x00b" }, "files.decisions[0].path"},
		{"utf8 path", EvidenceFiles, func(r *Receipt) { r.Files.Decisions[0].Path = "/a\xffb" }, "files.decisions[0].path"},
		{"action", EvidenceFiles, func(r *Receipt) { r.Files.Decisions[0].Action = "x" }, "files.decisions[0].action"},
		{"url source", EvidenceSignIn, func(r *Receipt) { r.SignIn.URLSource = "x" }, "sign_in.url_source"},
		{"request id", EvidenceInference, func(r *Receipt) { r.Inference.RequestID = "a b" }, "inference.request_id"},
		{"harness", EvidenceInference, func(r *Receipt) { r.Inference.Harness = "vim" }, "inference.harness"},
		{"cp request id", EvidenceContentPolicy, func(r *Receipt) { r.ContentPolicy.RequestID = "" }, "content_policy.request_id"},
		{"provider", EvidenceNetwork, func(r *Receipt) { r.Network.Provider = "x" }, "network.provider"},
		{"outcome", EvidenceNetwork, func(r *Receipt) { r.Network.Outcome = "x" }, "network.outcome"},
		{"failed needs reason", EvidenceNetwork, func(r *Receipt) { r.Network.Outcome = NetworkFailed }, "network.reason"},
		{"blocked with reason", EvidenceNetwork, func(r *Receipt) { r.Network.Reason = ReasonProbeFailed }, "network.reason"},
	}
	for _, c := range mut {
		r := goodReceipts()[c.kind]
		c.f(&r)
		err := r.ValidateShape()
		if err == nil || fieldOf(t, err) != c.field {
			t.Errorf("%s: want %q got %v", c.name, c.field, err)
		}
	}
	// Failed check: reason set allows an empty or valid digest.
	r := goodReceipts()[EvidenceFiles]
	r.Files.Digest, r.Files.Reason = "", ReasonCheckFailed
	if err := r.ValidateShape(); err != nil {
		t.Errorf("failed check without digest: %v", err)
	}
	r.Files.Digest = "bad"
	if err := r.ValidateShape(); err == nil {
		t.Error("bad digest with reason")
	}
	// Failed network probe with PROBE_FAILED.
	n := goodReceipts()[EvidenceNetwork]
	n.Network.Outcome, n.Network.Reason = NetworkFailed, ReasonProbeFailed
	if err := n.ValidateShape(); err != nil {
		t.Error(err)
	}
	// Unknown field in decode.
	if _, err := DecodeReceipt([]byte(`{"receipt_id":"12345678","bogus":1}`)); err == nil || fieldOf(t, err) != "bogus" {
		t.Errorf("unknown: %v", err)
	}
}

func TestValidatePathsAndTime(t *testing.T) {
	r := goodReceipts()[EvidenceFiles]
	if err := r.ValidatePaths(OSMacOS); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"~/.codex/managed_config.toml", "/Users/alice/x"} {
		r.Files.Decisions[0].Path = p
		err := r.ValidatePaths(OSMacOS)
		if err == nil || fieldOf(t, err) != "files.decisions[0].path" || strings.Contains(err.Error(), "alice") {
			t.Errorf("%s: %v", p, err)
		}
	}
	if err := goodReceipts()[EvidenceSignIn].ValidatePaths(OSMacOS); err != nil {
		t.Fatal(err)
	}
	rc := Receipt{ObservedAt: t0.Add(MaxClockSkew)}
	if err := rc.ValidateTime(t0); err != nil {
		t.Error(err)
	}
	rc.ObservedAt = t0.Add(MaxClockSkew + time.Second)
	if err := rc.ValidateTime(t0); !errors.Is(err, ErrClockSkew) {
		t.Error(err)
	}
	rc.ObservedAt = t0.Add(-MaxReceiptAge)
	if err := rc.ValidateTime(t0); err != nil {
		t.Error(err)
	}
	rc.ObservedAt = t0.Add(-MaxReceiptAge - time.Second)
	if err := rc.ValidateTime(t0); !errors.Is(err, ErrTooOld) {
		t.Error(err)
	}
}

func TestBodyHashAndOrigin(t *testing.T) {
	a, b := goodReceipts()[EvidenceFiles], goodReceipts()[EvidenceFiles]
	if a.BodySHA256() != b.BodySHA256() {
		t.Fatal("deterministic")
	}
	b.Files.Digest = dg("c")
	if a.BodySHA256() == b.BodySHA256() {
		t.Fatal("differs")
	}
	if OriginOf(EvidenceFiles) != OriginDevice || OriginOf(EvidenceNetwork) != OriginDevice ||
		OriginOf(EvidenceSignIn) != OriginDeveloper || OriginOf(EvidenceInference) != OriginDeveloper || OriginOf(EvidenceContentPolicy) != OriginDeveloper {
		t.Fatal("OriginOf")
	}
}

func TestRolloutContentPolicyValidate(t *testing.T) {
	good := func() *ContentPolicyRule {
		return &ContentPolicyRule{Hook: "dlp/armor", PolicyRevision: 7, Phase: "response", Rule: "sdp_match"}
	}
	r := testRollout()
	r.ContentPolicy = good()
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	mut := map[string]struct {
		f     func(*ContentPolicyRule)
		field string
	}{
		"no slash":      {func(c *ContentPolicyRule) { c.Hook = "armor" }, "content_policy.hook"},
		"three parts":   {func(c *ContentPolicyRule) { c.Hook = "a/b/c" }, "content_policy.hook"},
		"empty part":    {func(c *ContentPolicyRule) { c.Hook = "dlp/" }, "content_policy.hook"},
		"upper case":    {func(c *ContentPolicyRule) { c.Hook = "DLP/armor" }, "content_policy.hook"},
		"long part":     {func(c *ContentPolicyRule) { c.Hook = strings.Repeat("a", 64) + "/b" }, "content_policy.hook"},
		"zero revision": {func(c *ContentPolicyRule) { c.PolicyRevision = 0 }, "content_policy.policy_revision"},
		"bad phase":     {func(c *ContentPolicyRule) { c.Phase = "stream" }, "content_policy.phase"},
		"empty phase":   {func(c *ContentPolicyRule) { c.Phase = "" }, "content_policy.phase"},
		"empty rule":    {func(c *ContentPolicyRule) { c.Rule = "" }, "content_policy.rule"},
		"long rule":     {func(c *ContentPolicyRule) { c.Rule = strings.Repeat("r", 65) }, "content_policy.rule"},
		"rule space":    {func(c *ContentPolicyRule) { c.Rule = "sdp match" }, "content_policy.rule"},
	}
	for name, m := range mut {
		x := testRollout()
		x.ContentPolicy = good()
		m.f(x.ContentPolicy)
		if err := x.Validate(); err == nil || fieldOf(t, err) != m.field {
			t.Errorf("%s: %v", name, err)
		}
	}
	long := testRollout()
	long.ContentPolicy = good()
	long.ContentPolicy.Rule = strings.Repeat("r", 64)
	if err := long.Validate(); err != nil {
		t.Errorf("64-character rule: %v", err)
	}
}
