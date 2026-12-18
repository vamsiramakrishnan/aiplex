package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestFleetRefusalsHaveHintsAndExitCodes(t *testing.T) {
	cases := []struct {
		code    string
		status  int
		exit    int
		hint    string
		details map[string]any
	}{
		{"FLEET_DEVICE_NOT_ENROLLED", 403, 3, "Ask an administrator to enroll this device: aiplex fleet devices enroll --agent <agent> --binding <binding> --ring <ring> --os <os>", map[string]any{"principal_id": "p-1"}},
		{"FLEET_DEVICE_CREDENTIAL_REQUIRED", 403, 3, "verified credential of the agent identity binding the device was enrolled with", nil},
		{"FLEET_DEVICE_BINDING_MISMATCH", 403, 3, "not the one this device was enrolled with", nil},
		{"FLEET_BINDING_NOT_FOUND", 400, 2, "aiplex agents identity list <agent>", nil},
		{"FLEET_BINDING_DISABLED", 409, 5, "binding is disabled", nil},
		{"FLEET_BINDING_UNSUITABLE", 409, 5, "does not name one workload principal", nil},
		{"FLEET_RING_RETIRED", 409, 5, "bring this one back with: aiplex fleet rings reinstate canary", map[string]any{"ring": "canary"}},
		{"FLEET_RING_RETIRED", 409, 5, "left a rollout preparing on this ring, it still holds its claims", map[string]any{"ring": "canary"}},
		{"FLEET_RING_NOT_RETIRED", 409, 5, "Run: aiplex fleet rings retire canary", map[string]any{"ring": "canary"}},
		{"FLEET_ROLLOUT_EXISTS", 409, 5, "(it is paused)", map[string]any{"state": "paused"}},
		{"FLEET_ROLLOUT_PREPARING", 409, 5, "Repeat the same create to finish it: aiplex fleet rollouts create <id>", nil},
		{"FLEET_ROLLOUT_INTERRUPTED", 409, 5, "Repeat the same create to resume it", map[string]any{"rollout": "q1"}},
		{"FLEET_CONTENT_POLICY_UNKNOWN", 409, 5, "not the hook policy's current revision", map[string]any{"reason": "revision_mismatch"}},
		{"FLEET_CONTENT_POLICY_UNKNOWN", 409, 5, "names a hook policy that is not stored", map[string]any{"reason": "policy_not_found"}},
		{"FLEET_CONTENT_POLICY_UNKNOWN", 409, 5, "is not in the stored hook policy", map[string]any{"reason": "hook_not_found"}},
		{"FLEET_CONTENT_POLICY_UNKNOWN", 409, 5, "does not run on the named phase", map[string]any{"reason": "phase_not_configured"}},
		{"FLEET_CONTENT_POLICY_UNKNOWN", 409, 5, "Nothing new was created. If an earlier attempt left this rollout preparing, it still holds its ring claims", map[string]any{"reason": "revision_mismatch"}},
		{"FLEET_DEVICE_MISMATCH", 403, 3, "this device's own token file", nil},
		{"FLEET_DEVELOPER_CREDENTIAL_REQUIRED", 403, 3, "aiplex login", nil},
		{"FLEET_PRESENCE_REJECTED", 403, 3, "Run the device report again, then retry: the presence code expires after seven days.", nil},
		{"FLEET_SIGN_IN_REQUIRED", 409, 5, "Run aiplex fleet report sign-in first.", nil},
		{"FLEET_DEVICE_NOT_IN_ROLLOUT", 409, 5, "No active fleet rollout covers this device's ring and operating system", nil},
		{"FLEET_RECEIPT_CONFLICT", 409, 5, "each run makes a new receipt ID", nil},
		{"FLEET_RECEIPT_INVALID", 400, 2, "Field: files/stage", map[string]any{"field": "files/stage"}},
		{"FLEET_RECEIPT_CLOCK_SKEW", 400, 2, "more than five minutes ahead", nil},
		{"FLEET_RECEIPT_TOO_OLD", 400, 2, "more than 30 days old", nil},
		{"FLEET_EVIDENCE_BUSY", 503, 1, "Run the report again in a moment.", nil},
		{"USAGE_LEDGER_UNAVAILABLE", 503, 1, "Nothing was recorded.", nil},
		{"FLEET_DEVICE_ALREADY_ENROLLED", 409, 5, "one binding is one device", nil},
		{"FLEET_ROLLOUT_IMMUTABLE", 409, 5, "Create a new rollout for a new bundle.", nil},
		{"FLEET_ROLLOUT_OVERLAP", 409, 5, "Complete or roll back the other rollout first.", nil},
		{"FLEET_ROLLOUT_ACTIVE", 409, 5, "Only a preparing, completed or rolled-back rollout can be deleted", nil},
		{"FLEET_RING_IN_USE", 409, 5, "in any state (completed and rolled-back ones included)", nil},
		{"FLEET_TRANSITION_INVALID", 409, 5, "current state", nil},
		{"FLEET_GATE_UNMET", 409, 5, "--override-gate", nil},
		{"FLEET_ROLLBACK_UNAVAILABLE", 409, 5, "previous_digest", nil},
		{"FLEET_DECISION_INVALID", 400, 2, "Give --reason", nil},
		{"FLEET_UNAVAILABLE", 503, 1, "check with get before running it again", nil},
	}
	for _, c := range cases {
		t.Run(c.code+"/"+fmt.Sprint(c.details), func(t *testing.T) {
			apiErr := &aiplex.Error{Code: c.code, Message: "refused " + c.code, StatusCode: c.status, Details: c.details}
			var out bytes.Buffer
			got := reportError(&out, nil, nil, apiErr)
			if !strings.Contains(out.String(), "("+c.code+")") {
				t.Fatalf("message does not end with the code (%s):\n%s", c.code, out.String())
			}
			if got != c.exit || !strings.Contains(out.String(), c.hint) || (c.code != "FLEET_DEVICE_NOT_ENROLLED" && !strings.Contains(out.String(), "refused "+c.code)) {
				t.Fatalf("exit %d, want %d:\n%s", got, c.exit, out.String())
			}
		})
	}
}

func TestFleetBusyRefusalNamesTheRetryInterval(t *testing.T) {
	apiErr := &aiplex.Error{Code: "FLEET_EVIDENCE_BUSY", Message: "busy", StatusCode: 503, RetryAfter: 3e9}
	var out bytes.Buffer
	if code := reportError(&out, nil, nil, apiErr); code != 1 || !strings.Contains(out.String(), "Retry after 3s.") {
		t.Fatalf("%d:\n%s", code, out.String())
	}
}

func TestFleetUnknownCodesAndRevisionCodesStayOnTheExistingPath(t *testing.T) {
	for _, c := range []struct {
		code   string
		status int
		exit   int
	}{{"REVISION_CONFLICT", 409, 5}, {"REVISION_REQUIRED", 428, 5}, {"INVALID_SPEC", 400, 2}, {"FLEET_SOMETHING_NEW", 409, 5}} {
		var out bytes.Buffer
		apiErr := &aiplex.Error{Code: c.code, Message: "m", StatusCode: c.status}
		if got := reportError(&out, nil, nil, apiErr); got != c.exit {
			t.Errorf("%s: exit %d, want %d:\n%s", c.code, got, c.exit, out.String())
		}
	}
	if ce := explainFleet(nil, nil, &aiplex.Error{Code: "REVISION_CONFLICT", StatusCode: 409}, func(m string) string { return m }); ce != nil {
		t.Fatal("REVISION_CONFLICT must not be explained by the fleet branch")
	}
}

// mdm verify-user keeps its output after its comparison moved into a function
// the fleet sign-in report shares.
func TestMDMVerifyUserOutputIsUnchanged(t *testing.T) {
	dir := fleetDeviceEnv(t)
	managed := `{"current_context":"corp","contexts":{"corp":{"name":"corp","url":"https://managed.example.com"}}}`
	if err := os.WriteFile(filepath.Join(dir, "enterprise.json"), []byte(managed), 0o600); err != nil {
		t.Fatal(err)
	}
	enrollment, _ := localEnrollment(managed)
	raw, _ := json.Marshal(enrollment)
	out, code := runFleet(t, string(raw), "mdm", "verify-user", "--bundle", "-")
	want := "Enterprise context corp matches installed profile: true\nActive context and URL match: true (context corp)\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d\n%q\nwant %q", code, out, want)
	}
	out, code = runFleet(t, string(raw), "mdm", "verify-user", "--bundle", "-", "--output", "json")
	if code != 0 || !strings.Contains(out, `"expected_context": "corp"`) || !strings.Contains(out, `"url_source": "context corp"`) {
		t.Fatalf("exit %d\n%s", code, out)
	}
}
