package aiplex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
)

// Shared resource ownership, grant, bundle, and trust types re-exported from domain packages.
type (
	ResourceOwner          = sharing.Owner
	ResourceVisibility     = sharing.Visibility
	ResourceVerb           = sharing.Verb
	ResourceSubjectKind    = sharing.SubjectKind
	ResourceGrant          = sharing.Grant
	ResourceLineageRef     = sharing.LineageRef
	ResourceProvenance     = sharing.Provenance
	SkillFile              = skillsplex.SkillFile
	SkillVersionSummary    = skillsplex.VersionSummary
	SkillVersion           = skillsplex.SkillVersion
	TrustSummary           = trust.Summary
	TrustAttestation       = trust.Attestation
	TrustQuarantine        = trust.QuarantineRecord
)

// SharedSkill combines SkillsPlex metadata with its digest-pinned trust summary.
type SharedSkill struct {
	skillsplex.Skill
	Version string       `json:"version,omitempty"`
	Digest  string       `json:"digest,omitempty"`
	Trust   TrustSummary `json:"trust"`
}

// SharedSkillPublishResult is returned when publishing a new immutable skill version.
type SharedSkillPublishResult struct {
	skillsplex.Skill
	Version          string        `json:"version,omitempty"`
	Digest           string        `json:"digest,omitempty"`
	PublishedVersion *SkillVersion `json:"published_version"`
	Trust            TrustSummary  `json:"trust"`
}

// SharedSkillBundle is the verified bundle payload returned by a managed skill pull.
type SharedSkillBundle struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Version     string             `json:"version"`
	Digest      string             `json:"digest"`
	Visibility  ResourceVisibility `json:"visibility,omitempty"`
	Owner       ResourceOwner      `json:"owner"`
	Provenance  ResourceProvenance `json:"provenance"`
	Trust       TrustSummary       `json:"trust"`
	RequestID   string             `json:"request_id"`
	Files       []SkillFile        `json:"files"`
}

// ListSharedSkillsOptions filters ListSharedSkills. When AccessPoint is set,
// discovery runs through GET /ap/{ap}/skills (applying the access point's
// MinSkillTrustTier and SkillRules).
type ListSharedSkillsOptions struct {
	AccessPoint   string
	Owner         string
	OwnerGroup    string
	CreatedByKind string
	Visibility    string
	MinTrustTier  string
	Query         string
	Tags          map[string]string
}

func (o ListSharedSkillsOptions) values() url.Values {
	q := url.Values{}
	for k, v := range map[string]string{
		"owner":           o.Owner,
		"owner_group":     o.OwnerGroup,
		"created_by_kind": o.CreatedByKind,
		"visibility":      o.Visibility,
		"min_trust_tier":  o.MinTrustTier,
		"q":               o.Query,
	} {
		if strings.TrimSpace(v) != "" {
			q.Set(k, strings.TrimSpace(v))
		}
	}
	for k, v := range o.Tags {
		if strings.TrimSpace(k) != "" {
			q.Set("tag."+strings.TrimSpace(k), v)
		}
	}
	return q
}

// ListSharedSkills lists shared skills visible to the caller.
func (c *Client) ListSharedSkills(ctx context.Context, opts ListSharedSkillsOptions) ([]SharedSkill, error) {
	basePath := "/api/v1/skills"
	if ap := strings.TrimSpace(opts.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		basePath = "/ap/" + url.PathEscape(ap) + "/skills"
	}
	var out struct {
		SharedSkills []SharedSkill `json:"shared_skills"`
	}
	if err := c.do(ctx, http.MethodGet, withQuery(basePath, opts.values()), nil, &out); err != nil {
		return nil, err
	}
	if out.SharedSkills == nil {
		return []SharedSkill{}, nil
	}
	return out.SharedSkills, nil
}

// CreateSharedSkillInput holds parameters for creating a shared skill.
type CreateSharedSkillInput struct {
	AccessPoint string             `json:"-"`
	ID          string             `json:"id"`
	Name        string             `json:"name,omitempty"`
	Description string             `json:"description,omitempty"`
	Tags        map[string]string  `json:"tags,omitempty"`
	Triggers    []string           `json:"triggers,omitempty"`
	Version     string             `json:"version,omitempty"`
	Notes       string             `json:"notes,omitempty"`
	Files       []SkillFile        `json:"files"`
	Owner       ResourceOwner      `json:"owner,omitempty"`
	Visibility  ResourceVisibility `json:"visibility,omitempty"`
	Grants      []ResourceGrant    `json:"grants,omitempty"`
}

// CreateSharedSkill creates a new shared skill and its initial bundle version.
func (c *Client) CreateSharedSkill(ctx context.Context, in CreateSharedSkillInput) (*SharedSkill, error) {
	if err := validateResourceID(in.ID); err != nil {
		return nil, inputErr("invalid skill ID")
	}
	path := "/api/v1/skills"
	if ap := strings.TrimSpace(in.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/skills"
	}
	var out SharedSkill
	if err := c.do(ctx, http.MethodPost, path, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetSharedSkill retrieves metadata, version history, and trust summary for one skill.
func (c *Client) GetSharedSkill(ctx context.Context, id, accessPoint string) (*SharedSkill, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid skill ID")
	}
	path := "/api/v1/skills/" + url.PathEscape(id)
	if ap := strings.TrimSpace(accessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/skills/" + url.PathEscape(id)
	}
	var out SharedSkill
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PublishSharedSkillVersionInput holds parameters for publishing a new immutable bundle version.
type PublishSharedSkillVersionInput struct {
	AccessPoint      string      `json:"-"`
	ExpectedRevision uint64      `json:"expected_revision,omitempty"`
	Version          string      `json:"version,omitempty"`
	Notes            string      `json:"notes,omitempty"`
	Description      *string     `json:"description,omitempty"`
	Files            []SkillFile `json:"files"`
}

// PublishSharedSkillVersion publishes a new immutable bundle version on an existing skill.
func (c *Client) PublishSharedSkillVersion(ctx context.Context, id string, in PublishSharedSkillVersionInput) (*SharedSkillPublishResult, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid skill ID")
	}
	path := "/api/v1/skills/" + url.PathEscape(id) + "/versions"
	if ap := strings.TrimSpace(in.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/skills/" + url.PathEscape(id) + "/versions"
	}
	var headers map[string]string
	if in.ExpectedRevision > 0 {
		headers = map[string]string{"If-Match": strconv.FormatUint(in.ExpectedRevision, 10)}
	}
	var out SharedSkillPublishResult
	if err := c.doWithHeaders(ctx, http.MethodPost, path, in, &out, headers); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetSkillBundleOptions configures a managed skill bundle fetch.
type GetSkillBundleOptions struct {
	AccessPoint string
	Version     string
	Digest      string
}

// GetSharedSkillBundle fetches a managed skill bundle (recording a managed skillsplex ledger entry).
func (c *Client) GetSharedSkillBundle(ctx context.Context, id string, opts GetSkillBundleOptions) (*SharedSkillBundle, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid skill ID")
	}
	q := url.Values{}
	if d := strings.TrimSpace(opts.Digest); d != "" {
		q.Set("digest", d)
	}
	var path string
	if ap := strings.TrimSpace(opts.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		if v := strings.TrimSpace(opts.Version); v != "" {
			q.Set("version", v)
		}
		path = withQuery("/ap/"+url.PathEscape(ap)+"/skills/"+url.PathEscape(id)+"/bundle", q)
	} else {
		ver := strings.TrimSpace(opts.Version)
		if ver == "" {
			ver = "latest"
		}
		if strings.ContainsAny(ver, "/%\\") {
			return nil, inputErr("invalid version selector")
		}
		path = withQuery("/api/v1/skills/"+url.PathEscape(id)+"/versions/"+url.PathEscape(ver), q)
	}
	var out SharedSkillBundle
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateSharesInput updates visibility, grants, and optional owner with optional CAS revision.
type UpdateSharesInput struct {
	AccessPoint      string             `json:"-"`
	ExpectedRevision uint64             `json:"expected_revision,omitempty"`
	Visibility       ResourceVisibility `json:"visibility,omitempty"`
	Grants           []ResourceGrant    `json:"grants"`
	Owner            *ResourceOwner     `json:"owner,omitempty"`
}

// UpdateSharedSkillShares updates sharing policy on a skill.
func (c *Client) UpdateSharedSkillShares(ctx context.Context, id string, in UpdateSharesInput) (*SharedSkill, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid skill ID")
	}
	path := "/api/v1/skills/" + url.PathEscape(id) + "/shares"
	if ap := strings.TrimSpace(in.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/skills/" + url.PathEscape(id) + "/shares"
	}
	if in.Grants == nil {
		in.Grants = []ResourceGrant{}
	}
	var headers map[string]string
	if in.ExpectedRevision > 0 {
		headers = map[string]string{"If-Match": strconv.FormatUint(in.ExpectedRevision, 10)}
	}
	var out SharedSkill
	if err := c.doWithHeaders(ctx, http.MethodPut, path, in, &out, headers); err != nil {
		return nil, err
	}
	return &out, nil
}

// ForkResourceInput holds parameters for forking a shared skill or shared agent.
type ForkResourceInput struct {
	AccessPoint    string             `json:"-"`
	NewID          string             `json:"new_id"`
	NewName        string             `json:"new_name,omitempty"`
	Description    string             `json:"description,omitempty"`
	Version        string             `json:"version,omitempty"`
	SourceVersion  string             `json:"source_version,omitempty"`
	InitialVersion string             `json:"initial_version,omitempty"`
	Owner          ResourceOwner      `json:"owner,omitempty"`
	Visibility     ResourceVisibility `json:"visibility,omitempty"`
	Grants         []ResourceGrant    `json:"grants,omitempty"`
}

// ForkSharedSkill clones an authorized skill version into caller's ownership with provenance.forked_from.
func (c *Client) ForkSharedSkill(ctx context.Context, sourceID string, in ForkResourceInput) (*SharedSkill, error) {
	if err := validateResourceID(sourceID); err != nil {
		return nil, inputErr("invalid source skill ID")
	}
	if err := validateResourceID(in.NewID); err != nil {
		return nil, inputErr("invalid new skill ID")
	}
	path := "/api/v1/skills/" + url.PathEscape(sourceID) + "/fork"
	if ap := strings.TrimSpace(in.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/skills/" + url.PathEscape(sourceID) + "/fork"
	}
	var out SharedSkill
	if err := c.do(ctx, http.MethodPost, path, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TrustTargetQuery selects an optional version or digest when reading or revoking trust state.
type TrustTargetQuery struct {
	AccessPoint string
	Version     string
	Digest      string
}

func (q TrustTargetQuery) values() url.Values {
	v := url.Values{}
	if strings.TrimSpace(q.Version) != "" {
		v.Set("version", strings.TrimSpace(q.Version))
	}
	if strings.TrimSpace(q.Digest) != "" {
		v.Set("digest", strings.TrimSpace(q.Digest))
	}
	return v
}

// GetSharedSkillTrust returns the earned trust summary for a skill (latest or a pinned version/digest).
func (c *Client) GetSharedSkillTrust(ctx context.Context, id string, q TrustTargetQuery) (*TrustSummary, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid skill ID")
	}
	path := "/api/v1/skills/" + url.PathEscape(id) + "/trust"
	if ap := strings.TrimSpace(q.AccessPoint); ap != "" {
		if err := validateResourceID(ap); err != nil {
			return nil, inputErr("invalid access point ID")
		}
		path = "/ap/" + url.PathEscape(ap) + "/skills/" + url.PathEscape(id) + "/trust"
	}
	var out TrustSummary
	if err := c.do(ctx, http.MethodGet, withQuery(path, q.values()), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TrustGovernanceInput configures attestation or quarantine mutations.
type TrustGovernanceInput struct {
	Version     string `json:"version,omitempty"`
	Digest      string `json:"digest,omitempty"`
	Notes       string `json:"notes,omitempty"`
	Reason      string `json:"reason,omitempty"`
	AllVersions bool   `json:"all_versions,omitempty"`
}

// TrustAttestationResult pairs an operator attestation with the updated trust summary.
type TrustAttestationResult struct {
	Attestation TrustAttestation `json:"attestation"`
	Trust       TrustSummary     `json:"trust"`
}

// TrustQuarantineResult pairs a quarantine record with the updated trust summary.
type TrustQuarantineResult struct {
	Quarantine TrustQuarantine `json:"quarantine"`
	Trust      TrustSummary    `json:"trust"`
}

// AttestSharedSkill records an administrator attestation for a skill version/digest.
func (c *Client) AttestSharedSkill(ctx context.Context, id string, in TrustGovernanceInput) (*TrustAttestationResult, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid skill ID")
	}
	var out TrustAttestationResult
	if err := c.do(ctx, http.MethodPost, "/api/v1/skills/"+url.PathEscape(id)+"/attest", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeSharedSkillAttestation removes an attestation from a skill version/digest.
func (c *Client) RevokeSharedSkillAttestation(ctx context.Context, id string, q TrustTargetQuery) (*TrustSummary, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid skill ID")
	}
	var out struct {
		Trust TrustSummary `json:"trust"`
	}
	if err := c.do(ctx, http.MethodDelete, withQuery("/api/v1/skills/"+url.PathEscape(id)+"/attest", q.values()), nil, &out); err != nil {
		return nil, err
	}
	return &out.Trust, nil
}

// QuarantineSharedSkill places a skill version/digest (or all versions) into operator quarantine.
func (c *Client) QuarantineSharedSkill(ctx context.Context, id string, in TrustGovernanceInput) (*TrustQuarantineResult, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid skill ID")
	}
	var out TrustQuarantineResult
	if err := c.do(ctx, http.MethodPost, "/api/v1/skills/"+url.PathEscape(id)+"/quarantine", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ClearSharedSkillQuarantine clears manual or automatic quarantine on a skill.
func (c *Client) ClearSharedSkillQuarantine(ctx context.Context, id string, in TrustGovernanceInput) (*TrustQuarantineResult, error) {
	if err := validateResourceID(id); err != nil {
		return nil, inputErr("invalid skill ID")
	}
	q := url.Values{}
	if in.Version != "" {
		q.Set("version", in.Version)
	}
	if in.Digest != "" {
		q.Set("digest", in.Digest)
	}
	if in.AllVersions {
		q.Set("all_versions", "true")
	}
	var out TrustQuarantineResult
	if err := c.do(ctx, http.MethodDelete, withQuery("/api/v1/skills/"+url.PathEscape(id)+"/quarantine", q), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
