package main

func init() {
	operations = append(operations, wave4Operations()...)
}

func wave4Operations() []operation {
	var all []operation
	all = append(all, iamAndTenantOperations()...)
	all = append(all, overviewAndMarketplaceOperations()...)
	all = append(all, dashboardAndRunOperations()...)
	all = append(all, auditAlertAdjustmentOperations()...)
	all = append(all, catalogEgressIntegrationOperations()...)
	all = append(all, identityOAuthOperations()...)
	all = append(all, delegationAgentToolSkillOperations()...)
	return all
}

func iamAndTenantOperations() []operation {
	return []operation{
		{ID: "getIdentity", Method: "get", Path: "/api/v1/iam/whoami", Access: "authenticated", Response: "WhoAmI", Go: "GetIdentity", Python: "whoami", TypeScript: "whoami", Description: "Resolve the caller's verified identity, roles, scopes, tenant status, groups_known, and token expiration."},
		{ID: "getCurrentTenant", Method: "get", Path: "/api/v1/tenant", Access: "authenticated", Response: "CurrentTenantResponse", Go: "CurrentTenant", Python: "current_tenant", TypeScript: "currentTenant"},
		{ID: "listTenants", Method: "get", Path: "/api/v1/tenants", Access: "admin", Response: "TenantListResponse", Go: "ListTenants", Python: "list_tenants", TypeScript: "listTenants", Query: []string{"q"}, TenantUnscoped: true},
		{ID: "getTenant", Method: "get", Path: "/api/v1/tenants/{id}", Access: "admin", Response: "TenantView", Go: "GetTenant", Python: "get_tenant", TypeScript: "getTenant", TenantUnscoped: true},
		{ID: "putTenant", Method: "put", Path: "/api/v1/tenants/{id}", Access: "admin", Response: "TenantView", Request: "TenantSpec", Go: "PutTenant", Python: "put_tenant", TypeScript: "putTenant", IfMatch: ifMatchCreateOrReplace, ETag: true, TenantUnscoped: true},
		{ID: "deleteTenant", Method: "delete", Path: "/api/v1/tenants/{id}", Access: "admin", Go: "DeleteTenant", Python: "delete_tenant", TypeScript: "deleteTenant", IfMatch: ifMatchRequired, TenantUnscoped: true},
		{ID: "getTenantSummary", Method: "get", Path: "/api/v1/tenants/{id}/summary", Access: "admin", Response: "TenantSummary", Go: "GetTenantSummary", Python: "get_tenant_summary", TypeScript: "getTenantSummary", TenantUnscoped: true},
	}
}

func overviewAndMarketplaceOperations() []operation {
	return []operation{
		{ID: "listOverviewSubjects", Method: "get", Path: "/api/v1/overview/subjects", Access: "operator", Response: "OverviewSubjectPage", Go: "ListOverviewSubjects", Python: "list_overview_subjects", TypeScript: "listOverviewSubjects", Query: []string{"kind", "since", "limit", "cursor"}},
		{ID: "getOverviewSubject", Method: "get", Path: "/api/v1/overview/subjects/{kind}/{id}", Access: "operator", Response: "OverviewSubjectDetail", Go: "GetOverviewSubject", Python: "get_overview_subject", TypeScript: "getOverviewSubject", Query: []string{"since"}},
		{ID: "listOverviewAccessPoints", Method: "get", Path: "/api/v1/overview/access-points", Access: "operator", Response: "OverviewAccessPointList", Go: "ListOverviewAccessPoints", Python: "list_overview_access_points", TypeScript: "listOverviewAccessPoints", Query: []string{"limit", "cursor"}},
		{ID: "getOverviewAccessPoint", Method: "get", Path: "/api/v1/overview/access-points/{id}", Access: "operator", Response: "OverviewAccessPoint", Go: "GetOverviewAccessPoint", Python: "get_overview_access_point", TypeScript: "getOverviewAccessPoint", Query: []string{"since"}},
		{ID: "connectAccessPoint", Method: "get", Path: "/api/v1/overview/access-points/{id}/connect", Access: "authenticated", Response: "OverviewConnect", Go: "ConnectAccessPoint", Python: "connect_access_point", TypeScript: "connectAccessPoint", Query: []string{"client", "group", "group_source"}},
		{ID: "getOverviewDiagnostics", Method: "get", Path: "/api/v1/overview/diagnostics", Access: "operator", Response: "OverviewDiagnostics", Go: "GetOverviewDiagnostics", Python: "get_overview_diagnostics", TypeScript: "getOverviewDiagnostics"},
		{ID: "listMarketplace", Method: "get", Path: "/api/v1/marketplace", Access: "authenticated", Response: "MarketplaceCatalogPage", Go: "ListMarketplace", Python: "list_marketplace", TypeScript: "listMarketplace", Query: []string{"plane", "q", "tag", "min_trust_tier", "visibility", "include_unadmitted", "limit", "offset"}},
		{ID: "getMarketplaceAnalytics", Method: "get", Path: "/api/v1/marketplace/analytics", Access: "operator", Response: "MarketplaceAnalyticsReport", Go: "GetMarketplaceAnalytics", Python: "get_marketplace_analytics", TypeScript: "getMarketplaceAnalytics", Query: []string{"plane", "resource_id", "since", "until", "include_reported", "limit"}},
	}
}

func dashboardAndRunOperations() []operation {
	return []operation{
		{ID: "getDashboardStats", Method: "get", Path: "/api/v1/dashboard/stats", Access: "admin", Response: "DashboardStats", Go: "GetDashboardStats", Python: "get_dashboard_stats", TypeScript: "getDashboardStats", TenantUnscoped: true},
		{ID: "listPolicyDenials", Method: "get", Path: "/api/v1/dashboard/denials", Access: "admin", Response: "PolicyDenialsPage", Go: "ListPolicyDenialsPage", Python: "list_policy_denials", TypeScript: "listPolicyDenials", Query: []string{"limit", "cursor"}, TenantUnscoped: true},
		{ID: "recordPolicyDenial", Method: "post", Path: "/api/v1/dashboard/denials", Access: "admin", Response: "PolicyDenial", Request: "PolicyDenial", Go: "RecordPolicyDenial", Python: "record_policy_denial", TypeScript: "recordPolicyDenial", Success: "201", TenantUnscoped: true},
		{ID: "listRuns", Method: "get", Path: "/api/v1/runs", Access: "operator", Response: "RunsPage", Go: "ListRunsPage", Python: "list_runs", TypeScript: "listRuns", Query: []string{"tenant_id", "agent_id", "has_unknown_effects", "has_obligations", "limit", "cursor"}, TenantUnscoped: true},
		{ID: "getRunsHealth", Method: "get", Path: "/api/v1/runs/_health", Access: "operator", Response: "RunsHealth", Go: "GetRunsHealth", Python: "get_runs_health", TypeScript: "getRunsHealth", TenantUnscoped: true},
		{ID: "getRun", Method: "get", Path: "/api/v1/runs/{run_id}", Access: "operator", Response: "ExecutionRun", Go: "GetRun", Python: "get_run", TypeScript: "getRun", TenantUnscoped: true},
		{ID: "listRunEvents", Method: "get", Path: "/api/v1/runs/{run_id}/events", Access: "operator", Response: "ExecutionEventList", Go: "ListRunEvents", Python: "list_run_events", TypeScript: "listRunEvents", Query: []string{"from_seq", "limit"}, TenantUnscoped: true},
		{ID: "listRunEffects", Method: "get", Path: "/api/v1/runs/{run_id}/effects", Access: "operator", Response: "ExecutionEventList", Go: "ListRunEffects", Python: "list_run_effects", TypeScript: "listRunEffects", TenantUnscoped: true},
		{ID: "listRunObligations", Method: "get", Path: "/api/v1/runs/{run_id}/obligations", Access: "operator", Response: "ExecutionEventList", Go: "ListRunObligations", Python: "list_run_obligations", TypeScript: "listRunObligations", TenantUnscoped: true},
		{ID: "listRunBudgets", Method: "get", Path: "/api/v1/runs/{run_id}/budgets", Access: "operator", Response: "ExecutionEventList", Go: "ListRunBudgets", Python: "list_run_budgets", TypeScript: "listRunBudgets", TenantUnscoped: true},
		{ID: "listRunOperatorAudit", Method: "get", Path: "/api/v1/runs/{run_id}/operator-audit", Access: "operator", Response: "OperatorAuditList", Go: "ListRunOperatorAudit", Python: "list_run_operator_audit", TypeScript: "listRunOperatorAudit", TenantUnscoped: true},
		{ID: "redriveRun", Method: "post", Path: "/api/v1/runs/{run_id}/redrive", Access: "operator", Go: "RedriveRun", Python: "redrive_run", TypeScript: "redriveRun", Headers: []string{"Idempotency-Key"}, Success: "202", TenantUnscoped: true},
		{ID: "reconcileRun", Method: "post", Path: "/api/v1/runs/{run_id}/reconcile", Access: "operator", Go: "ReconcileRun", Python: "reconcile_run", TypeScript: "reconcileRun", Headers: []string{"Idempotency-Key"}, Success: "202", TenantUnscoped: true},
		{ID: "cancelRun", Method: "post", Path: "/api/v1/runs/{run_id}/cancel", Access: "operator", Request: "CancelRunRequest", Go: "CancelRun", Python: "cancel_run", TypeScript: "cancelRun", Headers: []string{"Idempotency-Key"}, Success: "202", TenantUnscoped: true},
		{ID: "signalRun", Method: "post", Path: "/api/v1/runs/{run_id}/signal", Access: "operator", Request: "SignalRunRequest", Go: "SignalRun", Python: "signal_run", TypeScript: "signalRun", Headers: []string{"Idempotency-Key"}, Success: "202", TenantUnscoped: true},
		{ID: "compensateRun", Method: "post", Path: "/api/v1/runs/{run_id}/compensate", Access: "operator", Go: "CompensateRun", Python: "compensate_run", TypeScript: "compensateRun", Headers: []string{"Idempotency-Key"}, Success: "202", TenantUnscoped: true},
		{ID: "compactRun", Method: "post", Path: "/api/v1/runs/{run_id}/compact", Access: "operator", Go: "CompactRun", Python: "compact_run", TypeScript: "compactRun", Headers: []string{"Idempotency-Key"}, Success: "202", TenantUnscoped: true},
	}
}

func auditAlertAdjustmentOperations() []operation {
	return []operation{
		{ID: "listAuditEvents", Method: "get", Path: "/api/v1/audit", Access: "operator", Response: "AuditPage", Go: "ListAuditEvents", Python: "list_audit_events", TypeScript: "listAuditEvents", Query: []string{"resource_kind", "resource_id", "action", "principal_id", "q", "status_code", "since", "until", "limit", "cursor"}},
		{ID: "exportAuditEvents", Method: "get", Path: "/api/v1/audit/export", Access: "admin", Response: "AuditExportLine", ContentType: "application/x-ndjson", Go: "ExportAuditEvents", Python: "export_audit_events", TypeScript: "exportAuditEvents", Query: []string{"resource_kind", "resource_id", "action", "principal_id", "q", "status_code", "since", "until", "cursor"}},
		{ID: "listAlertEventTypes", Method: "get", Path: "/api/v1/alerts/event-types", Access: "authenticated", Response: "AlertEventCatalog", Go: "ListAlertEventTypes", Python: "list_alert_event_types", TypeScript: "listAlertEventTypes"},
		{ID: "listAlertWebhooks", Method: "get", Path: "/api/v1/alerts/webhooks", Access: "operator", Response: "AlertWebhookList", Go: "ListAlertWebhooks", Python: "list_alert_webhooks", TypeScript: "listAlertWebhooks"},
		{ID: "getAlertWebhook", Method: "get", Path: "/api/v1/alerts/webhooks/{id}", Access: "operator", Response: "AlertWebhookRecord", Go: "GetAlertWebhook", Python: "get_alert_webhook", TypeScript: "getAlertWebhook", ETag: true},
		{ID: "putAlertWebhook", Method: "put", Path: "/api/v1/alerts/webhooks/{id}", Access: "admin", Response: "AlertWebhookRecord", Request: "AlertWebhookSpec", Go: "PutAlertWebhook", Python: "put_alert_webhook", TypeScript: "putAlertWebhook", IfMatch: ifMatchCreateOrReplace, ETag: true},
		{ID: "deleteAlertWebhook", Method: "delete", Path: "/api/v1/alerts/webhooks/{id}", Access: "admin", Go: "DeleteAlertWebhook", Python: "delete_alert_webhook", TypeScript: "deleteAlertWebhook", IfMatch: ifMatchRequired},
		{ID: "testAlertWebhook", Method: "post", Path: "/api/v1/alerts/webhooks/{id}/test", Access: "admin", Response: "AlertDeliveryResult", Go: "TestAlertWebhook", Python: "test_alert_webhook", TypeScript: "testAlertWebhook"},
		{ID: "listBudgetAdjustments", Method: "get", Path: "/api/v1/budgets/{id}/adjustments", Access: "operator", AllowBudgetAdjuster: true, Response: "BudgetAdjustmentList", Go: "ListBudgetAdjustments", Python: "list_budget_adjustments", TypeScript: "listBudgetAdjustments", Query: []string{"scope_key", "limit", "cursor"}},
		{ID: "putBudgetAdjustment", Method: "put", Path: "/api/v1/budgets/{id}/adjustments", Access: "admin", AllowBudgetAdjuster: true, Response: "BudgetAdjustmentRecord", Request: "BudgetAdjustment", Go: "PutBudgetAdjustment", Python: "put_budget_adjustment", TypeScript: "putBudgetAdjustment", IfMatch: ifMatchCreateOrReplace, ETag: true},
		{ID: "deleteBudgetAdjustment", Method: "delete", Path: "/api/v1/budgets/{id}/adjustments/{adj_id}", Access: "admin", AllowBudgetAdjuster: true, Go: "DeleteBudgetAdjustment", Python: "delete_budget_adjustment", TypeScript: "deleteBudgetAdjustment", IfMatch: ifMatchRequired},
		{ID: "createBudgetTopUp", Method: "post", Path: "/api/v1/budgets/{id}/top-ups", Access: "admin", AllowBudgetAdjuster: true, Response: "BudgetAdjustmentRecord", Request: "BudgetTopUpRequest", Go: "CreateBudgetTopUp", Python: "create_budget_top_up", TypeScript: "createBudgetTopUp", IfMatch: ifMatchCreateOrReplace, ETag: true},
		{ID: "listOverrideGroupAdjustments", Method: "get", Path: "/api/v1/budgets/override-groups/{group}/adjustments", Access: "operator", Response: "BudgetAdjustmentList", Go: "ListOverrideGroupAdjustments", Python: "list_override_group_adjustments", TypeScript: "listOverrideGroupAdjustments", Query: []string{"scope_key", "limit", "cursor"}},
		{ID: "putOverrideGroupAdjustment", Method: "put", Path: "/api/v1/budgets/override-groups/{group}/adjustments", Access: "admin", Response: "BudgetAdjustmentRecord", Request: "BudgetAdjustment", Go: "PutOverrideGroupAdjustment", Python: "put_override_group_adjustment", TypeScript: "putOverrideGroupAdjustment", IfMatch: ifMatchCreateOrReplace, ETag: true},
		{ID: "deleteOverrideGroupAdjustment", Method: "delete", Path: "/api/v1/budgets/override-groups/{group}/adjustments/{adj_id}", Access: "admin", Go: "DeleteOverrideGroupAdjustment", Python: "delete_override_group_adjustment", TypeScript: "deleteOverrideGroupAdjustment", IfMatch: ifMatchRequired},
		{ID: "createOverrideGroupTopUp", Method: "post", Path: "/api/v1/budgets/override-groups/{group}/top-ups", Access: "admin", Response: "BudgetAdjustmentRecord", Request: "BudgetTopUpRequest", Go: "CreateOverrideGroupTopUp", Python: "create_override_group_top_up", TypeScript: "createOverrideGroupTopUp", IfMatch: ifMatchCreateOrReplace, ETag: true},
		{ID: "bulkOverrideGroupAdjustments", Method: "post", Path: "/api/v1/budgets/override-groups/{group}/adjustments:bulk", Access: "admin", Response: "BulkBudgetAdjustmentsReceipt", Request: "BulkBudgetAdjustmentsRequest", Go: "BulkOverrideGroupAdjustments", Python: "bulk_override_group_adjustments", TypeScript: "bulkOverrideGroupAdjustments", Description: "Apply up to 25,000 override-group adjustments (replace, idempotent top_up, or delete) in bounded transactional storage chunks."},
	}
}

func catalogEgressIntegrationOperations() []operation {
	return []operation{
		{ID: "searchPriceCatalog", Method: "get", Path: "/api/v1/usage/price-catalog", Access: "operator", Response: "PriceCatalogSearchResponse", Go: "SearchPriceCatalog", Python: "search_price_catalog", TypeScript: "searchPriceCatalog", Query: []string{"q", "provider", "source", "limit"}},
		{ID: "importPriceCatalog", Method: "post", Path: "/api/v1/usage/price-catalog/import", Access: "admin", Response: "PriceCatalogImportResponse", Request: "PriceCatalogImportRequest", Go: "ImportPriceCatalog", Python: "import_price_catalog", TypeScript: "importPriceCatalog"},
		{ID: "listLicensedRoster", Method: "get", Path: "/api/v1/usage/licensed-roster", Access: "admin", Response: "LicensedRosterList", Go: "ListLicensedRoster", Python: "list_licensed_roster", TypeScript: "listLicensedRoster", Query: []string{"roster_id", "limit", "cursor"}, Description: "List seats in a tenant's imported licensed roster using prefix-scoped cursor pagination."},
		{ID: "syncLicensedRoster", Method: "post", Path: "/api/v1/usage/licensed-roster:sync", Access: "admin", Response: "LicensedRosterSyncReceipt", Request: "LicensedRosterSyncRequest", Go: "SyncLicensedRoster", Python: "sync_licensed_roster", TypeScript: "syncLicensedRoster", Description: "Import or reconcile up to 25,000 seats in a licensed roster in bounded 250-op chunks."},
		{ID: "deleteLicensedRoster", Method: "delete", Path: "/api/v1/usage/licensed-roster/{roster_id}", Access: "admin", Success: "200", Response: "LicensedRosterDeleteReceipt", Go: "DeleteLicensedRoster", Python: "delete_licensed_roster", TypeScript: "deleteLicensedRoster", NoIfMatch: true, Description: "Delete every seat in the named licensed roster idempotently in bounded chunks."},
		{ID: "evaluateEgress", Method: "post", Path: "/api/v1/egress/evaluate", Access: "authenticated", Response: "EgressEvaluateResponse", Request: "EgressEvaluateRequest", Go: "EvaluateEgress", Python: "evaluate_egress", TypeScript: "evaluateEgress"},
		{ID: "settleEgress", Method: "post", Path: "/api/v1/egress/settle", Access: "authenticated", Response: "EgressSettleResponse", Request: "EgressSettleRequest", Go: "SettleEgress", Python: "settle_egress", TypeScript: "settleEgress"},
		{ID: "getPlatformPosture", Method: "get", Path: "/api/v1/platform/posture", Access: "operator", Response: "PlatformPostureReport", Go: "GetPlatformPosture", Python: "get_platform_posture", TypeScript: "getPlatformPosture", TenantUnscoped: true},
		{ID: "getReadiness", Method: "get", Path: "/readyz", Access: "public", Response: "ReadinessReport", Go: "GetReadiness", Python: "get_readiness", TypeScript: "getReadiness", Query: []string{"verbose"}},
		{ID: "getMDMCatalog", Method: "get", Path: "/api/v1/integrations/mdm/catalog", Access: "authenticated", Response: "MDMCatalog", Go: "GetMDMCatalog", Python: "get_mdm_catalog", TypeScript: "getMdmCatalog"},
		{ID: "renderMDM", Method: "post", Path: "/api/v1/integrations/mdm/render", Access: "operator", Response: "MDMBundle", Request: "MDMRenderRequest", Go: "RenderMDM", Python: "render_mdm", TypeScript: "renderMdm"},
		{ID: "renderEnvoyLite", Method: "post", Path: "/api/v1/integrations/envoylite/render", Access: "operator", Response: "EnvoyLiteBundle", Request: "EnvoyLiteRequest", Go: "RenderEnvoyLite", Python: "render_envoy_lite", TypeScript: "renderEnvoyLite"},
	}
}

func identityOAuthOperations() []operation {
	return []operation{
		{ID: "discoverLogin", Method: "get", Path: "/.well-known/aiplex-auth", Access: "public", Response: "LoginDiscovery", Go: "DiscoverLogin", Python: "discover_login", TypeScript: "discoverLogin", Query: []string{"tenant"}},
		{ID: "discoverOIDC", Method: "post", Path: "/api/v1/identity/discover", Access: "operator", Response: "OIDCDiscoveryResponse", Request: "OIDCDiscoveryRequest", Go: "DiscoverOIDC", Python: "discover_oidc", TypeScript: "discoverOidc"},
		{ID: "listOAuthProfiles", Method: "get", Path: "/api/v1/identity/oauth-profiles", Access: "operator", Response: "OAuthProfileList", Go: "ListOAuthProfiles", Python: "list_oauth_profiles", TypeScript: "listOauthProfiles"},
		{ID: "getOAuthProfile", Method: "get", Path: "/api/v1/identity/oauth-profiles/{id}", Access: "operator", Response: "OAuthProfileRecord", Go: "GetOAuthProfile", Python: "get_oauth_profile", TypeScript: "getOauthProfile", ETag: true},
		{ID: "putOAuthProfile", Method: "put", Path: "/api/v1/identity/oauth-profiles/{id}", Access: "admin", Response: "OAuthProfileRecord", Request: "OAuthProfile", Go: "PutOAuthProfile", Python: "put_oauth_profile", TypeScript: "putOauthProfile", IfMatch: ifMatchCreateOrReplace, ETag: true},
		{ID: "deleteOAuthProfile", Method: "delete", Path: "/api/v1/identity/oauth-profiles/{id}", Access: "admin", Go: "DeleteOAuthProfile", Python: "delete_oauth_profile", TypeScript: "deleteOauthProfile", IfMatch: ifMatchRequired},
		{ID: "startOAuthAuthorization", Method: "post", Path: "/api/v1/identity/oauth-profiles/{id}/authorize", Access: "authenticated", Response: "OAuthAuthorizationStart", Request: "OAuthAuthorizationStartRequest", Go: "StartOAuthAuthorization", Python: "start_oauth_authorization", TypeScript: "startOauthAuthorization"},
		{ID: "completeOAuthAuthorization", Method: "post", Path: "/api/v1/identity/oauth-profiles/{id}/callback", Access: "authenticated", Response: "OAuthSessionStatus", Request: "OAuthAuthorizationCallbackRequest", Go: "CompleteOAuthAuthorization", Python: "complete_oauth_authorization", TypeScript: "completeOauthAuthorization"},
		{ID: "getOAuthStatus", Method: "get", Path: "/api/v1/identity/oauth-profiles/{id}/status", Access: "authenticated", Response: "OAuthSessionStatus", Go: "GetOAuthStatus", Python: "get_oauth_status", TypeScript: "getOauthStatus"},
		{ID: "revokeOAuthSession", Method: "delete", Path: "/api/v1/identity/oauth-profiles/{id}/session", Access: "authenticated", Go: "RevokeOAuthSession", Python: "revoke_oauth_session", TypeScript: "revokeOauthSession", NoIfMatch: true, Description: "Revokes the authenticated caller's own delegated OAuth session without resource CAS."},
		{ID: "listUserIdentityPresets", Method: "get", Path: "/api/v1/identity/user-provider-presets", Access: "authenticated", Response: "UserIdentityPresetCatalog", Go: "ListUserIdentityPresets", Python: "list_user_identity_presets", TypeScript: "listUserIdentityPresets"},
		{ID: "verifyUserIdentityToken", Method: "post", Path: "/api/v1/identity/user-providers/verify", Access: "operator", Response: "UserVerifyResponse", Request: "UserVerifyRequest", Go: "VerifyUserIdentityToken", Python: "verify_user_identity_token", TypeScript: "verifyUserIdentityToken", TenantUnscoped: true},
		{ID: "listUserIdentityProviders", Method: "get", Path: "/api/v1/identity/user-providers", Access: "operator", Response: "UserProviderViewList", Go: "ListUserIdentityProviders", Python: "list_user_identity_providers", TypeScript: "listUserIdentityProviders", TenantUnscoped: true},
		{ID: "getUserIdentityProvider", Method: "get", Path: "/api/v1/identity/user-providers/{id}", Access: "operator", Response: "UserProviderView", Go: "GetUserIdentityProvider", Python: "get_user_identity_provider", TypeScript: "getUserIdentityProvider", ETag: true, TenantUnscoped: true},
		{ID: "putUserIdentityProvider", Method: "put", Path: "/api/v1/identity/user-providers/{id}", Access: "admin", Response: "UserProviderView", Request: "UserProviderRequest", Go: "PutUserIdentityProvider", Python: "put_user_identity_provider", TypeScript: "putUserIdentityProvider", IfMatch: ifMatchCreateOrReplace, ETag: true, TenantUnscoped: true},
		{ID: "deleteUserIdentityProvider", Method: "delete", Path: "/api/v1/identity/user-providers/{id}", Access: "admin", Go: "DeleteUserIdentityProvider", Python: "delete_user_identity_provider", TypeScript: "deleteUserIdentityProvider", IfMatch: ifMatchRequired, TenantUnscoped: true},
		{ID: "planUserIdentityProvider", Method: "post", Path: "/api/v1/identity/user-providers/{id}/plan", Access: "operator", Response: "UserIdentityPlan", Go: "PlanUserIdentityProvider", Python: "plan_user_identity_provider", TypeScript: "planUserIdentityProvider", TenantUnscoped: true},
		{ID: "invalidateUserMembership", Method: "post", Path: "/api/v1/identity/user-providers/{id}/membership/invalidate", Access: "admin", Response: "InvalidateResponse", Request: "InvalidateRequest", Go: "InvalidateUserMembership", Python: "invalidate_user_membership", TypeScript: "invalidateUserMembership", TenantUnscoped: true},
		{ID: "listAgentIdentityPresets", Method: "get", Path: "/api/v1/agents/identity-presets", Access: "authenticated", Response: "AgentIdentityPresetCatalog", Go: "ListAgentIdentityPresets", Python: "list_agent_identity_presets", TypeScript: "listAgentIdentityPresets"},
		{ID: "verifyAgentIdentityToken", Method: "post", Path: "/api/v1/agents/identities/verify", Access: "operator", Response: "AgentVerifyResponse", Request: "AgentVerifyRequest", Go: "VerifyAgentIdentityToken", Python: "verify_agent_identity_token", TypeScript: "verifyAgentIdentityToken"},
		{ID: "listAgentIdentities", Method: "get", Path: "/api/v1/agents/{clientId}/identities", Access: "operator", Response: "BindingViewList", Go: "ListAgentIdentities", Python: "list_agent_identities", TypeScript: "listAgentIdentities"},
		{ID: "getAgentIdentity", Method: "get", Path: "/api/v1/agents/{clientId}/identities/{id}", Access: "operator", Response: "BindingView", Go: "GetAgentIdentity", Python: "get_agent_identity", TypeScript: "getAgentIdentity", ETag: true},
		{ID: "putAgentIdentity", Method: "put", Path: "/api/v1/agents/{clientId}/identities/{id}", Access: "admin", Response: "BindingView", Request: "AgentBindingRequest", Go: "PutAgentIdentity", Python: "put_agent_identity", TypeScript: "putAgentIdentity", IfMatch: ifMatchCreateOrReplace, ETag: true},
		{ID: "deleteAgentIdentity", Method: "delete", Path: "/api/v1/agents/{clientId}/identities/{id}", Access: "admin", Go: "DeleteAgentIdentity", Python: "delete_agent_identity", TypeScript: "deleteAgentIdentity", IfMatch: ifMatchRequired},
		{ID: "planAgentIdentity", Method: "post", Path: "/api/v1/agents/{clientId}/identities/{id}/plan", Access: "operator", Response: "AgentIdentityPlan", Go: "PlanAgentIdentity", Python: "plan_agent_identity", TypeScript: "planAgentIdentity"},
	}
}

func delegationAgentToolSkillOperations() []operation {
	return []operation{
		{ID: "listDelegations", Method: "get", Path: "/api/v1/a2a/delegations", Access: "operator", Response: "DelegationsPage", Go: "ListDelegationsPage", Python: "list_delegations", TypeScript: "listDelegations", Query: []string{"agent_id", "limit", "cursor"}, TenantUnscoped: true},
		{ID: "getDelegation", Method: "get", Path: "/api/v1/a2a/delegations/{id}", Access: "operator", Response: "Delegation", Go: "GetDelegation", Python: "get_delegation", TypeScript: "getDelegation", TenantUnscoped: true},
		{ID: "getDelegationChain", Method: "get", Path: "/api/v1/a2a/delegations/{id}/chain", Access: "operator", Response: "DelegationChain", Go: "GetDelegationChain", Python: "get_delegation_chain", TypeScript: "getDelegationChain", TenantUnscoped: true},
		{ID: "listSharedAgents", Method: "get", Path: "/api/v1/a2a/shared", Access: "authenticated", Response: "SharedAgentList", Go: "ListSharedAgents", Python: "list_shared_agents", TypeScript: "listSharedAgents", Query: []string{"q", "tag", "min_trust_tier", "visibility", "include_unadmitted", "limit"}},
		{ID: "getSharedAgent", Method: "get", Path: "/api/v1/a2a/shared/{id}", Access: "authenticated", Response: "SharedAgent", Go: "GetSharedAgent", Python: "get_shared_agent", TypeScript: "getSharedAgent"},
		{ID: "invokeSharedAgent", Method: "post", Path: "/api/v1/a2a/shared/{id}/invoke", Access: "authenticated", Response: "SharedAgentInvokeResult", Request: "SharedAgentInvokeInput", Go: "InvokeSharedAgent", Python: "invoke_shared_agent", TypeScript: "invokeSharedAgent", Headers: []string{"X-Request-Id", "X-Client-Request-Id", "X-AIPlex-Tags"}, Query: []string{"version", "digest"}},
		{ID: "getAccessPointAgentCard", Method: "get", Path: "/ap/{apid}/.well-known/agent.json", Access: "authenticated", Response: "GatewayAgentCard", Go: "GetAccessPointAgentCard", Python: "get_access_point_agent_card", TypeScript: "getAccessPointAgentCard"},
		{ID: "callA2AGateway", Method: "post", Path: "/ap/{apid}/a2a/{agent}", Access: "authenticated", Response: "A2AGatewayRPCResponse", Request: "A2AGatewayRPCRequest", Go: "CallA2AGateway", Python: "call_a2a_gateway", TypeScript: "callA2aGateway", Headers: []string{"X-Request-Id", "X-Client-Request-Id", "X-AIPlex-Tags"}, Description: "JSON-RPC 2.0 A2A gateway for tasks/send, tasks/get, tasks/cancel, and tasks/sendSubscribe (SSE)."},
		{ID: "getToolConnection", Method: "get", Path: "/api/v1/mcp/connections/{id}", Access: "operator", Response: "ToolConnectionRecord", Go: "GetToolConnection", Python: "get_tool_connection", TypeScript: "getToolConnection", ETag: true},
		{ID: "callConnectionTool", Method: "post", Path: "/api/v1/mcp/connections/{id}/invoke", Access: "authenticated", Response: "ToolCallResult", Request: "ToolCallRequest", Go: "CallConnectionToolWithOptions", Python: "call_connection_tool", TypeScript: "callConnectionTool", Headers: []string{"X-Request-Id", "X-Client-Request-Id", "X-AIPlex-Tags"}, Description: "JSON-RPC 2.0 MCP connection invocation (tools/list and tools/call)."},
		{ID: "testToolRules", Method: "post", Path: "/api/v1/mcp/connections/{id}/rules/test", Access: "operator", Response: "ToolRulesTestResult", Request: "ToolRulesTestRequest", Go: "TestToolRules", Python: "test_tool_rules", TypeScript: "testToolRules"},
		{ID: "startToolAuthorization", Method: "post", Path: "/api/v1/mcp/connections/{id}/authorization", Access: "authenticated", Response: "ToolAuthorizationChallenge", Request: "ToolAuthorizationStartRequest", Go: "StartToolAuthorization", Python: "start_tool_authorization", TypeScript: "startToolAuthorization"},
		{ID: "completeToolAuthorization", Method: "post", Path: "/api/v1/mcp/connections/{id}/authorization/complete", Access: "authenticated", Response: "ToolAuthorizationSessionInfo", Request: "ToolAuthorizationResponse", Go: "CompleteToolAuthorization", Python: "complete_tool_authorization", TypeScript: "completeToolAuthorization"},
		{ID: "getToolAuthorization", Method: "get", Path: "/api/v1/mcp/connections/{id}/authorization", Access: "authenticated", Response: "ToolAuthorizationSessionInfo", Go: "GetToolAuthorization", Python: "get_tool_authorization", TypeScript: "getToolAuthorization"},
		{ID: "revokeToolAuthorization", Method: "delete", Path: "/api/v1/mcp/connections/{id}/authorization", Access: "authenticated", Go: "RevokeToolAuthorization", Python: "revoke_tool_authorization", TypeScript: "revokeToolAuthorization", NoIfMatch: true, Description: "Revokes the authenticated caller's own delegated OAuth tool session without resource CAS."},
		{ID: "listSkillInvocations", Method: "get", Path: "/api/v1/skills/invocations", Access: "operator", Response: "SkillInvocationList", Go: "ListSkillInvocations", Python: "list_skill_invocations", TypeScript: "listSkillInvocations", Query: []string{"agent_id", "skill", "limit"}, TenantUnscoped: true},
		{ID: "recordSkillInvocation", Method: "post", Path: "/api/v1/skills/invocations", Access: "operator", Response: "SkillInvocation", Request: "RecordSkillInvocationRequest", Go: "RecordSkillInvocation", Python: "record_skill_invocation", TypeScript: "recordSkillInvocation", Success: "201", TenantUnscoped: true},
	}
}
