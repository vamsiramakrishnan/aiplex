package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
)

// fleetCheckContentPolicy checks a rollout's named content-policy rule
// against the tenant's stored hook policies at create time: the policy
// exists, is not in shadow mode (its results never enforce, so a rehearsal
// could never pass), is at the stated revision, has the hook, and the hook
// runs on the phase. It returns an empty code when the rule matches. details carries the
// stable reason of a refusal; err is set only when the policies cannot be
// read, and the caller answers 503 FLEET_UNAVAILABLE.
func (h *ConnectedHandler) fleetCheckContentPolicy(ctx context.Context, tenant string, rule *fleet.ContentPolicyRule) (code, message string, details map[string]any, err error) {
	policyID, hookID, _ := strings.Cut(rule.Hook, "/")
	reason := ""
	policies, err := h.hookPolicies(ctx, tenant)
	if err != nil {
		return "", "", nil, err
	}
	found := false
	for _, p := range policies {
		if p.ID != policyID {
			continue
		}
		found = true
		switch {
		case p.Mode == hooks.ModeShadow:
			reason = "policy_is_shadow"
		case p.Revision != rule.PolicyRevision:
			reason = "revision_mismatch"
		default:
			reason = "hook_not_found"
			for _, hook := range p.Hooks {
				if hook.ID != hookID {
					continue
				}
				reason = "phase_not_configured"
				for _, phase := range hook.Phases {
					if phase == rule.Phase {
						return "", "", nil, nil
					}
				}
			}
		}
		break
	}
	if !found {
		reason = "policy_not_found"
	}
	return "FLEET_CONTENT_POLICY_UNKNOWN", "content_policy does not match a stored hook policy, its current revision, a hook in it and a phase that hook runs on", map[string]any{"reason": reason}, nil
}

// fleetRejectContentPolicy writes the refusal for a named rule that does not
// match a stored hook policy. It reports whether the rollout may be created.
func (h *ConnectedHandler) fleetRejectContentPolicy(w http.ResponseWriter, r *http.Request, tenant string, rule *fleet.ContentPolicyRule) bool {
	code, message, details, err := h.fleetCheckContentPolicy(r.Context(), tenant, rule)
	if err != nil {
		fleetStoreErr(w, r, err)
		return true
	}
	if code != "" {
		fleetErr(w, r, http.StatusConflict, code, message, details)
		return true
	}
	return false
}
