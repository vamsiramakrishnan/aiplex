package main

import (
	"encoding/json"
	"reflect"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/envoylite"
	"github.com/vamsiramakrishnan/aiplex/pkg/identitydiscover"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/roster"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolauth"
	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
	sdk "github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

type toolAuthorizationStartRequest struct {
	RedirectURI string `json:"redirect_uri,omitempty"`
}

type oauthAuthorizationStartRequest struct {
	RedirectURI string `json:"redirect_uri,omitempty"`
}

type toolCallRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  map[string]any  `json:"params,omitempty"`
}

type a2aGatewayRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  map[string]any  `json:"params,omitempty"`
}

func addWave4Types(types map[string]reflect.Type) {
	registerIAMAndTenantTypes(types)
	registerObservabilityAndRunTypes(types)
	registerToolAndAgentTypes(types)
	registerGovernanceAndIdentityTypes(types)
	addTrustTypes(types)
}

func registerIAMAndTenantTypes(types map[string]reflect.Type) {
	types["WhoAmI"] = reflect.TypeFor[models.ResolvedAccess]()
	types["TenantSpec"] = reflect.TypeFor[tenants.Spec]()
	types["TenantView"] = reflect.TypeFor[api.TenantView]()
	types["TenantSummary"] = reflect.TypeFor[sdk.TenantSummary]()
	types["TenantListResponse"] = reflect.TypeFor[sdk.TenantListResponse]()
	types["CurrentTenantResponse"] = reflect.TypeFor[sdk.CurrentTenantResponse]()
	types["PlatformPosture"] = reflect.TypeFor[sdk.PlatformPosture]()
	types["SubsystemProbe"] = reflect.TypeFor[sdk.SubsystemProbe]()
	types["PlatformPostureReport"] = reflect.TypeFor[sdk.PlatformPostureReport]()
	types["ReadinessReport"] = reflect.TypeFor[sdk.ReadinessReport]()
	types["MDMCatalog"] = reflect.TypeFor[mdm.CatalogInfo]()
	types["MDMRenderRequest"] = reflect.TypeFor[mdm.Request]()
	types["MDMBundle"] = reflect.TypeFor[mdm.Bundle]()
	types["EnvoyLiteRequest"] = reflect.TypeFor[envoylite.Request]()
	types["EnvoyLiteBundle"] = reflect.TypeFor[envoylite.Bundle]()
}

func registerObservabilityAndRunTypes(types map[string]reflect.Type) {
	types["DashboardStats"] = reflect.TypeFor[models.DashboardStats]()
	types["PolicyDenial"] = reflect.TypeFor[models.PolicyDenial]()
	types["PolicyDenialsPage"] = reflect.TypeFor[sdk.PolicyDenialsPage]()
	types["OverviewAccessPointList"] = reflect.TypeFor[api.OverviewAccessPointList]()
	types["OverviewAccessPoint"] = reflect.TypeFor[api.OverviewAccessPoint]()
	types["OverviewSubjectPage"] = reflect.TypeFor[api.OverviewSubjectPage]()
	types["OverviewSubjectDetail"] = reflect.TypeFor[api.OverviewSubjectDetail]()
	types["OverviewConnect"] = reflect.TypeFor[api.OverviewConnect]()
	types["OperatorWarning"] = reflect.TypeFor[api.OperatorWarning]()
	types["OverviewDiagnostics"] = reflect.TypeFor[api.OverviewDiagnostics]()
	types["MarketplaceCatalogPage"] = reflect.TypeFor[marketplace.CatalogPage]()
	types["MarketplaceAnalyticsReport"] = reflect.TypeFor[marketplace.AnalyticsReport]()
	types["ExecutionRun"] = reflect.TypeFor[models.ExecutionRun]()
	types["RunsPage"] = reflect.TypeFor[sdk.RunsPage]()
	types["RunsHealth"] = reflect.TypeFor[sdk.RunsHealth]()
	types["ExecutionEvent"] = reflect.TypeFor[models.ExecutionEvent]()
	types["OperatorAudit"] = reflect.TypeFor[models.OperatorAudit]()
	types["CancelRunRequest"] = reflect.TypeFor[api.CancelBody]()
	types["SignalRunRequest"] = reflect.TypeFor[api.SignalBody]()
}

func registerToolAndAgentTypes(types map[string]reflect.Type) {
	types["Delegation"] = reflect.TypeFor[models.Delegation]()
	types["DelegationsPage"] = reflect.TypeFor[sdk.DelegationsPage]()
	types["DelegationChain"] = reflect.TypeFor[models.DelegationChain]()
	types["SkillInvocation"] = reflect.TypeFor[models.SkillInvocation]()
	types["RecordSkillInvocationRequest"] = reflect.TypeFor[sdk.RecordSkillInvocationRequest]()
	types["SharedAgent"] = reflect.TypeFor[sdk.SharedAgent]()
	types["SharedAgentInvokeInput"] = reflect.TypeFor[sdk.SharedAgentInvokeInput]()
	types["SharedAgentInvokeResult"] = reflect.TypeFor[sdk.SharedAgentInvokeResult]()
	types["GatewayAgentCard"] = reflect.TypeFor[a2aprotocol.AgentCard]()
	types["A2AGatewayRPCRequest"] = reflect.TypeFor[a2aGatewayRPCRequest]()
	types["A2AGatewayRPCResponse"] = reflect.TypeFor[sdk.A2AGatewayRPCResponse]()
	types["ToolConnection"] = reflect.TypeFor[sdk.ToolConnection]()
	types["ToolConnectionRecord"] = reflect.TypeFor[sdk.ToolConnectionRecord]()
	types["ToolCallRequest"] = reflect.TypeFor[toolCallRequest]()
	types["ToolCallResult"] = reflect.TypeFor[sdk.ToolCallResult]()
	types["ToolRulesTestRequest"] = reflect.TypeFor[api.ToolRulesTestRequest]()
	types["ToolRulesTestResult"] = reflect.TypeFor[api.ToolRulesTestResult]()
	types["ToolAuthorizationStartRequest"] = reflect.TypeFor[toolAuthorizationStartRequest]()
	types["ToolAuthorizationChallenge"] = reflect.TypeFor[toolauth.AuthorizationChallenge]()
	types["ToolAuthorizationResponse"] = reflect.TypeFor[toolauth.AuthorizationResponse]()
	types["ToolAuthorizationSessionInfo"] = reflect.TypeFor[toolauth.SessionInfo]()
}

func registerGovernanceAndIdentityTypes(types map[string]reflect.Type) {
	types["AuditEvent"] = reflect.TypeFor[audit.Event]()
	types["AuditPage"] = reflect.TypeFor[audit.Page]()
	types["AuditExportTrailer"] = reflect.TypeFor[audit.ExportTrailer]()
	types["AlertEventCatalog"] = reflect.TypeFor[sdk.AlertEventCatalog]()
	types["AlertWebhookSpec"] = reflect.TypeFor[alerts.WebhookSpec]()
	types["AlertWebhookRecord"] = reflect.TypeFor[sdk.AlertWebhookRecord]()
	types["AlertDeliveryResult"] = reflect.TypeFor[alerts.DeliveryResult]()
	types["BudgetAdjustment"] = reflect.TypeFor[budgets.Adjustment]()
	types["BudgetAdjustmentRecord"] = reflect.TypeFor[sdk.BudgetAdjustmentRecord]()
	types["BudgetTopUpRequest"] = reflect.TypeFor[sdk.BudgetTopUpRequest]()
	types["BulkBudgetAdjustmentsRequest"] = reflect.TypeFor[api.BulkBudgetAdjustmentsRequest]()
	types["BulkBudgetAdjustmentsReceipt"] = reflect.TypeFor[api.BulkBudgetAdjustmentsReceipt]()
	types["LicensedRosterSeat"] = reflect.TypeFor[roster.Seat]()
	types["LicensedRosterList"] = reflect.TypeFor[api.LicensedRosterList]()
	types["LicensedRosterSyncRequest"] = reflect.TypeFor[api.LicensedRosterSyncRequest]()
	types["LicensedRosterSyncReceipt"] = reflect.TypeFor[api.LicensedRosterSyncReceipt]()
	types["LicensedRosterDeleteReceipt"] = reflect.TypeFor[api.LicensedRosterDeleteReceipt]()
	types["PriceCatalogEntry"] = reflect.TypeFor[pricecatalog.Entry]()
	types["PriceCatalogSearchResponse"] = reflect.TypeFor[sdk.PriceCatalogSearchResponse]()
	types["PriceCatalogImportRequest"] = reflect.TypeFor[sdk.PriceCatalogImportRequest]()
	types["PriceCatalogImportResponse"] = reflect.TypeFor[sdk.PriceCatalogImportResponse]()
	types["EgressEvaluateRequest"] = reflect.TypeFor[egresscallout.EvaluateRequest]()
	types["EgressEvaluateResponse"] = reflect.TypeFor[egresscallout.EvaluateResponse]()
	types["EgressSettleRequest"] = reflect.TypeFor[egresscallout.SettleRequest]()
	types["EgressSettleResponse"] = reflect.TypeFor[egresscallout.SettleResponse]()
	types["LoginDiscovery"] = reflect.TypeFor[identityplex.LoginDiscovery]()
	types["OIDCDiscoveryRequest"] = reflect.TypeFor[sdk.OIDCDiscoveryRequest]()
	types["OIDCDiscoveryResult"] = reflect.TypeFor[identitydiscover.Result]()
	types["OIDCDiscoveryResponse"] = reflect.TypeFor[sdk.OIDCDiscoveryResponse]()
	types["OAuthProfile"] = reflect.TypeFor[identityplex.OAuthProfile]()
	types["OAuthProfileRecord"] = reflect.TypeFor[sdk.OAuthProfileRecord]()
	types["OAuthAuthorizationStartRequest"] = reflect.TypeFor[oauthAuthorizationStartRequest]()
	types["OAuthAuthorizationStart"] = reflect.TypeFor[sdk.OAuthAuthorizationStart]()
	types["OAuthAuthorizationCallbackRequest"] = reflect.TypeFor[sdk.OAuthAuthorizationCallbackRequest]()
	types["OAuthSessionStatus"] = reflect.TypeFor[identityplex.OAuthSessionStatus]()
	types["UserIdentityPresetCatalog"] = reflect.TypeFor[sdk.UserIdentityPresetCatalog]()
	types["UserProviderRequest"] = reflect.TypeFor[userfederation.ProviderRequest]()
	types["UserProviderView"] = reflect.TypeFor[api.UserProviderView]()
	types["UserVerifyRequest"] = reflect.TypeFor[api.UserVerifyRequest]()
	types["UserVerifyResponse"] = reflect.TypeFor[api.UserVerifyResponse]()
	types["UserIdentityPlan"] = reflect.TypeFor[userfederation.Plan]()
	types["InvalidateRequest"] = reflect.TypeFor[api.InvalidateRequest]()
	types["InvalidateResponse"] = reflect.TypeFor[api.InvalidateResponse]()
	types["AgentIdentityPresetCatalog"] = reflect.TypeFor[sdk.AgentIdentityPresetCatalog]()
	types["AgentBindingRequest"] = reflect.TypeFor[agentfederation.BindingRequest]()
	types["BindingView"] = reflect.TypeFor[api.BindingView]()
	types["AgentVerifyRequest"] = reflect.TypeFor[api.VerifyRequest]()
	types["AgentVerifyResponse"] = reflect.TypeFor[api.VerifyResponse]()
	types["AgentIdentityPlan"] = reflect.TypeFor[agentfederation.Plan]()
}

func addCompositeSchemas(schemas object) {
	schemas["AuditExportLine"] = object{
		"oneOf":       []any{ref("AuditEvent"), ref("AuditExportTrailer")},
		"description": "One NDJSON line from GET /api/v1/audit/export. Streams end with an AuditExportTrailer whose export_status is complete, truncated, or error.",
	}
	schemas["AlertWebhookList"] = object{
		"type":       "object",
		"required":   []string{"webhooks"},
		"properties": object{"webhooks": array(ref("AlertWebhookRecord"))},
	}
	schemas["ExecutionEventList"] = object{
		"type":       "object",
		"required":   []string{"events"},
		"properties": object{"events": array(ref("ExecutionEvent"))},
	}
	schemas["OperatorAuditList"] = object{
		"type":       "object",
		"required":   []string{"audit"},
		"properties": object{"audit": array(ref("OperatorAudit"))},
	}
	schemas["SharedAgentList"] = object{
		"type":       "object",
		"required":   []string{"shared_agents"},
		"properties": object{"shared_agents": array(ref("SharedAgent"))},
	}
	schemas["OAuthProfileList"] = array(ref("OAuthProfileRecord"))
	schemas["UserProviderViewList"] = array(ref("UserProviderView"))
	schemas["BindingViewList"] = array(ref("BindingView"))
	schemas["SkillInvocationList"] = array(ref("SkillInvocation"))
}

func priceCatalogTierSchema() *jsonschema.Schema {
	str := &jsonschema.Schema{Type: "string"}
	return &jsonschema.Schema{
		Type:     "object",
		Required: []string{"above_input_tokens", "rates"},
		Properties: map[string]*jsonschema.Schema{
			"above_input_tokens": {Type: "integer", Format: "int64"},
			"rates": {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"input":          str,
					"output":         str,
					"cache_read":     str,
					"cache_write":    str,
					"cache_write_1h": str,
					"input_audio":    str,
					"input_image":    str,
					"input_video":    str,
					"output_audio":   str,
					"output_image":   str,
				},
			},
		},
	}
}
