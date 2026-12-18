package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func decodeResult(t *testing.T, r fleetResp) fleet.ReceiptResult {
	t.Helper()
	var res fleet.ReceiptResult
	if err := json.Unmarshal(r.body, &res); err != nil {
		t.Fatal(err, string(r.body))
	}
	return res
}

func TestFleetReceiptOriginChecks(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary", "early")
	id := f.enroll("ta-admin", 1, "canary")
	files := f.filesReceipt("files-0001", fleetDigest("a"))

	// No verified identity: 401, in production mode and in development mode.
	f.want(f.do("ta-anon", "POST", "/receipts", files, ""), 401, "UNAUTHENTICATED")
	restore := f.variant(func(h *ConnectedHandler) { h.Development = true })
	f.want(f.do("ta-anon", "POST", "/receipts", files, ""), 401, "UNAUTHENTICATED")
	restore()

	// A user cannot send device evidence; neither can an agent acting for one.
	f.want(f.do("ta-dev1", "POST", "/receipts", files, ""), 403, "FLEET_DEVICE_CREDENTIAL_REQUIRED")
	f.want(f.do("ta-agent", "POST", "/receipts", files, ""), 403, "FLEET_DEVICE_CREDENTIAL_REQUIRED")
	// A device credential from an agent identity binding carries the agent
	// registration as its actor, and is the device's own credential.
	if r := f.do("ta-device1-bound", "POST", "/receipts", f.filesReceipt("files-bound-01", fleetDigest("a")), ""); r.status != 200 {
		t.Fatalf("bound device credential: got %d %s", r.status, r.body)
	}

	// A principal that is not enrolled learns its own principal to enroll it.
	r := f.want(f.do("ta-device2", "POST", "/receipts", files, ""), 403, "FLEET_DEVICE_NOT_ENROLLED")
	if r.details()["principal_id"] != fleetDevicePrincipal("ta", 2) {
		t.Fatalf("%v", r.details())
	}
	// A device cannot name another device.
	mism := f.filesReceipt("files-0002", fleetDigest("a"))
	mism["device_id"] = fleet.DeviceID("ta", fleetDevicePrincipal("ta", 2))
	f.want(f.do("ta-device1", "POST", "/receipts", mism, ""), 403, "FLEET_DEVICE_MISMATCH")
	// Naming its own device is fine.
	own := f.filesReceipt("files-0003", fleetDigest("a"))
	own["device_id"] = id
	f.want(f.do("ta-device1", "POST", "/receipts", own, ""), 200, "")

	// Developer receipts need a workforce user without a delegating agent.
	signIn := f.developerReceipt("sign_in", "sign-0001", id, "fpc_"+strings.Repeat("0", 32), signInBody())
	f.want(f.do("ta-device1", "POST", "/receipts", signIn, ""), 403, "FLEET_DEVELOPER_CREDENTIAL_REQUIRED")
	f.want(f.do("ta-agent", "POST", "/receipts", signIn, ""), 403, "FLEET_DEVELOPER_CREDENTIAL_REQUIRED")
	noDevice := f.developerReceipt("sign_in", "sign-0002", "", "fpc_"+strings.Repeat("0", 32), signInBody())
	delete(noDevice, "device_id")
	nd := f.want(f.do("ta-dev1", "POST", "/receipts", noDevice, ""), 400, "FLEET_RECEIPT_INVALID")
	if nd.details()["field"] != "device_id" {
		t.Fatalf("%v", nd.details())
	}
}

func TestFleetReceiptValidation(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary", "early")
	f.enroll("ta-admin", 1, "canary")

	// A per-user path is refused with its field.
	bad := f.filesReceipt("files-0001", fleetDigest("a"))
	bad["files"].(map[string]any)["decisions"] = []map[string]any{{"path": "/Users/bob/.claude/settings.json", "action": "current"}}
	r := f.want(f.do("ta-device1", "POST", "/receipts", bad, ""), 400, "FLEET_RECEIPT_INVALID")
	if r.details()["field"] != "files.decisions[0].path" {
		t.Fatalf("%v", r.details())
	}
	// Unknown field and non-JSON bodies never echo the body.
	r = f.want(f.do("ta-device1", "POST", "/receipts", `{"receipt_id":"secret-token-value","bogus":"fpc_`+strings.Repeat("a", 32)+`"}`, ""), 400, "FLEET_RECEIPT_INVALID")
	if strings.Contains(string(r.body), "secret-token-value") || strings.Contains(string(r.body), "fpc_") {
		t.Fatalf("body echoed: %s", r.body)
	}
	r = f.want(f.do("ta-device1", "POST", "/receipts", `not json fpc_`+strings.Repeat("a", 32), ""), 400, "FLEET_RECEIPT_INVALID")
	if strings.Contains(string(r.body), "fpc_") {
		t.Fatalf("body echoed: %s", r.body)
	}
	f.want(f.do("ta-device1", "POST", "/receipts", strings.Repeat("x", fleetMaxBody+5), ""), 400, "FLEET_RECEIPT_INVALID")

	// Clock bounds.
	skew := f.filesReceipt("files-0002", fleetDigest("a"))
	skew["observed_at"] = f.clock().Add(10 * time.Minute)
	f.want(f.do("ta-device1", "POST", "/receipts", skew, ""), 400, "FLEET_RECEIPT_CLOCK_SKEW")
	old := f.filesReceipt("files-0003", fleetDigest("a"))
	old["observed_at"] = f.clock().Add(-31 * 24 * time.Hour)
	f.want(f.do("ta-device1", "POST", "/receipts", old, ""), 400, "FLEET_RECEIPT_TOO_OLD")

	// A files receipt that reports a failed check with an empty digest (what
	// the CLI sends as BUNDLE_INVALID) is accepted and recorded as failed.
	inv := map[string]any{"receipt_id": "files-0004", "kind": "files", "observed_at": f.clock(),
		"files": map[string]any{"stage": "verify", "digest": "", "decisions": []map[string]any{}, "reason": "BUNDLE_INVALID"}}
	r = f.want(f.do("ta-device1", "POST", "/receipts", inv, ""), 200, "")
	res := decodeResult(t, r)
	if res.Outcome != fleet.OutcomeFailed || res.Reason != fleet.ReasonBundleInvalid || !res.Applied {
		t.Fatalf("%s", r.body)
	}
}

func TestFleetReceiptReplayAndOrdering(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary", "early")
	f.enroll("ta-admin", 1, "canary")

	first := f.filesReceipt("files-0001", fleetDigest("a"))
	r := f.want(f.do("ta-device1", "POST", "/receipts", first, ""), 200, "")
	if r.header.Get("Cache-Control") != "no-store" {
		t.Fatal("receipt responses must not be cached")
	}
	a := decodeResult(t, r)
	if !a.Applied || a.Replayed || a.Outcome != fleet.OutcomeConverged || a.PresenceCode == "" || a.PresenceExpiresAt == nil {
		t.Fatalf("%s", r.body)
	}
	f.advance(time.Second)
	b := decodeResult(t, f.want(f.do("ta-device1", "POST", "/receipts", first, ""), 200, ""))
	if !b.Replayed || b.Outcome != a.Outcome || b.PresenceCode == "" {
		t.Fatalf("%+v", b)
	}
	diff := f.filesReceipt("files-0001", fleetDigest("b"))
	f.want(f.do("ta-device1", "POST", "/receipts", diff, ""), 409, "FLEET_RECEIPT_CONFLICT")

	// An older observation is acknowledged but does not replace the current one.
	older := f.filesReceipt("files-0002", fleetDigest("b"))
	older["observed_at"] = f.clock().Add(-time.Hour)
	c := decodeResult(t, f.want(f.do("ta-device1", "POST", "/receipts", older, ""), 200, ""))
	if c.Applied {
		t.Fatalf("out-of-order receipt applied: %+v", c)
	}
}

func TestFleetReceiptPresenceAndSignIn(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary", "early")
	id := f.enroll("ta-admin", 1, "canary")
	zero := "fpc_" + strings.Repeat("0", 32)

	// Before the device reports there is no evidence record: rejected.
	rejected := f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0001", id, zero, signInBody()), ""), 403, "FLEET_PRESENCE_REJECTED")
	msg := rejected.body

	r := f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")), ""), 200, "")
	code := f.presence(r)
	wrong := "fpc_" + strings.Repeat("1", 32)
	for _, c := range []string{"not-a-code-0123"} {
		// A code that is not shaped like one fails validation and is never echoed.
		got := f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0002", id, c, signInBody()), ""), 400, "FLEET_RECEIPT_INVALID")
		if c != "" && strings.Contains(string(got.body), c) {
			t.Fatalf("invalid code echoed: %s", got.body)
		}
	}
	for _, c := range []string{"", wrong} {
		body := f.developerReceipt("sign_in", "sign-0002", id, c, signInBody())
		got := f.want(f.do("ta-dev1", "POST", "/receipts", body, ""), 403, "FLEET_PRESENCE_REJECTED")
		if c != "" && strings.Contains(string(got.body), c) {
			t.Fatalf("rejected code echoed: %s", got.body)
		}
		// Every rejection says the same thing, as a rejection of an unknown device does.
		var a, b struct{ Message string }
		_ = json.Unmarshal(got.body, &a)
		_ = json.Unmarshal(msg, &b)
		if a.Message != b.Message {
			t.Fatalf("rejections differ: %q vs %q", a.Message, b.Message)
		}
	}
	unknown := f.developerReceipt("sign_in", "sign-0003", "dev-"+strings.Repeat("0", 24), code, signInBody())
	got := f.want(f.do("ta-dev1", "POST", "/receipts", unknown, ""), 403, "FLEET_PRESENCE_REJECTED")
	if strings.Contains(string(got.body), code) {
		t.Fatalf("code echoed: %s", got.body)
	}

	// Another tenant's developer cannot use this tenant's device and code.
	f.want(f.do("tb-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0004", id, code, signInBody()), ""), 403, "FLEET_PRESENCE_REJECTED")

	// The right code works; the developer response carries no presence code.
	ok := f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0005", id, code, signInBody()), ""), 200, "")
	if strings.Contains(string(ok.body), "presence_code") || strings.Contains(string(ok.body), code) {
		t.Fatalf("developer response carries a presence code: %s", ok.body)
	}
	if res := decodeResult(t, ok); res.Outcome != fleet.OutcomeSignedIn || !res.Applied {
		t.Fatalf("%s", ok.body)
	}

	// An expired code is rejected.
	f.advance(fleet.PresenceTTL + time.Hour)
	f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0006", id, code, signInBody()), ""), 403, "FLEET_PRESENCE_REJECTED")
}

func TestFleetExchangeReceipts(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary", "early")
	id := f.enroll("ta-admin", 1, "canary")
	code := f.presence(f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")), ""), 200, ""))
	f.advance(time.Minute)
	dev1 := f.callers["ta-dev1"].identity.PrincipalID
	dev2 := f.callers["ta-dev2"].identity.PrincipalID
	seq := 0
	exchange := func(who, kind, request string) fleetResp {
		seq++
		f.advance(time.Second)
		member := "inference"
		if kind == "content_policy" {
			member = "content_policy"
		}
		return f.do(who, "POST", "/receipts", f.developerReceipt(kind, fmt.Sprintf("exch-%04d", seq), id, code, map[string]any{member: map[string]any{"request_id": request, "harness": "codex"}}), "")
	}

	// Sign-in is required first.
	f.want(exchange("ta-dev1", "inference", "req-a"), 409, "FLEET_SIGN_IN_REQUIRED")
	f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0001", id, code, signInBody()), ""), 200, "")
	// Another developer has not signed in on this device.
	f.want(exchange("ta-dev2", "inference", "req-a"), 409, "FLEET_SIGN_IN_REQUIRED")

	llm, mcp := usageledger.PlaneLLM, usageledger.PlaneMCP
	managed, reported := usageledger.SourceManaged, usageledger.SourceReported
	ok := usageledger.StatusOK
	f.ledgerRecord("ta", "l1", "req-ok", dev1, "eng", llm, managed, ok, nil)
	f.ledgerRecord("ta", "l2", "req-reported", dev1, "eng", llm, reported, ok, nil)
	f.ledgerRecord("ta", "l3", "req-mcp", dev1, "eng", mcp, managed, ok, nil)
	f.ledgerRecord("ta", "l4", "req-other", dev1, "other", llm, managed, ok, nil)
	f.ledgerRecord("ta", "l5", "req-denied", dev1, "eng", llm, managed, usageledger.StatusDenied, fleetDenySummary("p/h", "http", "request", 1, "blocked"))
	f.ledgerRecord("ta", "l6", "req-theirs", dev2, "eng", llm, managed, ok, nil)
	f.ledgerRecord("tb", "l7", "req-tenantb", dev1, "eng", llm, managed, ok, nil)

	cases := []struct {
		kind, request, outcome, reason string
	}{
		{"inference", "req-ok", fleet.OutcomeVerified, ""},
		{"inference", "req-reported", fleet.OutcomeUnverified, fleet.ReasonExchangeNotManaged},
		{"inference", "req-mcp", fleet.OutcomeUnverified, fleet.ReasonWrongPlane},
		{"inference", "req-other", fleet.OutcomeUnverified, fleet.ReasonWrongAccessPoint},
		{"inference", "req-denied", fleet.OutcomeUnverified, fleet.ReasonExchangeNotCompleted},
		{"inference", "req-missing", fleet.OutcomeUnverified, fleet.ReasonExchangeNotFound},
		{"inference", "req-theirs", fleet.OutcomeUnverified, fleet.ReasonExchangeNotFound},
		{"inference", "req-tenantb", fleet.OutcomeUnverified, fleet.ReasonExchangeNotFound},
		{"content_policy", "req-denied", fleet.OutcomeEnforced, ""},
		{"content_policy", "req-ok", fleet.OutcomeNotEnforced, fleet.ReasonPolicyNotEnforced},
		{"content_policy", "req-missing", fleet.OutcomeUnverified, fleet.ReasonExchangeNotFound},
	}
	for _, c := range cases {
		res := decodeResult(t, f.want(exchange("ta-dev1", c.kind, c.request), 200, ""))
		// A claim AIPlex cannot find never replaces ledger-backed evidence.
		wantApplied := c.reason != fleet.ReasonExchangeNotFound
		if res.Outcome != c.outcome || res.Reason != c.reason || res.Applied != wantApplied {
			t.Errorf("%s %s: %+v, want %s %s applied=%v", c.kind, c.request, res, c.outcome, c.reason, wantApplied)
		}
	}

	// A device that no rollout covers has no access point to check against.
	f.want(f.do("ta-admin", "PUT", "/devices/"+id, map[string]any{"ring": "broad", "os": "macos"}, rev(1)), 200, "")
	f.want(exchange("ta-dev1", "inference", "req-ok"), 409, "FLEET_DEVICE_NOT_IN_ROLLOUT")
	f.want(f.do("ta-admin", "PUT", "/devices/"+id, map[string]any{"ring": "canary", "os": "macos"}, rev(2)), 200, "")

	// With no usage ledger configured nothing is recorded.
	restore := f.variant(func(h *ConnectedHandler) { h.Ledger = nil })
	f.want(exchange("ta-dev1", "inference", "req-ok"), 503, "USAGE_LEDGER_UNAVAILABLE")
	restore()
}

func TestFleetConcurrentReceiptsOneDevice(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary", "early")
	f.enroll("ta-admin", 1, "canary")
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, err := f.doErr("ta-device1", "POST", "/receipts", f.filesReceipt(fmt.Sprintf("files-%04d", i), fleetDigest("a")), "")
			if err != nil || r.status != 200 {
				errs <- fmt.Sprintf("receipt %d: %v %d %s", i, err, r.status, r.body)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	// Successful responses alone cannot show that no writer lost a receipt.
	for i := range n {
		body := f.filesReceipt(fmt.Sprintf("files-%04d", i), fleetDigest("a"))
		got := f.want(f.do("ta-device1", "POST", "/receipts", body, ""), 200, "")
		if !decodeResult(t, got).Replayed {
			t.Fatalf("missing committed receipt %d", i)
		}
	}
}

func TestFleetReceiptContentionBound(t *testing.T) {
	for _, conflicts := range []int{19, 20} {
		t.Run(fmt.Sprintf("conflicts-%d", conflicts), func(t *testing.T) {
			f := newFleetFx(t)
			f.setup("canary", "early")
			f.enroll("ta-admin", 1, "canary")
			var attempts atomic.Int32
			f.hook().beforePut = func(rec resources.Record, _ uint64) error {
				if rec.Kind == fleet.KindEvidence {
					if attempts.Add(1) <= int32(conflicts) {
						return resources.ErrConflict
					}
				}
				return nil
			}
			body := f.filesReceipt("files-0001", fleetDigest("a"))
			got := f.do("ta-device1", "POST", "/receipts", body, "")
			if attempts.Load() != 20 {
				t.Fatalf("wanted 20 writes, got %d", attempts.Load())
			}
			if conflicts == 19 {
				f.want(got, 200, "")
			} else {
				f.want(got, 503, "FLEET_EVIDENCE_BUSY")
				if got.header.Get("Retry-After") != "1" {
					t.Fatal("missing retry guidance")
				}
			}
		})
	}
}
