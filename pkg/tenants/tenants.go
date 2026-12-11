// Package tenants models first-class tenant metadata for single- and
// multi-tenant AIPlex control-plane administration. Tenant identity on
// data-plane and tenant-scoped API calls is still derived exclusively from
// verified credentials. Operator-managed directory records supply posture
// metadata and the authoritative lifecycle state checked by Gate.
package tenants

import (
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// Kind is the resources.Store kind for tenant directory entries.
	Kind = "tenant"
	// PlatformNamespace is the reserved resources.Store partition holding
	// deployment-wide tenant directory records (managed only by deployment-scoped admins).
	PlatformNamespace = "__platform__"

	StatusActive    = "active"
	StatusSuspended = "suspended"

	IsolationShared          = "shared"
	IsolationDedicatedSchema = "dedicated-schema"
	IsolationDedicatedDB     = "dedicated-db"
)

var (
	idPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	domainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	tagKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// Spec is the persisted tenant directory specification.
type Spec struct {
	ID                  string            `json:"id"`
	DisplayName         string            `json:"display_name"`
	Description         string            `json:"description,omitempty"`
	Status              string            `json:"status"`
	IsolationTier       string            `json:"isolation_tier"`
	AllowedDomains      []string          `json:"allowed_domains,omitempty"`
	DefaultBudgetUSD    string            `json:"default_budget_usd,omitempty"`
	ContactEmail        string            `json:"contact_email,omitempty"`
	SelfServiceTopUpURL string            `json:"self_service_topup_url,omitempty"`
	Tags                map[string]string `json:"tags,omitempty"`
	CreatedAt           time.Time         `json:"created_at,omitempty"`
	UpdatedAt           time.Time         `json:"updated_at,omitempty"`
}

// ValidID reports whether id is a canonical tenant identity. Unlike Spec.Validate,
// it does not normalize whitespace or other caller-supplied values. Authentication
// adapters must validate an explicit identity before using it to select a tenant.
func ValidID(id string) bool {
	return idPattern.MatchString(id) && id != PlatformNamespace && !strings.HasPrefix(id, "__")
}

// Validate normalizes defaults and checks every field strictly.
func (s *Spec) Validate() error {
	if s == nil {
		return fmt.Errorf("tenant specification is required")
	}
	s.ID = strings.TrimSpace(s.ID)
	if !ValidID(s.ID) {
		return fmt.Errorf("tenant id must match [a-z0-9][a-z0-9._-]{0,62} and cannot start with __")
	}
	s.DisplayName = strings.TrimSpace(s.DisplayName)
	if s.DisplayName == "" {
		s.DisplayName = s.ID
	}
	if len(s.DisplayName) > 128 || hasControlChars(s.DisplayName) {
		return fmt.Errorf("display_name must be <= 128 characters without control characters")
	}
	if len(s.Description) > 1024 || hasControlChars(s.Description) {
		return fmt.Errorf("description must be <= 1024 characters without control characters")
	}
	if s.Status == "" {
		s.Status = StatusActive
	}
	if s.Status != StatusActive && s.Status != StatusSuspended {
		return fmt.Errorf("status must be %q or %q", StatusActive, StatusSuspended)
	}
	if s.IsolationTier == "" {
		s.IsolationTier = IsolationShared
	}
	switch s.IsolationTier {
	case IsolationShared, IsolationDedicatedSchema, IsolationDedicatedDB:
	default:
		return fmt.Errorf("isolation_tier must be one of %s, %s, %s", IsolationShared, IsolationDedicatedSchema, IsolationDedicatedDB)
	}
	domains, err := normalizeAllowedDomains(s.AllowedDomains)
	if err != nil {
		return err
	}
	s.AllowedDomains = domains

	if s.DefaultBudgetUSD != "" {
		s.DefaultBudgetUSD = strings.TrimSpace(s.DefaultBudgetUSD)
		rat, ok := new(big.Rat).SetString(s.DefaultBudgetUSD)
		if !ok || rat.Sign() <= 0 {
			return fmt.Errorf("default_budget_usd must be a positive decimal amount")
		}
	}
	if s.ContactEmail != "" {
		s.ContactEmail = strings.TrimSpace(s.ContactEmail)
		if len(s.ContactEmail) > 254 || !strings.Contains(s.ContactEmail, "@") || hasControlChars(s.ContactEmail) {
			return fmt.Errorf("invalid contact_email")
		}
	}
	if err := validateSelfServiceTopUpURL(s.SelfServiceTopUpURL); err != nil {
		return err
	}
	return validateTags(s.Tags)
}

func normalizeAllowedDomains(domains []string) ([]string, error) {
	if len(domains) > 32 {
		return nil, fmt.Errorf("allowed_domains may contain at most 32 domains")
	}
	seen := make(map[string]bool, len(domains))
	clean := make([]string, 0, len(domains))
	for _, d := range domains {
		norm := strings.ToLower(strings.TrimSpace(d))
		if !domainPattern.MatchString(norm) {
			return nil, fmt.Errorf("invalid domain %q", d)
		}
		if !seen[norm] {
			seen[norm] = true
			clean = append(clean, norm)
		}
	}
	return clean, nil
}

func validateTags(tags map[string]string) error {
	if len(tags) > 32 {
		return fmt.Errorf("tags may contain at most 32 entries")
	}
	for k, v := range tags {
		if !tagKeyPattern.MatchString(k) || len(v) > 256 || hasControlChars(v) {
			return fmt.Errorf("invalid tag %q", k)
		}
	}
	return nil
}

func validateSelfServiceTopUpURL(raw string) error {
	if raw == "" {
		return nil
	}
	if len(raw) > 512 || !utf8.ValidString(raw) {
		return fmt.Errorf("self_service_topup_url must be <= 512 valid UTF-8 bytes")
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return fmt.Errorf("self_service_topup_url must not contain control characters or whitespace")
		}
	}
	if strings.Contains(raw, "\\") {
		return fmt.Errorf("self_service_topup_url must be a valid http or https URL")
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return fmt.Errorf("self_service_topup_url must be a valid http or https URL without userinfo")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("self_service_topup_url scheme must be http or https")
	}
	return nil
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
