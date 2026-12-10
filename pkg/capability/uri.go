// Package capability defines canonical aiplex:// resource capability URIs
// across all governed control- and data-plane resource planes.
package capability

import (
	"errors"
	"fmt"
	"strings"
)

const (
	// Scheme is the URI scheme for canonical AIPlex capability URIs.
	Scheme = "aiplex"

	// MaxURILength bounds the serialized length of a canonical capability URI.
	MaxURILength = 512

	PlaneModel       = "model"
	PlaneTool        = "tool"
	PlaneSkill       = "skill"
	PlaneAgent       = "agent"
	PlaneMemory      = "memory"
	PlaneAccessPoint = "access-point"
	PlaneBudget      = "budget"
	PlanePolicy      = "policy"
	PlaneRun         = "run"
	PlaneWorkspace   = "workspace"
	PlaneApproval    = "approval"
	PlaneAlert       = "alert"
	PlaneDeployment  = "deployment"
	PlaneDelegation  = "delegation"
	PlaneClient      = "client"
)

// ErrInvalidURI indicates a malformed or disallowed capability URI.
var ErrInvalidURI = errors.New("invalid capability URI")

var supportedPlanes = map[string]struct{}{
	PlaneModel:       {},
	PlaneTool:        {},
	PlaneSkill:       {},
	PlaneAgent:       {},
	PlaneMemory:      {},
	PlaneAccessPoint: {},
	PlaneBudget:      {},
	PlanePolicy:      {},
	PlaneRun:         {},
	PlaneWorkspace:   {},
	PlaneApproval:    {},
	PlaneAlert:       {},
	PlaneDeployment:  {},
	PlaneDelegation:  {},
	PlaneClient:      {},
}

var orderedPlanes = []string{
	PlaneModel,
	PlaneTool,
	PlaneSkill,
	PlaneAgent,
	PlaneMemory,
	PlaneAccessPoint,
	PlaneBudget,
	PlanePolicy,
	PlaneRun,
	PlaneWorkspace,
	PlaneApproval,
	PlaneAlert,
	PlaneDeployment,
	PlaneDelegation,
	PlaneClient,
}

// URI represents a parsed canonical capability URI of the form
// aiplex://<tenant>/<plane>/<id>[/<subresource>][@<version>].
type URI struct {
	Tenant      string `json:"tenant"`
	Plane       string `json:"plane"`
	ID          string `json:"id"`
	Subresource string `json:"subresource,omitempty"`
	Version     string `json:"version,omitempty"`
}

// SupportedPlanes returns the supported capability URI planes in canonical order.
func SupportedPlanes() []string {
	out := make([]string, len(orderedPlanes))
	copy(out, orderedPlanes)
	return out
}

// IsValidPlane reports whether plane is one of the supported capability planes.
func IsValidPlane(plane string) bool {
	_, ok := supportedPlanes[plane]
	return ok
}

// ForModel constructs a model capability URI.
func ForModel(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneModel, ID: id}
}

// ForTool constructs a tool capability URI.
func ForTool(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneTool, ID: id}
}

// ForSkill constructs a skill capability URI.
func ForSkill(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneSkill, ID: id}
}

// ForAgent constructs an agent capability URI.
func ForAgent(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneAgent, ID: id}
}

// ForMemory constructs a memory capability URI.
func ForMemory(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneMemory, ID: id}
}

// ForAccessPoint constructs an access-point capability URI.
func ForAccessPoint(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneAccessPoint, ID: id}
}

// ForBudget constructs a budget capability URI.
func ForBudget(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneBudget, ID: id}
}

// ForPolicy constructs a policy capability URI.
func ForPolicy(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlanePolicy, ID: id}
}

// ForRun constructs an execution run capability URI.
func ForRun(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneRun, ID: id}
}

// ForWorkspace constructs a workspace capability URI.
func ForWorkspace(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneWorkspace, ID: id}
}

// ForApproval constructs a step-up approval capability URI.
func ForApproval(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneApproval, ID: id}
}

// ForAlert constructs an alert webhook capability URI.
func ForAlert(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneAlert, ID: id}
}

// ForDeployment constructs a deployment plan/intent capability URI.
func ForDeployment(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneDeployment, ID: id}
}

// ForDelegation constructs a delegation capability URI.
func ForDelegation(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneDelegation, ID: id}
}

// ForClient constructs a ClientPlex registration capability URI.
func ForClient(tenant, id string) URI {
	return URI{Tenant: tenant, Plane: PlaneClient, ID: id}
}

// WithSubresource returns a copy of u with Subresource set.
func (u URI) WithSubresource(subresource string) URI {
	u.Subresource = subresource
	return u
}

// WithVersion returns a copy of u with Version set.
func (u URI) WithVersion(version string) URI {
	u.Version = version
	return u
}

// FormatCanonical formats a canonical capability URI for (tenant, plane, id),
// returning "" if any component is invalid.
func FormatCanonical(tenant, plane, id string) string {
	return URI{Tenant: tenant, Plane: plane, ID: id}.String()
}

// Canonical validates u and returns its canonical string representation.
func (u URI) Canonical() (string, error) {
	if err := u.Validate(); err != nil {
		return "", err
	}
	return u.formatUnchecked(), nil
}

// String formats u in canonical form, returning "" if u is invalid.
func (u URI) String() string {
	s, err := u.Canonical()
	if err != nil {
		return ""
	}
	return s
}

func (u URI) formatUnchecked() string {
	var b strings.Builder
	b.Grow(len(Scheme) + 3 + len(u.Tenant) + 1 + len(u.Plane) + 1 + len(u.ID) + len(u.Subresource) + len(u.Version) + 2)
	b.WriteString(Scheme)
	b.WriteString("://")
	b.WriteString(u.Tenant)
	b.WriteByte('/')
	b.WriteString(u.Plane)
	b.WriteByte('/')
	b.WriteString(u.ID)
	if u.Subresource != "" {
		b.WriteByte('/')
		b.WriteString(u.Subresource)
	}
	if u.Version != "" {
		b.WriteByte('@')
		b.WriteString(u.Version)
	}
	return b.String()
}

// Validate enforces strict canonical capability URI invariants.
func (u URI) Validate() error {
	if err := validateSegment("tenant", u.Tenant, false); err != nil {
		return err
	}
	if !IsValidPlane(u.Plane) {
		return fmt.Errorf("%w: unsupported plane %q", ErrInvalidURI, u.Plane)
	}
	if err := validateSegment("id", u.ID, true); err != nil {
		return err
	}
	if u.Subresource != "" {
		parts := strings.Split(u.Subresource, "/")
		for _, part := range parts {
			if err := validateSegment("subresource", part, true); err != nil {
				return err
			}
		}
	}
	if u.Version != "" {
		if err := validateVersion(u.Version); err != nil {
			return err
		}
	}
	if formatted := u.formatUnchecked(); len(formatted) > MaxURILength {
		return fmt.Errorf("%w: URI exceeds maximum length %d", ErrInvalidURI, MaxURILength)
	}
	return nil
}

// Parse strictly parses a canonical capability URI string into a URI struct.
func Parse(raw string) (URI, error) {
	if raw == "" {
		return URI{}, fmt.Errorf("%w: empty URI", ErrInvalidURI)
	}
	if len(raw) > MaxURILength {
		return URI{}, fmt.Errorf("%w: URI exceeds maximum length %d", ErrInvalidURI, MaxURILength)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] >= 0x7f {
			return URI{}, fmt.Errorf("%w: whitespace or control characters are not allowed", ErrInvalidURI)
		}
	}
	const prefix = Scheme + "://"
	if !strings.HasPrefix(raw, prefix) {
		return URI{}, fmt.Errorf("%w: scheme must be %s://", ErrInvalidURI, Scheme)
	}
	rest := raw[len(prefix):]
	if rest == "" {
		return URI{}, fmt.Errorf("%w: missing tenant, plane, and id", ErrInvalidURI)
	}

	var version string
	if atIdx := strings.IndexByte(rest, '@'); atIdx >= 0 {
		version = rest[atIdx+1:]
		rest = rest[:atIdx]
		if version == "" {
			return URI{}, fmt.Errorf("%w: empty version after '@'", ErrInvalidURI)
		}
		if strings.ContainsRune(version, '@') {
			return URI{}, fmt.Errorf("%w: multiple '@' delimiters", ErrInvalidURI)
		}
		if strings.ContainsRune(version, '/') {
			return URI{}, fmt.Errorf("%w: version must not contain '/'", ErrInvalidURI)
		}
	}

	parts := strings.Split(rest, "/")
	if len(parts) < 3 {
		return URI{}, fmt.Errorf("%w: expected aiplex://<tenant>/<plane>/<id>", ErrInvalidURI)
	}
	for _, p := range parts {
		if p == "" {
			return URI{}, fmt.Errorf("%w: empty segment", ErrInvalidURI)
		}
	}

	u := URI{
		Tenant:  parts[0],
		Plane:   parts[1],
		ID:      parts[2],
		Version: version,
	}
	if len(parts) > 3 {
		u.Subresource = strings.Join(parts[3:], "/")
	}
	if err := u.Validate(); err != nil {
		return URI{}, err
	}
	return u, nil
}

func validateSegment(field, value string, allowColon bool) error {
	if value == "" {
		return fmt.Errorf("%w: empty %s segment", ErrInvalidURI, field)
	}
	if value == "." || value == ".." || strings.Contains(value, "..") {
		return fmt.Errorf("%w: invalid %s segment %q", ErrInvalidURI, field, value)
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c <= 0x20 || c >= 0x7f {
			return fmt.Errorf("%w: %s contains whitespace or control character", ErrInvalidURI, field)
		}
		if isAlphaNum(c) || c == '.' || c == '_' || c == '-' || (allowColon && c == ':') {
			continue
		}
		return fmt.Errorf("%w: invalid character %q in %s", ErrInvalidURI, c, field)
	}
	return nil
}

func validateVersion(version string) error {
	if version == "" {
		return fmt.Errorf("%w: empty version", ErrInvalidURI)
	}
	if version == "." || version == ".." || strings.Contains(version, "..") {
		return fmt.Errorf("%w: invalid version %q", ErrInvalidURI, version)
	}
	for i := 0; i < len(version); i++ {
		c := version[i]
		if c <= 0x20 || c >= 0x7f {
			return fmt.Errorf("%w: version contains whitespace or control character", ErrInvalidURI)
		}
		if isAlphaNum(c) || c == '.' || c == '_' || c == '-' || c == ':' || c == '+' {
			continue
		}
		return fmt.Errorf("%w: invalid character %q in version", ErrInvalidURI, c)
	}
	return nil
}

func isAlphaNum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}
