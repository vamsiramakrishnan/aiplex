package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/capability"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

func auditCanonicalURI(tenant, kind, resID string) string {
	if tenant == "" || resID == "" {
		return ""
	}
	var plane string
	switch kind {
	case "model_surface", "llm_route", "llm_provider":
		plane = capability.PlaneModel
	case "tool_connection":
		plane = capability.PlaneTool
	case "skill":
		plane = capability.PlaneSkill
	case "agent_connection", "shared_agent", "agent":
		plane = capability.PlaneAgent
	case "memory_namespace":
		plane = capability.PlaneMemory
	case "access_point":
		plane = capability.PlaneAccessPoint
	case "budget":
		plane = capability.PlaneBudget
	case "access_policy", "hook_policy":
		plane = capability.PlanePolicy
	case "execution_run":
		plane = capability.PlaneRun
	case "workspace_attestation":
		plane = capability.PlaneWorkspace
	case "elevation_request":
		plane = capability.PlaneApproval
	case "alert_webhook":
		plane = capability.PlaneAlert
	case "deployment_plan", "deployment_intent":
		plane = capability.PlaneDeployment
	case "delegation":
		plane = capability.PlaneDelegation
	case "client_registration":
		plane = capability.PlaneClient
	default:
		return ""
	}
	return capability.FormatCanonical(tenant, plane, resID)
}

// AuditLogWithStore logs and persists every control-plane mutation (POST, PUT,
// PATCH, DELETE) with verified principal, actor, tenant, request_id, and
// trace_id. Data-plane calls (/ap/*, /otlp/*) are skipped because they are
// recorded in the usage ledger. Payloads and secrets are never persisted.
// ruleOf returns the rule of a request's route, or false if it has none.
//
// A change is answered once its event is stored. The events of refused requests
// and of calls are stored in the background, so that they cost neither a slot nor
// a database connection each.
func AuditLogWithStore(writer *AuditWriter, tenant TenantResolver, ruleOf func(*http.Request) (RouteRule, bool)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			kind, resID, action, skip := audit.ClassifyMutation(r.Method, r.URL.Path)
			rule, ok := ruleOf(r)
			if skip || !ok || rule.Access == RoutePublic {
				next.ServeHTTP(w, r)
				return
			}
			start := time.Now().UTC()
			rc := &responseCapture{ResponseWriter: w, statusCode: http.StatusOK}
			next.ServeHTTP(rc, r)

			if rule.Access == RouteInternal && rc.statusCode == http.StatusUnauthorized {
				// Whoever does not know the secret of a callback is nobody, and no
				// rate limit bounds how many such requests there are.
				return
			}
			durationMS := time.Since(start).Milliseconds()
			principalID := extractOwner(r)
			actorID := ""
			if id := GetWIFIdentity(r.Context()); id != nil {
				actorID = id.ActorID
			}
			tenantID := audit.PlatformAuditTenant
			if tenant != nil {
				if resolved, err := tenant(r); err == nil && resolved != "" {
					tenantID = resolved
				}
			}
			ev := audit.Event{
				ID:           audit.NewID(),
				Timestamp:    start,
				TenantID:     tenantID,
				PrincipalID:  principalID,
				ActorID:      actorID,
				Method:       r.Method,
				Path:         r.URL.Path,
				Action:       action,
				ResourceKind: kind,
				ResourceID:   resID,
				CanonicalURI: auditCanonicalURI(tenantID, kind, resID),
				StatusCode:   rc.statusCode,
				DurationMS:   durationMS,
				RequestID:    GetRequestID(r.Context()),
				TraceID:      telemetry.TraceID(r.Context()),
			}
			if ev.StatusCode < 400 && !rule.Gateway {
				writer.RecordChange(r.Context(), ev)
			} else {
				writer.Record(ev)
			}
			log.Info().
				Str("audit", "mutation").
				Str("audit_id", ev.ID).
				Str("tenant_id", ev.TenantID).
				Str("request_id", ev.RequestID).
				Str("trace_id", ev.TraceID).
				Str("method", ev.Method).
				Str("path", ev.Path).
				Str("principal_id", ev.PrincipalID).
				Str("actor_id", ev.ActorID).
				Int("status", ev.StatusCode).
				Int64("duration_ms", ev.DurationMS).
				Str("resource_kind", ev.ResourceKind).
				Str("resource_id", ev.ResourceID).
				Str("action", ev.Action).
				Msg("audit event")
		})
	}
}

// AuditHandler exposes tenant-scoped audit query, signed chain checkpoints, and NDJSON SIEM export.
type AuditHandler struct {
	Store  audit.Store
	Tenant TenantResolver
	Signer *receipts.Ed25519Signer
}

// Mount registers /api/v1/audit, /api/v1/audit/checkpoint, and /api/v1/audit/export.
func (h *AuditHandler) Mount(r chi.Router) {
	r.Route("/audit", func(r chi.Router) {
		r.Get("/", h.List)
		r.Get("/checkpoint", h.Checkpoint)
		r.Get("/export", h.Export)
	})
}

func (h *AuditHandler) parseFilter(r *http.Request) (audit.Filter, error) {
	q := r.URL.Query()
	f := audit.Filter{
		ResourceKind: q.Get("resource_kind"),
		ResourceID:   q.Get("resource_id"),
		Action:       q.Get("action"),
		PrincipalID:  q.Get("principal_id"),
		Query:        q.Get("q"),
		Cursor:       q.Get("cursor"),
	}
	if raw := q.Get("status_code"); raw != "" {
		code, err := strconv.Atoi(raw)
		if err != nil || code < 100 || code > 599 {
			return f, errors.New("status_code must be a valid HTTP status code")
		}
		f.StatusCode = code
	}
	if raw := q.Get("limit"); raw != "" {
		lim, err := strconv.Atoi(raw)
		if err != nil {
			return f, errors.New("limit must be an integer")
		}
		f.Limit = lim
	}
	if raw := q.Get("since"); raw != "" {
		ts, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return f, errors.New("since must be RFC3339")
		}
		f.Since = ts
	}
	if raw := q.Get("until"); raw != "" {
		ts, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return f, errors.New("until must be RFC3339")
		}
		f.Until = ts
	}
	return f, nil
}

// List returns cursor-paginated control-plane audit events for the caller's tenant.
// GET /api/v1/audit (operator/tenant)
func (h *AuditHandler) List(w http.ResponseWriter, r *http.Request) {
	tenantID, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "AUDIT_UNAVAILABLE", "audit store unavailable")
		return
	}
	f, err := h.parseFilter(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_FILTER", err.Error())
		return
	}
	page, err := h.Store.List(r.Context(), tenantID, f)
	if errors.Is(err, audit.ErrInvalidFilter) {
		Error(w, r, http.StatusBadRequest, "INVALID_FILTER", err.Error())
		return
	}
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "could not query audit log")
		return
	}
	JSON(w, http.StatusOK, page)
}

// Checkpoint returns a signed snapshot of the tenant's latest tamper-evident audit hash-chain head.
// GET /api/v1/audit/checkpoint (operator/tenant)
func (h *AuditHandler) Checkpoint(w http.ResponseWriter, r *http.Request) {
	tenantID, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	if h.Store == nil || h.Signer == nil {
		Error(w, r, http.StatusServiceUnavailable, "AUDIT_CHECKPOINT_UNAVAILABLE", "audit checkpoint signing is unavailable")
		return
	}
	chStore, ok := h.Store.(audit.ChainHeadStore)
	if !ok {
		Error(w, r, http.StatusServiceUnavailable, "AUDIT_CHECKPOINT_UNAVAILABLE", "audit store does not support hash-chain checkpoints")
		return
	}
	head, err := chStore.ChainHead(r.Context(), tenantID)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "AUDIT_CHECKPOINT_UNAVAILABLE", "could not read audit chain head")
		return
	}
	cp, err := h.Signer.SignChainHead(head)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "AUDIT_CHECKPOINT_UNAVAILABLE", "could not sign audit checkpoint")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, cp)
}

// Export streams matching control-plane audit events as NDJSON for SIEM ingestion.
// GET /api/v1/audit/export (admin/tenant)
func (h *AuditHandler) Export(w http.ResponseWriter, r *http.Request) {
	tenantID, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "AUDIT_UNAVAILABLE", "audit store unavailable")
		return
	}
	f, err := h.parseFilter(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_FILTER", err.Error())
		return
	}
	f.Limit = audit.MaxLimit
	firstPage, err := h.Store.List(r.Context(), tenantID, f)
	if errors.Is(err, audit.ErrInvalidFilter) {
		Error(w, r, http.StatusBadRequest, "INVALID_FILTER", err.Error())
		return
	}
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "AUDIT_UNAVAILABLE", "could not export audit log")
		return
	}
	var signer audit.ExportSigner
	if h.Signer != nil {
		signer = h.Signer
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="aiplex-audit-`+tenantID+`.ndjson"`)
	w.WriteHeader(http.StatusOK)
	if _, err := audit.WriteSignedExportNDJSON(r.Context(), h.Store, tenantID, f, firstPage, w, signer); err != nil {
		log.Error().Err(err).Str("tenant_id", tenantID).Str("request_id", GetRequestID(r.Context())).Msg("audit export interrupted")
	}
}
