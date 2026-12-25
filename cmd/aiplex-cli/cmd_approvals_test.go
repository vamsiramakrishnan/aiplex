package main

import (
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// An approver reads why a request waits. For a batch the text names its models.
func TestApprovalDetailShowsTheJustification(t *testing.T) {
	for justification, lines := range map[string]int{"models big, small: costly": 1, "": 0} {
		var out strings.Builder
		renderApprovalDetail(&out, &aiplex.ApprovalRequest{ID: "elev_1", Justification: justification})
		if got := out.String(); strings.Count(got, "Justification:") != lines || !strings.Contains(got, justification) {
			t.Errorf("with the justification %q:\n%s", justification, got)
		}
	}
}
