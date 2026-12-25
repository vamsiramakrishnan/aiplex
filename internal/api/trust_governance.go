package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// governed is a skill, a shared agent or an agent connection whose trust operators decide.
type governed struct {
	plane    string
	versions []string // the digests of all versions
	// digest returns that of the version which a request names, the latest if it names none.
	digest func(version, digest string) (string, error)
	// evaluate returns the trust of a version, the latest for an empty digest.
	evaluate func(ctx context.Context, digest string) (trust.Summary, error)
}

func (h *ConnectedHandler) governedSkill(ctx context.Context, tenant, id string) (governed, error) {
	rec, err := h.Store.Get(ctx, tenant, skillsplex.KindSkill, id)
	if err != nil {
		return governed{}, err
	}
	var sk skillsplex.Skill
	if json.Unmarshal(rec.Spec, &sk) != nil || sk.TenantID != tenant || sk.ID != id {
		return governed{}, skillsplex.ErrInvalid
	}
	var versions []string
	for _, v := range sk.Versions {
		versions = append(versions, v.Digest)
	}
	return governed{
		plane:    usageledger.PlaneSkills,
		versions: versions,
		digest:   func(version, digest string) (string, error) { return resolveSkillTargetDigest(&sk, version, digest) },
		evaluate: func(ctx context.Context, digest string) (trust.Summary, error) {
			return h.evaluateSkillTrust(ctx, tenant, &sk, digest)
		},
	}, nil
}

func (h *ConnectedHandler) governedAgent(ctx context.Context, tenant, id string) (governed, error) {
	rec, err := h.Store.Get(ctx, tenant, agentplex.KindSharedAgent, id)
	if err != nil {
		return governed{}, err
	}
	var ag agentplex.SharedAgent
	if json.Unmarshal(rec.Spec, &ag) != nil || ag.TenantID != tenant || ag.ID != id {
		return governed{}, agentplex.ErrInvalid
	}
	var versions []string
	for _, v := range ag.Versions {
		versions = append(versions, v.Digest)
	}
	return governed{
		plane:    usageledger.PlaneA2A,
		versions: versions,
		digest:   func(version, digest string) (string, error) { return resolveAgentTargetDigest(&ag, version, digest) },
		evaluate: func(ctx context.Context, digest string) (trust.Summary, error) {
			return h.evaluateAgentTrust(ctx, tenant, &ag, digest)
		},
	}, nil
}

// governedConnection has no versions for a caller to name. A decision is about the agent
// behind the connection, so it also holds after a change of the settings. Trust takes the
// settings for the only version, and a quarantine for feedback is stored for them.
func (h *ConnectedHandler) governedConnection(ctx context.Context, tenant, id string) (governed, error) {
	rec, err := h.Store.Get(ctx, tenant, "agent-connection", id)
	if err != nil {
		return governed{}, err
	}
	settings := agentConnectionDigest(rec.Spec)
	return governed{
		plane:    usageledger.PlaneA2A,
		versions: []string{settings},
		digest: func(version, digest string) (string, error) {
			if version != "" || digest != "" {
				return "", fmt.Errorf("%w: an agent connection has no versions; leave out version and digest", agentplex.ErrInvalid)
			}
			return "", nil
		},
		evaluate: func(ctx context.Context, _ string) (trust.Summary, error) {
			return h.evaluateConnectionTrust(ctx, tenant, id, settings)
		},
	}, nil
}

// trustDecision is one that an operator asks for. An empty digest stands for every version.
type trustDecision struct {
	by                sharing.Caller
	plane, id, digest string
	versions          []string // as in governed
	notes, reason     string
}

// trustAction is a kind of decision: who takes it, whether it can be about every version
// at once, and how it is stored. store returns what the answer says about it.
type trustAction struct {
	roles       []models.IAMRole
	allVersions bool
	store       func(context.Context, *ConnectedHandler, trustDecision) (map[string]any, error)
}

var (
	attestVersion = trustAction{
		roles: []models.IAMRole{models.RoleAdmin},
		store: func(ctx context.Context, h *ConnectedHandler, d trustDecision) (map[string]any, error) {
			att, err := h.trustService().Attest(ctx, d.by, d.plane, d.id, d.digest, d.notes)
			return map[string]any{"attestation": att}, err
		},
	}
	revokeAttestation = trustAction{
		roles: []models.IAMRole{models.RoleAdmin},
		store: func(ctx context.Context, h *ConnectedHandler, d trustDecision) (map[string]any, error) {
			err := h.trustService().RevokeAttestation(ctx, d.by, d.plane, d.id, d.digest)
			return map[string]any{"revoked": true, "digest": d.digest}, err
		},
	}
	quarantineVersion = trustAction{
		roles:       []models.IAMRole{models.RoleAdmin, models.RoleDeployer},
		allVersions: true,
		store: func(ctx context.Context, h *ConnectedHandler, d trustDecision) (map[string]any, error) {
			before := isTrustRecordQuarantined(ctx, h.Store, d.by.TenantID, d.plane, d.id, d.digest)
			q, err := h.trustService().Quarantine(ctx, d.by, d.plane, d.id, d.digest, d.reason)
			if err == nil && !before {
				emitTrustQuarantinedAlert(h.alertSink(), d.by.TenantID, d.plane, d.id, q.Digest, q.Reason)
			}
			return map[string]any{"quarantine": q}, err
		},
	}
	clearQuarantine = trustAction{
		roles:       []models.IAMRole{models.RoleAdmin, models.RoleDeployer},
		allVersions: true,
		store: func(ctx context.Context, h *ConnectedHandler, d trustDecision) (map[string]any, error) {
			q, err := h.trustService().ClearQuarantine(ctx, d.by, d.plane, d.id, d.digest, d.reason, d.versions...)
			return map[string]any{"quarantine": q}, err
		},
	}
)

// decideTrust serves the routes on which operators decide about trust. The answer adds
// the trust that results.
func (h *ConnectedHandler) decideTrust(
	w http.ResponseWriter, r *http.Request, action trustAction,
	load func(ctx context.Context, tenant, id string) (governed, error),
	fail func(http.ResponseWriter, *http.Request, error),
) {
	if !privilegedOrDevelopment(r, h.Development, action.roles...) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", fmt.Sprintf("this needs one of the roles %v", action.roles))
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	by, err := h.sharingCaller(r, tenant)
	if err != nil {
		fail(w, r, err)
		return
	}
	if by.CallerKind == sharing.CallerAgent {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "an agent cannot decide about trust")
		return
	}
	by.IsAdmin = true
	req, err := decodeOptionalGovernanceJSON(r, h.maxControlBodyBytes())
	if errors.Is(err, errBodyTooLarge) {
		Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
		return
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	id, query := idParam(r), r.URL.Query()
	target, err := load(r.Context(), tenant, id)
	if err != nil {
		fail(w, r, err)
		return
	}
	digest := ""
	if !action.allVersions || !req.AllVersions && query.Get("all_versions") != "true" {
		digest, err = target.digest(cmp.Or(req.Version, query.Get("version")), cmp.Or(req.Digest, query.Get("digest")))
		if err != nil {
			fail(w, r, err)
			return
		}
	}
	if h.trustService() == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "trust service unavailable")
		return
	}
	answer, err := action.store(r.Context(), h, trustDecision{
		by: by, plane: target.plane, id: id, digest: digest, versions: target.versions,
		notes: req.Notes, reason: cmp.Or(req.Reason, req.Notes),
	})
	if errors.Is(err, trust.ErrQuarantineChanged) { // no REVISION_CONFLICT, for which clients say to try again
		Error(w, r, http.StatusConflict, "QUARANTINE_CHANGED", err.Error())
		return
	}
	if err == nil {
		answer["trust"], err = target.evaluate(r.Context(), digest)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	JSON(w, http.StatusOK, answer)
}

// AttestSharedSkill serves POST /api/v1/skills/{id}/attest (RouteAdmin).
func (h *ConnectedHandler) AttestSharedSkill(w http.ResponseWriter, r *http.Request) {
	h.decideTrust(w, r, attestVersion, h.governedSkill, writeSkillsPlexError)
}

// RevokeSharedSkillAttestation serves DELETE /api/v1/skills/{id}/attest (RouteAdmin).
func (h *ConnectedHandler) RevokeSharedSkillAttestation(w http.ResponseWriter, r *http.Request) {
	h.decideTrust(w, r, revokeAttestation, h.governedSkill, writeSkillsPlexError)
}

// QuarantineSharedSkill serves POST /api/v1/skills/{id}/quarantine (RouteOperator).
func (h *ConnectedHandler) QuarantineSharedSkill(w http.ResponseWriter, r *http.Request) {
	h.decideTrust(w, r, quarantineVersion, h.governedSkill, writeSkillsPlexError)
}

// ClearSharedSkillQuarantine serves DELETE /api/v1/skills/{id}/quarantine (RouteOperator).
func (h *ConnectedHandler) ClearSharedSkillQuarantine(w http.ResponseWriter, r *http.Request) {
	h.decideTrust(w, r, clearQuarantine, h.governedSkill, writeSkillsPlexError)
}

// AttestSharedAgent serves POST /api/v1/a2a/shared/{id}/attest (RouteAdmin).
func (h *ConnectedHandler) AttestSharedAgent(w http.ResponseWriter, r *http.Request) {
	h.decideTrust(w, r, attestVersion, h.governedAgent, writeAgentPlexError)
}

// RevokeSharedAgentAttestation serves DELETE /api/v1/a2a/shared/{id}/attest (RouteAdmin).
func (h *ConnectedHandler) RevokeSharedAgentAttestation(w http.ResponseWriter, r *http.Request) {
	h.decideTrust(w, r, revokeAttestation, h.governedAgent, writeAgentPlexError)
}

// QuarantineSharedAgent serves POST /api/v1/a2a/shared/{id}/quarantine (RouteOperator).
func (h *ConnectedHandler) QuarantineSharedAgent(w http.ResponseWriter, r *http.Request) {
	h.decideTrust(w, r, quarantineVersion, h.governedAgent, writeAgentPlexError)
}

// ClearSharedAgentQuarantine serves DELETE /api/v1/a2a/shared/{id}/quarantine (RouteOperator).
func (h *ConnectedHandler) ClearSharedAgentQuarantine(w http.ResponseWriter, r *http.Request) {
	h.decideTrust(w, r, clearQuarantine, h.governedAgent, writeAgentPlexError)
}

// QuarantineAgentConnection serves POST /api/v1/a2a/connections/{id}/quarantine (RouteOperator).
func (h *ConnectedHandler) QuarantineAgentConnection(w http.ResponseWriter, r *http.Request) {
	h.decideTrust(w, r, quarantineVersion, h.governedConnection, writeAgentPlexError)
}

// ClearAgentConnectionQuarantine serves DELETE /api/v1/a2a/connections/{id}/quarantine (RouteOperator).
func (h *ConnectedHandler) ClearAgentConnectionQuarantine(w http.ResponseWriter, r *http.Request) {
	h.decideTrust(w, r, clearQuarantine, h.governedConnection, writeAgentPlexError)
}
