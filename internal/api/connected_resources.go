package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/deployment"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/governance"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/networking"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolauth"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func (h *ConnectedHandler) Resources(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tenant, ok := h.tenant(w, r)
		if !ok {
			return
		}
		id := idParam(r)
		if !h.authorizeResourceRead(w, r, kind, id) {
			return
		}
		switch r.Method {
		case http.MethodGet:
			h.getResource(w, r, tenant, kind, id)
		case http.MethodPut:
			h.putResource(w, r, tenant, kind, id)
		case http.MethodDelete:
			h.deleteResource(w, r, tenant, kind, id)
		default:
			w.WriteHeader(405)
		}
	}
}

func (h *ConnectedHandler) authorizeResourceRead(w http.ResponseWriter, r *http.Request, kind, id string) bool {
	if r.Method != http.MethodGet {
		return true
	}
	if kind == governance.BindingKind {
		resource := id
		if resource == "" {
			resource = "bindings"
		}
		// Administrators write and delete these records and hand out the grant.
		if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin) && h.authorize(r, "aiplex:governance:read:"+resource) != nil {
			Error(w, r, 403, "ACTION_DENIED", "native binding read grant required")
			return false
		}
	}
	if kind == "deployment-intent" || kind == "deployment-plan" {
		access := GetWIFAccess(r.Context())
		identity := GetWIFIdentity(r.Context())
		if (access != nil && (identity == nil || identity.ActorID != "")) || !privilegedOrDevelopment(r, h.Development, models.RoleAdmin, models.RoleDeployer) {
			Error(w, r, 403, "RESOURCE_FORBIDDEN", "deployment resource access requires an administrative role")
			return false
		}
	}
	return true
}

func (h *ConnectedHandler) getResource(w http.ResponseWriter, r *http.Request, tenant, kind, id string) {
	if id == "" {
		h.listResources(w, r, tenant, kind)
		return
	}
	rec, e := h.Store.Get(r.Context(), tenant, kind, id)
	if e != nil {
		resourceError(w, r, e)
		return
	}
	w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
	JSON(w, 200, rec)
}

func (h *ConnectedHandler) listResources(w http.ResponseWriter, r *http.Request, tenant, kind string) {
	if h.resourcePage(w, r, tenant, kind) {
		return
	}
	records, e := h.Store.List(r.Context(), tenant, kind)
	if e != nil {
		resourceError(w, r, e)
		return
	}
	JSON(w, 200, records)
}

func (h *ConnectedHandler) putResource(w http.ResponseWriter, r *http.Request, tenant, kind, id string) {
	expected, e := revision(r)
	if e != nil {
		Error(w, r, 400, "INVALID_REVISION", "If-Match must be a revision")
		return
	}
	maxBody := h.maxControlBodyBytes()
	payload, e := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if e != nil {
		var mbe *http.MaxBytesError
		if errors.As(e, &mbe) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", formatBodyLimitMessage(maxBody))
			return
		}
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "could not read JSON body")
		return
	}
	if int64(len(payload)) > maxBody {
		Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", formatBodyLimitMessage(maxBody))
		return
	}
	if e = h.validate(r.Context(), tenant, kind, id, payload); e != nil {
		writeResourceValidationError(w, r, e)
		return
	}
	if kind == HookPolicyKind && expected != 0 && !h.checkHookPolicyReplacement(w, r, tenant, id, payload, expected) {
		return
	}
	rec, e := h.Store.Put(r.Context(), resources.Record{TenantID: tenant, Kind: kind, ID: id, Spec: payload}, expected)
	if e != nil {
		resourceError(w, r, e)
		return
	}
	if kind == AccessPolicyKind {
		h.invalidateAccessPolicyCache(tenant)
	}
	w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
	JSON(w, 200, rec)
}

func writeResourceValidationError(w http.ResponseWriter, r *http.Request, e error) {
	if errors.Is(e, errAccessPointUnavailable) {
		Error(w, r, 503, "RESOURCE_STORE_UNAVAILABLE", "a referenced resource could not be read")
		return
	}
	if field, ok := specErrorField(e); ok {
		JSON(w, 400, models.APIError{Code: "INVALID_SPEC", Message: e.Error(), Details: map[string]any{"field": field}, RequestID: GetRequestID(r.Context())})
		return
	}
	Error(w, r, 400, "INVALID_SPEC", e.Error())
}

func (h *ConnectedHandler) deleteResource(w http.ResponseWriter, r *http.Request, tenant, kind, id string) {
	expected, e := revision(r)
	if e != nil || expected == 0 {
		Error(w, r, 428, "REVISION_REQUIRED", "If-Match revision required")
		return
	}
	if e = h.Store.Delete(r.Context(), tenant, kind, id, expected); e != nil {
		resourceError(w, r, e)
		return
	}
	if kind == AccessPolicyKind {
		h.invalidateAccessPolicyCache(tenant)
	}
	w.WriteHeader(204)
}

func (h *ConnectedHandler) validate(ctx context.Context, tenant, kind, id string, raw []byte) error {
	if kind == governance.BindingKind {
		return h.validateAgentBinding(tenant, id, raw)
	}
	if kind == usageledger.PriceKind {
		_, e := usageledger.DecodePrice(id, raw)
		return e
	}
	if id == "" {
		return fmt.Errorf("resource id required")
	}
	switch kind {
	case AccessPointKind:
		_, e := h.validateAccessPoint(ctx, tenant, id, raw)
		return e
	case HookPolicyKind:
		return h.validateHookPolicy(ctx, tenant, id, raw)
	case AccessPolicyKind:
		return h.validateAccessPolicy(id, raw)
	case "model-surface":
		return h.validateModelSurface(ctx, tenant, id, raw)
	case "agent-connection":
		return h.validateAgentConnection(ctx, tenant, id, raw)
	case "network-profile":
		return validateNetworkProfile(tenant, id, raw)
	case "deployment-intent":
		return h.validateDeploymentIntent(ctx, tenant, id, raw)
	case "client-destination":
		return h.validateClientDestination(id, raw)
	case "tool-connection":
		return h.validateToolConnection(ctx, tenant, id, raw)
	default:
		return fmt.Errorf("unknown resource kind")
	}
}

func (h *ConnectedHandler) validateModelSurface(ctx context.Context, tenant, id string, raw []byte) error {
	var c ModelConnection
	if e := decodeSpec(raw, &c); e != nil {
		return e
	}
	if strings.ContainsAny(c.BillingProject, "\r\n /?#") {
		return fmt.Errorf("invalid billing project")
	}
	if c.Surface.ID != id {
		return fmt.Errorf("surface id mismatch")
	}
	if e := c.Surface.Validate(); e != nil {
		return e
	}
	if e := h.Quota.checkSecondsSurface(tenant, c.Surface); e != nil {
		return e
	}
	if e := validateCapacityPolicy(c); e != nil {
		return e
	}
	if c.Surface.Provider != nil {
		return h.validateProviderConnection(ctx, tenant, c, func(ref string) error {
			return h.checkNetworkRef(ctx, tenant, ref)
		})
	}
	if c.Auth != nil {
		return fmt.Errorf("auth applies only to provider surfaces; Google surfaces use identity_ref")
	}
	if e := h.Runtime.CheckDestination(tenant, c.IdentityRef, c.Surface.Origin); e != nil {
		return e
	}
	p, e := endpointpolicy.New(h.Runtime.Config.Network)
	if e != nil {
		return e
	}
	if e = p.ValidateURL(c.Surface.Origin); e != nil {
		return e
	}
	return h.checkNetworkRef(ctx, tenant, c.NetworkProfileRef)
}

func (h *ConnectedHandler) validateAgentConnection(ctx context.Context, tenant, id string, raw []byte) error {
	var c cloudagents.Connection
	if e := decodeSpec(raw, &c); e != nil {
		return e
	}
	if c.ID != id || c.TenantID != tenant {
		return fmt.Errorf("agent connection identity mismatch")
	}
	if e := c.ValidateWith(h.allowLoopback()); e != nil {
		return e
	}
	if e := h.checkAgentGovernanceRef(ctx, tenant, c); e != nil {
		return e
	}
	if e := h.Runtime.CheckDestination(tenant, c.IdentityRef, c.Endpoint); e != nil {
		return e
	}
	p, e := endpointpolicy.New(h.Runtime.Config.Network)
	if e != nil {
		return e
	}
	if e = p.ValidateURL(c.Endpoint); e != nil {
		return e
	}
	return h.checkNetworkRef(ctx, tenant, c.NetworkProfileRef)
}

func validateNetworkProfile(tenant, id string, raw []byte) error {
	var p networking.Profile
	if e := decodeSpec(raw, &p); e != nil {
		return e
	}
	if p.ID != id || p.TenantID != tenant {
		return fmt.Errorf("network profile identity mismatch")
	}
	return p.Validate()
}

func (h *ConnectedHandler) validateDeploymentIntent(ctx context.Context, tenant, id string, raw []byte) error {
	var intent deployment.Intent
	if e := decodeSpec(raw, &intent); e != nil {
		return e
	}
	if intent.ID != id {
		return fmt.Errorf("intent id mismatch")
	}
	if e := intent.Validate(); e != nil {
		return e
	}
	provider := h.Deployments[intent.ProviderRef]
	if provider == nil {
		return fmt.Errorf("deployment provider not configured")
	}
	binding, bindingErr := provider.Binding(tenant, intent.BindingID)
	if bindingErr != nil || binding.ResourceID != id {
		return fmt.Errorf("deployment binding does not own this tenant intent")
	}
	return h.checkNetworkRef(ctx, tenant, intent.NetworkProfileRef)
}

func (h *ConnectedHandler) validateClientDestination(id string, raw []byte) error {
	var d clientplex.Destination
	if e := decodeSpec(raw, &d); e != nil {
		return e
	}
	if d.ID != id || len(d.Protocols) == 0 {
		return fmt.Errorf("destination identity and protocols required")
	}
	if d.Availability != "configured" && d.Availability != "unverified" && d.Availability != "unavailable" {
		return fmt.Errorf("destination availability must be configured/unverified/unavailable until probed")
	}
	p, e := endpointpolicy.New(h.Runtime.Config.Network)
	if e != nil {
		return e
	}
	return p.ValidateURL(d.Endpoint)
}

func (h *ConnectedHandler) validateToolConnection(ctx context.Context, tenant, id string, raw []byte) error {
	var c ToolConnection
	if e := decodeSpec(raw, &c); e != nil {
		return e
	}
	if c.ID != id {
		return fmt.Errorf("tool connection id mismatch")
	}
	if e := h.validateToolAuth(ctx, tenant, c); e != nil {
		return e
	}
	if c.ClientRegistrationRef != "" {
		if e := h.validateToolClientRegistration(ctx, tenant, c.ClientRegistrationRef); e != nil {
			return e
		}
	}
	if c.Execution == nil || c.Issuer != "" || !reflect.DeepEqual(c.Client, toolauth.ClientProfile{}) || c.Execution.CredentialMode == toolexec.DelegatedOAuth {
		if e := toolauth.ValidateClientProfile(c.Client); e != nil {
			return e
		}
		if e := toolauth.ValidateConnection(toolauth.Connection{TenantID: tenant, ID: id, ResourceURL: c.ResourceURL, Issuer: c.Issuer}); e != nil {
			return e
		}
	}
	if c.Execution != nil {
		if e := h.validateToolExecution(tenant, id, c); e != nil {
			return e
		}
	}
	if e := validateToolSampling(c); e != nil {
		return e
	}
	p, e := endpointpolicy.New(h.Runtime.Config.Network)
	if e != nil {
		return e
	}
	if e = p.ValidateURL(c.ResourceURL); e != nil {
		return e
	}
	return h.checkNetworkRef(ctx, tenant, c.NetworkProfileRef)
}

func (h *ConnectedHandler) validateToolClientRegistration(ctx context.Context, tenant, ref string) error {
	record, e := h.Store.Get(ctx, tenant, clientplex.Kind, ref)
	if e != nil {
		return e
	}
	var registration clientplex.Registration
	if json.Unmarshal(record.Spec, &registration) != nil || registration.ID != ref {
		return fmt.Errorf("invalid referenced developer-client registration")
	}
	// Developer application identity and issuer-scoped OAuth profile
	// identity are distinct. Linking them does not require equal IDs.
	return nil
}

func (h *ConnectedHandler) validateToolExecution(tenant, id string, c ToolConnection) error {
	if c.Execution.CredentialMode == toolexec.DelegatedOAuth && c.Issuer == "" {
		return fmt.Errorf("delegated OAuth requires an exact issuer")
	}
	if c.Execution.ID != id || c.Execution.Endpoint != c.ResourceURL {
		return fmt.Errorf("execution identity and endpoint must match the saved connection")
	}
	if e := c.Execution.Validate(); e != nil {
		return e
	}
	if e := h.Quota.checkToolUsageConnection(tenant, c); e != nil {
		return e
	}
	if c.Execution.CredentialMode != toolexec.DelegatedOAuth && c.Execution.CredentialMode != toolexec.ConnectionAuth {
		if e := h.Runtime.CheckDestination(tenant, c.Execution.IdentityRef, c.ResourceURL); e != nil {
			return e
		}
		identity, e := h.Runtime.Identity(tenant, c.Execution.IdentityRef)
		if e != nil || identity.Type == "aws-default" || identity.Type == "aws-sts-web-identity" {
			return fmt.Errorf("managed tool execution requires an approved bearer credential adapter")
		}
	}
	return nil
}

func (h *ConnectedHandler) NetworkPlan(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	rec, e := h.Store.Get(r.Context(), tenant, "network-profile", idParam(r))
	if e != nil {
		resourceError(w, r, e)
		return
	}
	var p networking.Profile
	if e = json.Unmarshal(rec.Spec, &p); e != nil {
		resourceError(w, r, e)
		return
	}
	plan, e := networking.Plan(p)
	if e != nil {
		Error(w, r, 400, "INVALID_PLAN", e.Error())
		return
	}
	JSON(w, 200, plan)
}

func (h *ConnectedHandler) RegisterTool(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	if h.Tools == nil {
		Error(w, r, 503, "REGISTRATION_UNAVAILABLE", "configure outbound endpoint policy and secure credential storage")
		return
	}
	rec, e := h.Store.Get(r.Context(), tenant, "tool-connection", idParam(r))
	if e != nil {
		resourceError(w, r, e)
		return
	}
	var c ToolConnection
	if e = json.Unmarshal(rec.Spec, &c); e != nil {
		resourceError(w, r, e)
		return
	}
	if e = h.validate(r.Context(), tenant, "tool-connection", idParam(r), rec.Spec); e != nil {
		Error(w, r, 409, "CONNECTION_UNAVAILABLE", "saved tool connection references are unavailable")
		return
	}
	expected := uint64(0)
	prior, readErr := h.Store.Get(r.Context(), tenant, "oauth-registration", c.ID)
	if readErr == nil {
		expected = prior.Revision
	} else if !errors.Is(readErr, resources.ErrNotFound) {
		resourceError(w, r, readErr)
		return
	}
	registration, e := h.Tools.Prepare(r.Context(), toolauth.Connection{TenantID: tenant, ID: c.ID, ResourceURL: c.ResourceURL, Issuer: c.Issuer}, c.Client)
	if e != nil {
		Error(w, r, 502, "REGISTRATION_FAILED", e.Error())
		return
	}
	current, readErr := h.Store.Get(r.Context(), tenant, "tool-connection", c.ID)
	if readErr != nil || current.Revision != rec.Revision {
		Error(w, r, 409, "CONNECTION_CHANGED", "tool connection changed during OAuth registration; retry with its current revision")
		return
	}
	saved, e := h.Store.Put(r.Context(), resources.Record{TenantID: tenant, Kind: "oauth-registration", ID: c.ID, Spec: registration.CopyJSON()}, expected)
	if e != nil {
		resourceError(w, r, e)
		return
	}
	JSON(w, 200, saved)
}

func (h *ConnectedHandler) ModelOperations(w http.ResponseWriter, r *http.Request) {
	if provider := r.URL.Query().Get("provider"); provider != "" {
		descriptor, ok := modelapi.ProviderByID(provider)
		if !ok {
			Error(w, r, 404, "NOT_FOUND", "unknown model provider")
			return
		}
		JSON(w, 200, descriptor)
		return
	}
	JSON(w, 200, modelapi.Operations())
}
