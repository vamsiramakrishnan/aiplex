package elevation

import (
	"fmt"
	"strings"
	"time"
)

func sanitizeHeaderQuoted(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// BuildWWWAuthenticateHeader constructs an RFC 9470-compatible Bearer challenge
// header advertising the pending elevation request and optional approval URL.
func BuildWWWAuthenticateHeader(req Request, approvalURL string) string {
	parts := []string{
		`realm="aiplex"`,
		`error="insufficient_approval"`,
		fmt.Sprintf(`elevation_id="%s"`, sanitizeHeaderQuoted(req.ID)),
	}
	if req.PolicyID != "" {
		parts = append(parts, fmt.Sprintf(`policy_id="%s"`, sanitizeHeaderQuoted(req.PolicyID)))
	}
	if req.RuleID != "" {
		parts = append(parts, fmt.Sprintf(`rule_id="%s"`, sanitizeHeaderQuoted(req.RuleID)))
	}
	if !req.ExpiresAt.IsZero() {
		parts = append(parts, fmt.Sprintf(`expires_at="%s"`, sanitizeHeaderQuoted(req.ExpiresAt.UTC().Format(time.RFC3339))))
	}
	if cleanURL := sanitizeHeaderQuoted(strings.TrimSpace(approvalURL)); cleanURL != "" {
		parts = append(parts, fmt.Sprintf(`approval_url="%s"`, cleanURL))
	}
	return "Bearer " + strings.Join(parts, ", ")
}
