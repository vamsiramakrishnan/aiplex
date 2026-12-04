package auth

import (
	"net/http"
	"testing"
)

type pinsStubFederation struct{}

func (pinsStubFederation) VerifyFederated(*http.Request, string) (map[string]any, string, error) {
	return nil, "", nil
}

func TestRoleBindingPinsRequired(t *testing.T) {
	cases := []struct {
		name string
		v    *WIFValidator
		want bool
	}{
		{"nil validator", nil, false},
		{"no sources, no federation", &WIFValidator{}, false},
		{"one source, no federation", &WIFValidator{sources: make([]IdentitySource, 1)}, false},
		{"two sources", &WIFValidator{sources: make([]IdentitySource, 2)}, true},
		{"federation only", (&WIFValidator{}).WithFederation(pinsStubFederation{}), true},
		{"one source and federation", (&WIFValidator{sources: make([]IdentitySource, 1)}).WithFederation(pinsStubFederation{}), true},
	}
	for _, tc := range cases {
		if got := tc.v.RoleBindingPinsRequired(); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
	// Federation attached after construction is reflected at call time.
	v := &WIFValidator{}
	if v.RoleBindingPinsRequired() {
		t.Fatal("pins required before federation")
	}
	v.WithFederation(pinsStubFederation{})
	if !v.RoleBindingPinsRequired() {
		t.Fatal("pins not required after federation attached")
	}
}
