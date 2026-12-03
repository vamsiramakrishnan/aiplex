package skillsplex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

// VersionSummary summarizes one immutable published version on Skill metadata.
type VersionSummary struct {
	Version     string    `json:"version"`
	Digest      string    `json:"digest"`
	SizeBytes   int64     `json:"size_bytes"`
	FileCount   int       `json:"file_count"`
	PublishedBy string    `json:"published_by,omitempty"`
	PublishedAt time.Time `json:"published_at"`
	Notes       string    `json:"notes,omitempty"`
}

// Skill is the tenant-scoped mutable metadata record (KindSkill = "skill").
type Skill struct {
	ID            string             `json:"id"`
	TenantID      string             `json:"tenant_id"`
	Name          string             `json:"name"`
	Description   string             `json:"description,omitempty"`
	Tags          map[string]string  `json:"tags,omitempty"`
	Owner         sharing.Owner      `json:"owner"`
	Visibility    sharing.Visibility `json:"visibility"`
	Grants        []sharing.Grant    `json:"grants,omitempty"`
	Provenance    sharing.Provenance `json:"provenance"`
	LatestVersion string             `json:"latest_version"`
	LatestDigest  string             `json:"latest_digest"`
	Versions      []VersionSummary   `json:"versions,omitempty"`
	Revision      uint64             `json:"revision"`
	UpdatedAt     time.Time          `json:"updated_at"`
}

// Clone returns a deep copy of Skill.
func (s *Skill) Clone() *Skill {
	if s == nil {
		return nil
	}
	cp := *s
	cp.Grants = sharing.CloneGrants(s.Grants)
	cp.Provenance = s.Provenance.Clone()
	cp.Versions = append([]VersionSummary(nil), s.Versions...)
	if len(s.Tags) > 0 {
		cp.Tags = make(map[string]string, len(s.Tags))
		for k, v := range s.Tags {
			cp.Tags[k] = v
		}
	}
	return &cp
}

// SkillVersion is one immutable published bundle version (KindSkillVersion = "skill-version").
type SkillVersion struct {
	SkillID    string             `json:"skill_id"`
	TenantID   string             `json:"tenant_id"`
	Version    string             `json:"version"`
	Digest     string             `json:"digest"`
	Files      []SkillFile        `json:"files"`
	SizeBytes  int64              `json:"size_bytes"`
	Notes      string             `json:"notes,omitempty"`
	Provenance sharing.Provenance `json:"provenance"`
	Revision   uint64             `json:"revision"`
}

// Clone returns a deep copy of SkillVersion.
func (v *SkillVersion) Clone() *SkillVersion {
	if v == nil {
		return nil
	}
	cp := *v
	cp.Files = append([]SkillFile(nil), v.Files...)
	cp.Provenance = v.Provenance.Clone()
	return &cp
}

type storedSkillVersion struct {
	SkillID         string             `json:"skill_id"`
	TenantID        string             `json:"tenant_id"`
	Version         string             `json:"version"`
	Digest          string             `json:"digest"`
	Files           []SkillFile        `json:"files,omitempty"`
	CompressedFiles string             `json:"compressed_files,omitempty"`
	SizeBytes       int64              `json:"size_bytes"`
	Notes           string             `json:"notes,omitempty"`
	Provenance      sharing.Provenance `json:"provenance"`
}

// TierLookup resolves the earned trust tier for (skillID, digest).
// When nil, all versions default to "unverified". If it returns an error,
// authorization fails closed.
type TierLookup func(ctx context.Context, skillID, digest string) (string, error)

// CreateInput holds parameters for creating a new skill and its initial version.
type CreateInput struct {
	ID          string             `json:"id"`
	Name        string             `json:"name,omitempty"`
	Description string             `json:"description,omitempty"`
	Tags        map[string]string  `json:"tags,omitempty"`
	Version     string             `json:"version,omitempty"`
	Notes       string             `json:"notes,omitempty"`
	Files       []SkillFile        `json:"files"`
	Owner       sharing.Owner      `json:"owner,omitempty"`
	Visibility  sharing.Visibility `json:"visibility,omitempty"`
	Grants      []sharing.Grant    `json:"grants,omitempty"`
}

// PublishVersionInput holds parameters for publishing a new immutable bundle version.
type PublishVersionInput struct {
	Version          string      `json:"version,omitempty"`
	Notes            string      `json:"notes,omitempty"`
	Files            []SkillFile `json:"files"`
	Description      *string     `json:"description,omitempty"`
	ExpectedRevision uint64      `json:"expected_revision,omitempty"`
}

// ListFilter narrows ListVisible results within a tenant.
type ListFilter struct {
	OwnerPrincipalID string
	OwnerGroup       string
	Visibility       sharing.Visibility
	Tags             map[string]string
	Query            string
}

// ForkInput holds parameters for cloning an existing skill version into a new skill owned by caller.
type ForkInput struct {
	NewID          string             `json:"new_id"`
	NewName        string             `json:"new_name,omitempty"`
	Description    string             `json:"description,omitempty"`
	SourceVersion  string             `json:"source_version,omitempty"`
	InitialVersion string             `json:"initial_version,omitempty"`
	Owner          sharing.Owner      `json:"owner,omitempty"`
	Visibility     sharing.Visibility `json:"visibility,omitempty"`
	Grants         []sharing.Grant    `json:"grants,omitempty"`
}

// Option configures a Service.
type Option func(*Service)

// WithClock overrides the service clock for deterministic testing.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithTierRank overrides the trust-tier rank comparator used during authorization.
func WithTierRank(fn func(string) (int, bool)) Option {
	return func(s *Service) {
		if fn != nil {
			s.tierRank = fn
		}
	}
}

// Service manages tenant-scoped skills and immutable bundle versions over resources.Store.
type Service struct {
	store    resources.Store
	now      func() time.Time
	tierRank func(string) (int, bool)
}

// NewService constructs a SkillsPlex registry service over store.
func NewService(store resources.Store, opts ...Option) *Service {
	s := &Service{
		store:    store,
		now:      time.Now,
		tierRank: sharing.DefaultTierRank,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func versionRecordID(skillID, version string) string {
	return skillID + "@" + version
}

func nextVersionLabel(versions []VersionSummary) string {
	maxN := len(versions)
	seen := make(map[string]bool, len(versions))
	for _, v := range versions {
		seen[v.Version] = true
		if strings.HasPrefix(v.Version, "v") {
			if n, err := strconv.Atoi(v.Version[1:]); err == nil && n > maxN {
				maxN = n
			}
		}
	}
	for n := maxN + 1; ; n++ {
		cand := "v" + strconv.Itoa(n)
		if !seen[cand] {
			return cand
		}
	}
}

func stampGrants(grants []sharing.Grant, grantedBy string, now time.Time) []sharing.Grant {
	if len(grants) == 0 {
		return nil
	}
	out := make([]sharing.Grant, len(grants))
	for i, g := range grants {
		cp := g.Clone()
		if cp.ID == "" {
			cp.ID = sharing.NewGrantID()
		}
		if cp.GrantedBy == "" {
			cp.GrantedBy = grantedBy
		}
		if cp.GrantedAt.IsZero() {
			cp.GrantedAt = now.UTC()
		}
		out[i] = cp
	}
	return out
}

func encodeVersionSpec(v *SkillVersion) (json.RawMessage, error) {
	sv := storedSkillVersion{
		SkillID:    v.SkillID,
		TenantID:   v.TenantID,
		Version:    v.Version,
		Digest:     v.Digest,
		Files:      v.Files,
		SizeBytes:  v.SizeBytes,
		Notes:      v.Notes,
		Provenance: v.Provenance,
	}
	raw, err := marshalNoEscapeHTML(sv)
	if err != nil {
		return nil, err
	}
	if len(raw) <= 800<<10 {
		return raw, nil
	}
	filesJSON, err := marshalNoEscapeHTML(v.Files)
	if err != nil {
		return nil, err
	}
	compressed, err := compressFilesGzip(filesJSON)
	if err != nil {
		return nil, err
	}
	sv.Files = nil
	sv.CompressedFiles = compressed
	return marshalNoEscapeHTML(sv)
}

func decodeVersionRecord(rec resources.Record, expectedTenant string) (*SkillVersion, error) {
	if rec.TenantID != expectedTenant || rec.Kind != KindSkillVersion {
		return nil, fmt.Errorf("%w: skill version namespace mismatch", ErrInvalid)
	}
	var sv storedSkillVersion
	if err := json.Unmarshal(rec.Spec, &sv); err != nil {
		return nil, fmt.Errorf("%w: malformed skill version record: %v", ErrInvalid, err)
	}
	if sv.TenantID != expectedTenant {
		return nil, fmt.Errorf("%w: skill version tenant mismatch", ErrInvalid)
	}
	files := sv.Files
	if sv.CompressedFiles != "" {
		filesJSON, err := decompressFilesGzip(sv.CompressedFiles)
		if err != nil {
			return nil, fmt.Errorf("%w: failed to decompress bundle files: %v", ErrInvalid, err)
		}
		if err := json.Unmarshal(filesJSON, &files); err != nil {
			return nil, fmt.Errorf("%w: malformed compressed bundle files: %v", ErrInvalid, err)
		}
	}
	computed, err := CanonicalDigest(files)
	if err != nil || computed != sv.Digest {
		return nil, fmt.Errorf("%w: stored skill bundle failed integrity check", ErrInvalid)
	}
	return &SkillVersion{
		SkillID:    sv.SkillID,
		TenantID:   sv.TenantID,
		Version:    sv.Version,
		Digest:     sv.Digest,
		Files:      files,
		SizeBytes:  sv.SizeBytes,
		Notes:      sv.Notes,
		Provenance: sv.Provenance,
		Revision:   rec.Revision,
	}, nil
}

func decodeSkillRecord(rec resources.Record, expectedTenant string) (*Skill, error) {
	if rec.TenantID != expectedTenant || rec.Kind != KindSkill {
		return nil, fmt.Errorf("%w: skill namespace mismatch", ErrInvalid)
	}
	var sk Skill
	if err := json.Unmarshal(rec.Spec, &sk); err != nil {
		return nil, fmt.Errorf("%w: malformed skill record: %v", ErrInvalid, err)
	}
	if sk.TenantID != expectedTenant || sk.ID != rec.ID {
		return nil, fmt.Errorf("%w: skill identity mismatch", ErrInvalid)
	}
	sk.Revision = rec.Revision
	return &sk, nil
}

func (s *Service) resolveTier(ctx context.Context, tierLookup TierLookup, skillID, digest string) (string, error) {
	if tierLookup == nil {
		return "unverified", nil
	}
	tier, err := tierLookup(ctx, skillID, digest)
	if err != nil {
		return "", err
	}
	if tier == "" {
		return "unverified", nil
	}
	return tier, nil
}

func (s *Service) requireCallerTenant(caller sharing.Caller) error {
	if strings.TrimSpace(caller.TenantID) == "" || s.store == nil {
		return sharing.ErrUnauthorized
	}
	return nil
}

// Create creates a new tenant-scoped skill and its immutable initial version.
func (s *Service) Create(ctx context.Context, caller sharing.Caller, in CreateInput) (*Skill, *SkillVersion, error) {
	return s.createWithLineage(ctx, caller, in, nil)
}

func (s *Service) createWithLineage(ctx context.Context, caller sharing.Caller, in CreateInput, forkedFrom *sharing.LineageRef) (*Skill, *SkillVersion, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, nil, err
	}
	if !ValidSlug(in.ID) {
		return nil, nil, fmt.Errorf("%w: skill id %q must be a lowercase slug without '--'", ErrInvalid, in.ID)
	}
	name := in.Name
	if name == "" {
		name = in.ID
	}
	if !ValidSlug(name) {
		return nil, nil, fmt.Errorf("%w: skill name %q must be a lowercase slug without '--'", ErrInvalid, name)
	}
	if err := validateOptionalText(in.Description, MaxDescriptionBytes, "description"); err != nil {
		return nil, nil, err
	}
	if err := validateOptionalText(in.Notes, MaxNotesBytes, "notes"); err != nil {
		return nil, nil, err
	}
	tags, err := validateTags(in.Tags)
	if err != nil {
		return nil, nil, err
	}
	verLabel, err := validateVersionOrDefault(in.Version, "v1")
	if err != nil {
		return nil, nil, err
	}
	owner, err := sharing.ValidateOwnerForCaller(caller, in.Owner)
	if err != nil {
		return nil, nil, err
	}
	now := s.now().UTC()
	grants := sharing.QualifyGrantsForCaller(caller, stampGrants(in.Grants, caller.PrincipalID, now))
	if err := sharing.ValidateGrantsForCaller(caller, owner, grants); err != nil {
		return nil, nil, err
	}
	vis, err := sharing.NormalizeVisibility(in.Visibility, len(grants) > 0)
	if err != nil {
		return nil, nil, err
	}
	sortedFiles, digest, sizeBytes, err := ValidateBundle(in.Files)
	if err != nil {
		return nil, nil, err
	}

	if _, err := s.store.Get(ctx, caller.TenantID, KindSkill, in.ID); err == nil {
		return nil, nil, ErrAlreadyExists
	} else if !errors.Is(err, resources.ErrNotFound) {
		return nil, nil, err
	}

	prov := sharing.NewProvenance(caller, now, forkedFrom)
	ver := &SkillVersion{
		SkillID:    in.ID,
		TenantID:   caller.TenantID,
		Version:    verLabel,
		Digest:     digest,
		Files:      sortedFiles,
		SizeBytes:  sizeBytes,
		Notes:      in.Notes,
		Provenance: prov,
	}
	verSpec, err := encodeVersionSpec(ver)
	if err != nil {
		return nil, nil, err
	}
	verRecID := versionRecordID(in.ID, verLabel)
	verSaved, err := s.store.Put(ctx, resources.Record{
		TenantID: caller.TenantID,
		Kind:     KindSkillVersion,
		ID:       verRecID,
		Spec:     verSpec,
	}, 0)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			return nil, nil, ErrAlreadyExists
		}
		return nil, nil, err
	}
	ver.Revision = verSaved.Revision

	sk := &Skill{
		ID:            in.ID,
		TenantID:      caller.TenantID,
		Name:          name,
		Description:   in.Description,
		Tags:          tags,
		Owner:         owner,
		Visibility:    vis,
		Grants:        grants,
		Provenance:    prov,
		LatestVersion: verLabel,
		LatestDigest:  digest,
		Versions: []VersionSummary{{
			Version:     verLabel,
			Digest:      digest,
			SizeBytes:   sizeBytes,
			FileCount:   len(sortedFiles),
			PublishedBy: caller.PrincipalID,
			PublishedAt: now,
			Notes:       in.Notes,
		}},
		UpdatedAt: now,
	}
	skSpec, err := json.Marshal(sk)
	if err != nil {
		return nil, nil, err
	}
	skSaved, err := s.store.Put(ctx, resources.Record{
		TenantID: caller.TenantID,
		Kind:     KindSkill,
		ID:       in.ID,
		Spec:     skSpec,
	}, 0)
	if err != nil {
		_ = s.store.Delete(ctx, caller.TenantID, KindSkillVersion, verRecID, verSaved.Revision)
		if errors.Is(err, resources.ErrConflict) {
			return nil, nil, ErrAlreadyExists
		}
		return nil, nil, err
	}
	sk.Revision = skSaved.Revision
	return sk.Clone(), ver.Clone(), nil
}

// PublishVersion publishes a new immutable version of skill id (requires VerbManage).
// Re-publishing an existing version label with different bundle content fails with
// ErrVersionImmutable; identical content on the same version label is idempotent.
func (s *Service) PublishVersion(ctx context.Context, caller sharing.Caller, id string, in PublishVersionInput, tierLookup ...TierLookup) (*Skill, *SkillVersion, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, nil, err
	}
	if !ValidSlug(id) {
		return nil, nil, ErrNotFound
	}
	if err := validateOptionalText(in.Notes, MaxNotesBytes, "notes"); err != nil {
		return nil, nil, err
	}
	if in.Description != nil {
		if err := validateOptionalText(*in.Description, MaxDescriptionBytes, "description"); err != nil {
			return nil, nil, err
		}
	}
	sortedFiles, digest, sizeBytes, err := ValidateBundle(in.Files)
	if err != nil {
		return nil, nil, err
	}
	var lookup TierLookup
	if len(tierLookup) > 0 {
		lookup = tierLookup[0]
	}

	now := s.now().UTC()
	skRec, err := s.store.Get(ctx, caller.TenantID, KindSkill, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	sk, err := decodeSkillRecord(skRec, caller.TenantID)
	if err != nil {
		return nil, nil, err
	}
	latestTier, err := s.resolveTier(ctx, lookup, sk.ID, sk.LatestDigest)
	if err != nil {
		return nil, nil, err
	}
	dec := sharing.Authorize(caller, sk.TenantID, sk.Owner, sk.Visibility, sk.Grants, sharing.VerbManage, sk.LatestVersion, sk.LatestDigest, latestTier, s.tierRank, now)
	if !dec.Allowed {
		return nil, nil, fmt.Errorf("%w: %s", ErrForbidden, dec.Reason)
	}
	if in.ExpectedRevision != 0 && in.ExpectedRevision != sk.Revision {
		return nil, nil, ErrConflict
	}

	verLabel := in.Version
	if verLabel == "" {
		verLabel = nextVersionLabel(sk.Versions)
	} else if !sharing.ValidVersionLabel(verLabel) {
		return nil, nil, fmt.Errorf("%w: invalid version %q", ErrInvalid, verLabel)
	}

	for _, vs := range sk.Versions {
		if vs.Version == verLabel && vs.Digest != digest {
			return nil, nil, ErrVersionImmutable
		}
	}

	verRecID := versionRecordID(id, verLabel)
	var publishedVer *SkillVersion

	checkCommittedDigest := func() error {
		checkRec, gErr := s.store.Get(ctx, caller.TenantID, KindSkill, id)
		if gErr != nil {
			if errors.Is(gErr, resources.ErrNotFound) {
				return ErrNotFound
			}
			return gErr
		}
		checkSkill, dErr := decodeSkillRecord(checkRec, caller.TenantID)
		if dErr != nil {
			return dErr
		}
		for _, vs := range checkSkill.Versions {
			if vs.Version == verLabel {
				if vs.Digest != digest {
					return ErrVersionImmutable
				}
				return ErrConflict
			}
		}
		return nil
	}

	buildNewVersion := func() (*SkillVersion, []byte, error) {
		prov := sharing.NewProvenance(caller, now, nil)
		nv := &SkillVersion{
			SkillID:    id,
			TenantID:   caller.TenantID,
			Version:    verLabel,
			Digest:     digest,
			Files:      sortedFiles,
			SizeBytes:  sizeBytes,
			Notes:      in.Notes,
			Provenance: prov,
		}
		spec, encErr := encodeVersionSpec(nv)
		if encErr != nil {
			return nil, nil, encErr
		}
		return nv, spec, nil
	}

	existingVerRec, err := s.store.Get(ctx, caller.TenantID, KindSkillVersion, verRecID)
	switch {
	case err == nil:
		existingVer, decErr := decodeVersionRecord(existingVerRec, caller.TenantID)
		if decErr != nil {
			return nil, nil, decErr
		}
		if existingVer.Digest == digest {
			publishedVer = existingVer
		} else {
			if cErr := checkCommittedDigest(); cErr != nil {
				return nil, nil, cErr
			}
			newVer, verSpec, bErr := buildNewVersion()
			if bErr != nil {
				return nil, nil, bErr
			}
			savedVerRec, putErr := s.store.Put(ctx, resources.Record{
				TenantID: caller.TenantID,
				Kind:     KindSkillVersion,
				ID:       verRecID,
				Spec:     verSpec,
			}, existingVerRec.Revision)
			if putErr != nil {
				if errors.Is(putErr, resources.ErrConflict) {
					return nil, nil, ErrConflict
				}
				return nil, nil, putErr
			}
			newVer.Revision = savedVerRec.Revision
			publishedVer = newVer
		}
	case errors.Is(err, resources.ErrNotFound):
		newVer, verSpec, bErr := buildNewVersion()
		if bErr != nil {
			return nil, nil, bErr
		}
		savedVerRec, putErr := s.store.Put(ctx, resources.Record{
			TenantID: caller.TenantID,
			Kind:     KindSkillVersion,
			ID:       verRecID,
			Spec:     verSpec,
		}, 0)
		if putErr != nil {
			if errors.Is(putErr, resources.ErrConflict) {
				reread, rErr := s.store.Get(ctx, caller.TenantID, KindSkillVersion, verRecID)
				if rErr != nil {
					return nil, nil, ErrConflict
				}
				rVer, dErr := decodeVersionRecord(reread, caller.TenantID)
				if dErr != nil {
					return nil, nil, dErr
				}
				if rVer.Digest != digest {
					if cErr := checkCommittedDigest(); cErr != nil {
						return nil, nil, cErr
					}
					return nil, nil, ErrConflict
				}
				publishedVer = rVer
			} else {
				return nil, nil, putErr
			}
		} else {
			newVer.Revision = savedVerRec.Revision
			publishedVer = newVer
		}
	default:
		return nil, nil, err
	}

	// Update Skill metadata via optimistic CAS loop so concurrent publishes of
	// distinct versions never drop entries from Versions, without ever deleting a
	// version record another publisher may have adopted.
	for attempt := 0; attempt < 16; attempt++ {
		curRec, gErr := s.store.Get(ctx, caller.TenantID, KindSkill, id)
		if gErr != nil {
			if errors.Is(gErr, resources.ErrNotFound) {
				return nil, nil, ErrNotFound
			}
			return nil, nil, gErr
		}
		curSkill, dErr := decodeSkillRecord(curRec, caller.TenantID)
		if dErr != nil {
			return nil, nil, dErr
		}
		if in.ExpectedRevision != 0 && curRec.Revision != in.ExpectedRevision {
			return nil, nil, ErrConflict
		}
		curTier, tErr := s.resolveTier(ctx, lookup, curSkill.ID, curSkill.LatestDigest)
		if tErr != nil {
			return nil, nil, tErr
		}
		reDec := sharing.Authorize(caller, curSkill.TenantID, curSkill.Owner, curSkill.Visibility, curSkill.Grants, sharing.VerbManage, curSkill.LatestVersion, curSkill.LatestDigest, curTier, s.tierRank, now)
		if !reDec.Allowed {
			return nil, nil, fmt.Errorf("%w: %s", ErrForbidden, reDec.Reason)
		}
		alreadyListed := false
		for _, vs := range curSkill.Versions {
			if vs.Version == verLabel {
				if vs.Digest != digest {
					return nil, nil, ErrVersionImmutable
				}
				alreadyListed = true
				break
			}
		}
		curVerRec, vErr := s.store.Get(ctx, caller.TenantID, KindSkillVersion, verRecID)
		if vErr != nil {
			if errors.Is(vErr, resources.ErrNotFound) {
				return nil, nil, ErrConflict
			}
			return nil, nil, vErr
		}
		curVer, vdErr := decodeVersionRecord(curVerRec, caller.TenantID)
		if vdErr != nil {
			return nil, nil, vdErr
		}
		if curVer.Digest != digest {
			return nil, nil, ErrConflict
		}
		publishedVer = curVer
		if alreadyListed && in.Description == nil {
			return curSkill.Clone(), publishedVer.Clone(), nil
		}
		if !alreadyListed {
			curSkill.Versions = append(curSkill.Versions, VersionSummary{
				Version:     verLabel,
				Digest:      digest,
				SizeBytes:   sizeBytes,
				FileCount:   len(sortedFiles),
				PublishedBy: caller.PrincipalID,
				PublishedAt: now,
				Notes:       in.Notes,
			})
			curSkill.LatestVersion = verLabel
			curSkill.LatestDigest = digest
		}
		if in.Description != nil {
			curSkill.Description = *in.Description
		}
		curSkill.UpdatedAt = now
		curSkill.Revision = 0
		specBytes, mErr := json.Marshal(curSkill)
		if mErr != nil {
			return nil, nil, mErr
		}
		savedSkillRec, pErr := s.store.Put(ctx, resources.Record{
			TenantID: caller.TenantID,
			Kind:     KindSkill,
			ID:       id,
			Spec:     specBytes,
		}, curRec.Revision)
		if errors.Is(pErr, resources.ErrConflict) {
			if in.ExpectedRevision != 0 {
				return nil, nil, ErrConflict
			}
			continue
		}
		if pErr != nil {
			return nil, nil, pErr
		}
		curSkill.Revision = savedSkillRec.Revision
		return curSkill.Clone(), publishedVer.Clone(), nil
	}
	return nil, nil, ErrConflict
}

// CanReadVersion reports whether caller is authorized to read a specific
// published version/digest of sk at resolved trust tier.
func (s *Service) CanReadVersion(caller sharing.Caller, sk *Skill, verLabel, digest, tier string) bool {
	if sk == nil {
		return false
	}
	if tier == "" {
		tier = "unverified"
	}
	return sharing.Authorize(caller, sk.TenantID, sk.Owner, sk.Visibility, sk.Grants, sharing.VerbRead, verLabel, digest, tier, s.tierRank, s.now().UTC()).Allowed
}

func (s *Service) canReadSkill(ctx context.Context, caller sharing.Caller, sk *Skill, tierLookup TierLookup, now time.Time) (bool, error) {
	latestTier, err := s.resolveTier(ctx, tierLookup, sk.ID, sk.LatestDigest)
	if err != nil {
		return false, err
	}
	dec := sharing.Authorize(caller, sk.TenantID, sk.Owner, sk.Visibility, sk.Grants, sharing.VerbRead, sk.LatestVersion, sk.LatestDigest, latestTier, s.tierRank, now)
	if dec.Allowed {
		return true, nil
	}
	// If the caller holds a grant pinned to a specific historical version or
	// digest of this skill, check whether any published version satisfies it.
	for _, vs := range sk.Versions {
		if vs.Version == sk.LatestVersion && vs.Digest == sk.LatestDigest {
			continue
		}
		verTier, tErr := s.resolveTier(ctx, tierLookup, sk.ID, vs.Digest)
		if tErr != nil {
			return false, tErr
		}
		if vDec := sharing.Authorize(caller, sk.TenantID, sk.Owner, sk.Visibility, sk.Grants, sharing.VerbRead, vs.Version, vs.Digest, verTier, s.tierRank, now); vDec.Allowed {
			return true, nil
		}
	}
	return false, nil
}

// Get returns skill metadata when caller has VerbRead.
func (s *Service) Get(ctx context.Context, caller sharing.Caller, id string, tierLookup TierLookup) (*Skill, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, err
	}
	if !ValidSlug(id) {
		return nil, ErrNotFound
	}
	rec, err := s.store.Get(ctx, caller.TenantID, KindSkill, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	sk, err := decodeSkillRecord(rec, caller.TenantID)
	if err != nil {
		return nil, err
	}
	allowed, err := s.canReadSkill(ctx, caller, sk, tierLookup, s.now().UTC())
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrForbidden
	}
	return sk.Clone(), nil
}

func (s *Service) resolveSkillVersion(ctx context.Context, tenantID string, sk *Skill, selector string) (*SkillVersion, error) {
	targetVer := selector
	if targetVer == "" {
		targetVer = sk.LatestVersion
	} else if targetVer == "latest" {
		hasLiteralLatest := false
		for _, vs := range sk.Versions {
			if vs.Version == "latest" {
				hasLiteralLatest = true
				break
			}
		}
		if !hasLiteralLatest {
			targetVer = sk.LatestVersion
		}
	}

	if strings.HasPrefix(targetVer, "sha256:") {
		if !sharing.ValidDigest(targetVer) {
			return nil, fmt.Errorf("%w: invalid digest %q", ErrInvalid, targetVer)
		}
		matchedVersion := ""
		for i := len(sk.Versions) - 1; i >= 0; i-- {
			if sk.Versions[i].Digest == targetVer {
				matchedVersion = sk.Versions[i].Version
				break
			}
		}
		if matchedVersion == "" {
			return nil, ErrVersionNotFound
		}
		targetVer = matchedVersion
	} else if !sharing.ValidVersionLabel(targetVer) {
		return nil, fmt.Errorf("%w: invalid version %q", ErrInvalid, targetVer)
	}

	var committed *VersionSummary
	for i := range sk.Versions {
		if sk.Versions[i].Version == targetVer {
			committed = &sk.Versions[i]
			break
		}
	}
	if committed == nil {
		return nil, ErrVersionNotFound
	}

	verRec, err := s.store.Get(ctx, tenantID, KindSkillVersion, versionRecordID(sk.ID, targetVer))
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, ErrVersionNotFound
		}
		return nil, err
	}
	ver, err := decodeVersionRecord(verRec, tenantID)
	if err != nil {
		return nil, err
	}
	if ver.Digest != committed.Digest || (strings.HasPrefix(selector, "sha256:") && ver.Digest != selector) {
		return nil, ErrVersionNotFound
	}
	return ver, nil
}

// GetBundle resolves latest (empty), an exact version label, or an exact
// sha256:... digest of skill id and authorizes VerbUse against that version.
func (s *Service) GetBundle(ctx context.Context, caller sharing.Caller, id, versionOrDigest string, tierLookup TierLookup) (*Skill, *SkillVersion, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, nil, err
	}
	if !ValidSlug(id) {
		return nil, nil, ErrNotFound
	}
	rec, err := s.store.Get(ctx, caller.TenantID, KindSkill, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	sk, err := decodeSkillRecord(rec, caller.TenantID)
	if err != nil {
		return nil, nil, err
	}
	ver, err := s.resolveSkillVersion(ctx, caller.TenantID, sk, versionOrDigest)
	if err != nil {
		// Fail closed without leaking version existence to unauthorized callers.
		canRead, rErr := s.canReadSkill(ctx, caller, sk, tierLookup, s.now().UTC())
		if rErr != nil {
			return nil, nil, rErr
		}
		if !canRead {
			return nil, nil, ErrForbidden
		}
		return nil, nil, err
	}
	tier, err := s.resolveTier(ctx, tierLookup, sk.ID, ver.Digest)
	if err != nil {
		return nil, nil, err
	}
	dec := sharing.Authorize(caller, sk.TenantID, sk.Owner, sk.Visibility, sk.Grants, sharing.VerbUse, ver.Version, ver.Digest, tier, s.tierRank, s.now().UTC())
	if !dec.Allowed {
		return nil, nil, fmt.Errorf("%w: %s", ErrForbidden, dec.Reason)
	}
	return sk.Clone(), ver.Clone(), nil
}

// ListVisible returns all skills in caller.TenantID that caller is authorized
// to read and that match filter, ordered by skill ID.
func (s *Service) ListVisible(ctx context.Context, caller sharing.Caller, filter ListFilter, tierLookup TierLookup) ([]*Skill, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, err
	}
	records, err := s.store.List(ctx, caller.TenantID, KindSkill)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	qLower := strings.ToLower(strings.TrimSpace(filter.Query))
	out := make([]*Skill, 0, len(records))
	for _, rec := range records {
		sk, decErr := decodeSkillRecord(rec, caller.TenantID)
		if decErr != nil {
			continue
		}
		if filter.OwnerPrincipalID != "" && sk.Owner.PrincipalID != filter.OwnerPrincipalID {
			continue
		}
		if filter.OwnerGroup != "" &&
			sk.Owner.Group != filter.OwnerGroup &&
			(caller.GroupSource == "" || sk.Owner.Group != sharing.QualifyGroup(caller.GroupSource, filter.OwnerGroup)) {
			continue
		}
		if filter.Visibility != "" && sk.Visibility != filter.Visibility {
			continue
		}
		tagMatch := true
		for k, v := range filter.Tags {
			if sk.Tags[k] != v {
				tagMatch = false
				break
			}
		}
		if !tagMatch {
			continue
		}
		if qLower != "" {
			haystack := strings.ToLower(sk.ID + " " + sk.Name + " " + sk.Description)
			if !strings.Contains(haystack, qLower) {
				continue
			}
		}
		allowed, aErr := s.canReadSkill(ctx, caller, sk, tierLookup, now)
		if aErr != nil {
			return nil, aErr
		}
		if allowed {
			out = append(out, sk.Clone())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// UpdateSharing updates visibility, grants, and optional ownership on skill id
// with mandatory optimistic concurrency control via expectedRevision (requires VerbManage).
func (s *Service) UpdateSharing(
	ctx context.Context,
	caller sharing.Caller,
	id string,
	expectedRevision uint64,
	visibility sharing.Visibility,
	grants []sharing.Grant,
	newOwner *sharing.Owner,
	tierLookup ...TierLookup,
) (*Skill, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, err
	}
	if !ValidSlug(id) {
		return nil, ErrNotFound
	}
	if expectedRevision == 0 {
		return nil, fmt.Errorf("%w: expected_revision is required", ErrConflict)
	}
	var lookup TierLookup
	if len(tierLookup) > 0 {
		lookup = tierLookup[0]
	}
	rec, err := s.store.Get(ctx, caller.TenantID, KindSkill, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	sk, err := decodeSkillRecord(rec, caller.TenantID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	latestTier, err := s.resolveTier(ctx, lookup, sk.ID, sk.LatestDigest)
	if err != nil {
		return nil, err
	}
	dec := sharing.Authorize(caller, sk.TenantID, sk.Owner, sk.Visibility, sk.Grants, sharing.VerbManage, sk.LatestVersion, sk.LatestDigest, latestTier, s.tierRank, now)
	if !dec.Allowed {
		return nil, fmt.Errorf("%w: %s", ErrForbidden, dec.Reason)
	}
	if rec.Revision != expectedRevision {
		return nil, ErrConflict
	}

	originalOwner := sk.Owner
	targetOwner := sk.Owner
	if newOwner != nil {
		isHumanOwner := originalOwner.PrincipalID != "" && caller.PrincipalID == originalOwner.PrincipalID && caller.CallerKind != sharing.CallerAgent
		isHumanAdmin := caller.IsAdmin && caller.CallerKind != sharing.CallerAgent
		if !isHumanOwner && !isHumanAdmin {
			return nil, fmt.Errorf("%w: only the human owner or an administrator may transfer or modify ownership", ErrForbidden)
		}
		validatedOwner, oErr := sharing.ValidateOwnerForCaller(caller, *newOwner)
		if oErr != nil {
			return nil, oErr
		}
		targetOwner = validatedOwner
	}

	stampedGrants := sharing.QualifyGrantsForCaller(caller, stampGrants(grants, caller.PrincipalID, now))
	if err := sharing.ValidateGrantsForCaller(caller, originalOwner, stampedGrants); err != nil {
		return nil, err
	}
	vis, err := sharing.NormalizeVisibility(visibility, len(stampedGrants) > 0)
	if err != nil {
		return nil, err
	}

	sk.Owner = targetOwner
	sk.Visibility = vis
	sk.Grants = stampedGrants
	sk.UpdatedAt = now
	sk.Revision = 0
	specBytes, err := json.Marshal(sk)
	if err != nil {
		return nil, err
	}
	saved, err := s.store.Put(ctx, resources.Record{
		TenantID: caller.TenantID,
		Kind:     KindSkill,
		ID:       id,
		Spec:     specBytes,
	}, expectedRevision)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			return nil, ErrConflict
		}
		return nil, err
	}
	sk.Revision = saved.Revision
	return sk.Clone(), nil
}

// Fork clones an authorized source skill version into a new skill owned by caller
// with full lineage provenance (requires VerbFork on source).
func (s *Service) Fork(ctx context.Context, caller sharing.Caller, sourceID string, in ForkInput, tierLookup TierLookup) (*Skill, *SkillVersion, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, nil, err
	}
	if !ValidSlug(sourceID) {
		return nil, nil, ErrNotFound
	}
	srcRec, err := s.store.Get(ctx, caller.TenantID, KindSkill, sourceID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	src, err := decodeSkillRecord(srcRec, caller.TenantID)
	if err != nil {
		return nil, nil, err
	}
	srcVer, err := s.resolveSkillVersion(ctx, caller.TenantID, src, in.SourceVersion)
	if err != nil {
		canRead, rErr := s.canReadSkill(ctx, caller, src, tierLookup, s.now().UTC())
		if rErr != nil {
			return nil, nil, rErr
		}
		if !canRead {
			return nil, nil, ErrForbidden
		}
		return nil, nil, err
	}
	tier, err := s.resolveTier(ctx, tierLookup, src.ID, srcVer.Digest)
	if err != nil {
		return nil, nil, err
	}
	if tier == "quarantined" {
		return nil, nil, fmt.Errorf("%w: quarantined skill cannot be forked", ErrForbidden)
	}
	if rank, ok := s.tierRank(tier); !ok || rank < 0 {
		return nil, nil, fmt.Errorf("%w: quarantined skill cannot be forked", ErrForbidden)
	}
	dec := sharing.Authorize(caller, src.TenantID, src.Owner, src.Visibility, src.Grants, sharing.VerbFork, srcVer.Version, srcVer.Digest, tier, s.tierRank, s.now().UTC())
	if !dec.Allowed {
		return nil, nil, fmt.Errorf("%w: %s", ErrForbidden, dec.Reason)
	}

	desc := in.Description
	if desc == "" {
		desc = src.Description
	}
	vis := in.Visibility
	if vis == "" && len(in.Grants) == 0 {
		vis = sharing.VisibilityPrivate
	}
	targetName := in.NewName
	if targetName == "" {
		targetName = in.NewID
	}
	forkedFiles := make([]SkillFile, len(srcVer.Files))
	for i, f := range srcVer.Files {
		if f.Path == SkillEntrypoint {
			f.Content = rewriteForkedSkillMarkdown(f.Content, sourceID, src.Name, targetName)
		}
		forkedFiles[i] = f
	}
	lineage := &sharing.LineageRef{
		ResourceKind:     KindSkill,
		ResourceID:       sourceID,
		Version:          srcVer.Version,
		Digest:           srcVer.Digest,
		OwnerPrincipalID: src.Owner.PrincipalID,
	}
	return s.createWithLineage(ctx, caller, CreateInput{
		ID:          in.NewID,
		Name:        in.NewName,
		Description: desc,
		Tags:        src.Tags,
		Version:     in.InitialVersion,
		Files:       forkedFiles,
		Owner:       in.Owner,
		Visibility:  vis,
		Grants:      in.Grants,
	}, lineage)
}
