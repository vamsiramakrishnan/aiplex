package apiserver

import (
	"encoding/json"
	"testing"
)

func pinsRequiredFromWhoami(t *testing.T, s *authzServer) any {
	t.Helper()
	rec := s.do(t, "GET", "/api/v1/iam/whoami", string(callerAdmin), "")
	if rec.Code != 200 {
		t.Fatalf("whoami: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Platform map[string]any `json:"platform"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	got, present := body.Platform["role_binding_pins_required"]
	if !present {
		t.Fatalf("posture lacks role_binding_pins_required: %v", body.Platform)
	}
	return got
}

// The platform posture reports the same rule the validator applies when it
// matches group role bindings, read after federation is attached.
func TestWhoamiPostureReportsRoleBindingPinsRequired(t *testing.T) {
	if got := pinsRequiredFromWhoami(t, newAuthzServer(t)); got != false {
		t.Fatalf("one source, no federation: role_binding_pins_required = %v, want false", got)
	}
	t.Setenv("AIPLEX_USER_FEDERATION", "enabled")
	if got := pinsRequiredFromWhoami(t, newAuthzServer(t)); got != true {
		t.Fatalf("user federation enabled: role_binding_pins_required = %v, want true", got)
	}
}
