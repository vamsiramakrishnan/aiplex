import json
from dataclasses import fields, replace
from pathlib import Path
from urllib.parse import quote, urlsplit

import httpx
import pytest
from aiplex import (
    AccessPointModel,
    AccessPointModelCapabilities,
    AccessPointSpec,
    AccessPolicy,
    AccessPolicyExplainRequest,
    AccessPolicyGroupRef,
    AccessPolicyProjectRequest,
    AccessPolicyScope,
    AccessPolicyTestRequest,
    AiplexError,
    AsyncClient,
    Budget,
    BudgetMembers,
    BudgetPreviewRequest,
    BudgetPreviewSubject,
    BudgetWindow,
    BudgetWindowSpec,
    BulkAdjustmentItem,
    BulkAdjustmentRequest,
    BulkLicensedSeatsRequest,
    CapabilityList,
    Client,
    ContractDiscount,
    CreateTopUpRequestBody,
    DecideTopUpRequestBody,
    EnvoyLiteRequest,
    LicensedSeat,
    MDMRenderRequest,
    ProductivityReportRequest,
    TenantSpec,
    UsageFilter,
    UsageRecord,
)

ROOT = Path(__file__).resolve().parents[3]
SCHEMA = json.loads((ROOT / "schemas/control-plane/openapi.json").read_text())


def test_all_current_access_point_budget_and_filter_fields_are_exposed():
    schemas = SCHEMA["components"]["schemas"]
    assert AccessPointSpec._keys == set(schemas["AccessPoint"]["properties"])
    assert AccessPointModel._keys == set(schemas["AccessPoint"]["properties"]["models"]["items"]["properties"])
    assert AccessPointModelCapabilities._keys == set(schemas["AccessPoint"]["properties"]["models"]["items"]["properties"]["capabilities"]["properties"])
    assert {v[0] for v in Budget._FIELDS.values()} == set(schemas["Budget"]["properties"])
    assert {v[0] for v in BudgetWindow._FIELDS.values()} == set(schemas["Budget"]["properties"]["window"]["properties"])
    assert {v[0] for v in BudgetMembers._FIELDS.values()} == set(schemas["Budget"]["properties"]["members"]["properties"])
    assert {v[0] for v in EnvoyLiteRequest._FIELDS.values()} == set(schemas["EnvoyLiteRequest"]["properties"])
    assert {v[0] for v in MDMRenderRequest._FIELDS.values()} == set(schemas["MDMRenderRequest"]["properties"])
    assert {v[0] for v in TenantSpec._FIELDS.values()} == set(schemas["TenantSpec"]["properties"])
    req = EnvoyLiteRequest(
        name="egress",
        mode="standalone",
        aiplex_upstream="http://127.0.0.1:8080",
        egress_proxy={"ext_proc_upstream": "https://egress.example:9443"},
    )
    assert req.to_wire()["egress_proxy"]["ext_proc_upstream"] == "https://egress.example:9443"
    values = {key: (False if key == "batch" else {"experiment": "baseline"} if key == "tags" else "value") for key in schemas["UsageFilter"]["properties"]}
    values["skill_name"] = values.pop("skill")
    query = UsageFilter(**values).to_query()
    assert set(query) == (set(schemas["UsageFilter"]["properties"]) - {"tags"}) | {"tag.experiment"}
    assert query["batch"] == "false"
    enterprise_ops = {
        "bulkBudgetAdjustments",
        "getMyBudgets",
        "getMyUsage",
        "listMyTopUpRequests",
        "createMyTopUpRequest",
        "listTopUpRequests",
        "getTopUpRequest",
        "decideTopUpRequest",
        "exportUsage",
        "recordUsageProductivity",
        "listContractDiscounts",
        "getContractDiscount",
        "putContractDiscount",
        "deleteContractDiscount",
        "listLicensedSeats",
        "bulkPutLicensedSeats",
        "getLicensedSeat",
        "putLicensedSeat",
        "deleteLicensedSeat",
    }
    for path in SCHEMA["paths"].values():
        for operation in path.values():
            name = operation["x-aiplex-clients"].get("python")
            if name is None:
                # Fleet convenience methods have not landed; test_fleet_contract.py covers them.
                assert "Fleet" in operation["operationId"]
                continue
            assert callable(getattr(Client, name))
            if operation["operationId"] in enterprise_ops:
                assert callable(getattr(AsyncClient, name))


@pytest.mark.parametrize("name", ["budget", "budget-windows"])
def test_budget_wire_roundtrip_and_explicit_edits(name):
    wire = json.loads((ROOT / f"schemas/control-plane/testdata/{name}.json").read_text())
    wire["future"] = {"integer": 9007199254740993, "unknown": None, "empty": []}
    budget = Budget.from_wire(wire)
    assert budget.to_wire() == wire
    assert replace(budget, display_name="Renamed").to_wire() == {**wire, "display_name": "Renamed"}
    if budget.members:
        edited = replace(budget, members=replace(budget.members, projects=[]))
        assert edited.to_wire()["members"]["projects"] == []


def test_resource_pages_and_capabilities_have_explicit_shapes():
    requests = []
    def handle(request):
        requests.append(request)
        if request.url.path == "/api/v1/modules/capabilities":
            return httpx.Response(200, json={"capabilities": []})
        return httpx.Response(200, json={"records": [], "next_cursor": "opaque", "scanned": 12})
    with httpx.Client(transport=httpx.MockTransport(handle)) as transport:
        client = Client("https://aiplex.invalid", "test-session", http_client=transport)
        assert client.list_access_points_page().next_cursor == "opaque"
        assert client.list_budgets_page(5, "opaque").scanned == 12
        assert requests[-1].url.params["cursor"] == "opaque"
        assert client.list_budget_adjustments_page("seat", 5, "opaque").scanned == 12
        assert requests[-1].url.path == "/api/v1/budgets/seat/adjustments"
        assert client.list_override_group_adjustments_page("grp", 5, "opaque").next_cursor == "opaque"
        assert requests[-1].url.path == "/api/v1/budgets/override-groups/grp/adjustments"
        assert client.list_capabilities().capabilities == []


def test_capability_missing_or_contradictory_state_is_not_success():
    valid = {"id": "tape.actions", "module": "tape", "enabled": True, "configured": False, "ready": False, "simulated": True, "state": "simulated"}
    assert CapabilityList.from_wire({"capabilities": [valid]}).capabilities[0].simulated
    with pytest.raises(AiplexError):
        CapabilityList.from_wire({"capabilities": [{**valid, "ready": True}]})
    with pytest.raises(AiplexError):
        CapabilityList.from_wire({"capabilities": [{**valid, "enabled": False, "state": "disabled"}]})
    with pytest.raises(AiplexError):
        CapabilityList.from_wire({"capabilities": [{**valid, "id": ""}]})
    with pytest.raises(AiplexError):
        CapabilityList.from_wire({"capabilities": None})


def test_usage_wire_fields_and_unknown_membership_are_distinct():
    assert set(SCHEMA["components"]["schemas"]["UsageRecord"]["properties"]) <= {field.name for field in fields(UsageRecord)}
    assert UsageRecord.from_wire({"id": "u"}).caller_groups is None
    assert UsageRecord.from_wire({"id": "u", "caller_groups": []}).caller_groups == []
    assert UsageRecord.from_wire({"id": "u", "requests": 9007199254740993}).requests == 9007199254740993


def test_budget_null_empty_and_explicit_clear_stay_distinct():
    wire = {"id": "b", "thresholds": None, "windows": None, "members": {"projects": None, "principals": []}}
    parsed = Budget.from_wire(wire)
    assert parsed.to_wire() == wire
    assert replace(parsed, thresholds=[]).to_wire()["thresholds"] == []
    assert replace(parsed, members=replace(parsed.members, projects=[])).to_wire()["members"]["projects"] == []


def test_caller_view_pages_and_bounded_scan_refusal():
    responses = [
        {"records": [{"id": "team", "display_name": "Team", "endpoints": [{"kind": "openai", "url": "/ap/team/openai/v1"}]}], "next_cursor": "visible"},
        {"records": [{"id": "team", "revision": 2, "spec": {"id": "team", "display_name": "Team", "subjects": {"principals": ["private"]}}}]},
    ]
    def handle(request):
        if responses:
            return httpx.Response(200, json=responses.pop(0))
        return httpx.Response(503, json={"code": "ACCESS_POINT_PAGE_UNAVAILABLE", "message": "bounded scan could not produce a safe continuation"})
    with httpx.Client(transport=httpx.MockTransport(handle)) as transport:
        client = Client("https://aiplex.invalid", "session", http_client=transport)
        page = client.list_visible_access_points_page(1)
        assert page.scanned is None
        assert page.next_cursor == "visible"
        assert page.records[0].endpoints == [{"kind": "openai", "url": "/ap/team/openai/v1"}]
        page = client.list_visible_access_points_page(1, "visible")
        assert page.records[0].display_name == "Team"
        assert page.records[0].endpoints == []
        with pytest.raises(AiplexError) as raised:
            client.list_visible_access_points_page()
        assert raised.value.status_code == 503
        assert raised.value.code == "ACCESS_POINT_PAGE_UNAVAILABLE"


@pytest.mark.parametrize("wire", [
    {"id": "b", "Limit": {"amount": "999"}},
    {"id": "b", "members": {"Principalſ": ["restored"]}},
])
def test_budget_rejects_ambiguous_wire_aliases(wire):
    with pytest.raises(AiplexError, match="canonical spelling"):
        Budget.from_wire(wire)


def test_access_point_unicode_fold_alias_cannot_restore_cleared_policy():
    with pytest.raises(AiplexError, match="canonical spelling"):
        AccessPointSpec.from_wire({"id": "ap", "caller_kinds": ["user"], "subjects": {}, "ſubjects": {"principals": ["restored"]}})
    spec = AccessPointSpec.from_wire({"id": "ap", "caller_kinds": ["user"], "subjects": {}})
    changed = replace(spec, subjects=None, raw={**spec.raw, "ſubjects": {"principals": ["restored"]}})
    assert "ſubjects" not in changed.to_wire()


def test_existing_positional_usage_filter_arguments_keep_their_meaning():
    query = UsageFilter("llmplex", "provider", "model", "tool", "actor", "principal").to_query()
    assert query["actor_id"] == "actor"
    assert query["principal_id"] == "principal"
    assert "resource_id" not in query


def test_every_declared_operation_sends_its_manifest_method_and_path():
    requests = []
    def probe(request):
        requests.append(request)
        return httpx.Response(418, json={"code": "CONTRACT_PROBE", "message": "probe"})
    with httpx.Client(transport=httpx.MockTransport(probe)) as transport:
        client = Client("https://aiplex.invalid", "session", http_client=transport)
        resource_id = "contract?probe"
        tenant_id = "contract-tenant"
        adj_id = "contract-adj"
        access_point = replace(AccessPointSpec.from_wire(json.loads((ROOT / "schemas/control-plane/testdata/access-point.json").read_text())), id=resource_id)
        budget = replace(Budget.from_wire(json.loads((ROOT / "schemas/control-plane/testdata/budget.json").read_text())), id=resource_id)
        policy = AccessPolicy(id=resource_id, scope=AccessPolicyScope(kind="tenant"), mode="enforce", default_effect="deny")
        from aiplex import (
            AgentBindingRequest,
            AlertWebhookSpec,
            BudgetAdjustment,
            BudgetTopUpRequest,
            CreateAttestationRequest,
            CreateMemoryNamespaceRequest,
            EgressEvaluateRequest,
            EgressSettleRequest,
            EnvoyLiteRequest,
            MDMRenderRequest,
            OAuthProfile,
            OIDCDiscoveryRequest,
            PolicyDenial,
            PriceCatalogImportRequest,
            PutMemoryEntryRequest,
            RecordSkillInvocationRequest,
            SearchMemoryRequest,
            SharedAgentInvokeInput,
            TenantSpec,
            ToolAuthorizationResponse,
            ToolRulesTestRequest,
            UpdateMemoryNamespaceRequest,
            UpdateMemorySharesRequest,
            UserProviderRequest,
        )

        calls = {
            "getIdentity": client.whoami,
            "discoverLogin": client.discover_login,
            "getAccessPointAgentCard": lambda: client.get_access_point_agent_card(resource_id),
            "callA2AGateway": lambda: client.call_a2a_gateway(resource_id, resource_id, "message/send"),
            "listDelegations": client.list_delegations,
            "getDelegation": lambda: client.get_delegation(resource_id),
            "getDelegationChain": lambda: client.get_delegation_chain(resource_id),
            "listSharedAgents": client.list_shared_agents,
            "getSharedAgent": lambda: client.get_shared_agent(resource_id),
            "invokeSharedAgent": lambda: client.invoke_shared_agent(resource_id, SharedAgentInvokeInput(input="hi")),
            "listAccessPoints": client.list_access_points,
            "getAccessPoint": lambda: client.get_access_point(resource_id),
            "putAccessPoint": lambda: client.put_access_point(access_point, 3),
            "deleteAccessPoint": lambda: client.delete_access_point(resource_id, 3),
            "verifyAgentIdentityToken": lambda: client.verify_agent_identity_token("eyJ.eyJ.sig"),
            "listAgentIdentityPresets": client.list_agent_identity_presets,
            "listAgentIdentities": lambda: client.list_agent_identities(resource_id),
            "getAgentIdentity": lambda: client.get_agent_identity(resource_id, resource_id),
            "putAgentIdentity": lambda: client.put_agent_identity(resource_id, resource_id, AgentBindingRequest(preset="gcp"), 1),
            "deleteAgentIdentity": lambda: client.delete_agent_identity(resource_id, resource_id, 1),
            "planAgentIdentity": lambda: client.plan_agent_identity(resource_id, resource_id),
            "listAlertEventTypes": client.list_alert_event_types,
            "listAlertWebhooks": client.list_alert_webhooks,
            "getAlertWebhook": lambda: client.get_alert_webhook(resource_id),
            "putAlertWebhook": lambda: client.put_alert_webhook(AlertWebhookSpec(id=resource_id, display_name="A", enabled=True, format="json", url="https://h.invalid"), 1),
            "deleteAlertWebhook": lambda: client.delete_alert_webhook(resource_id, 1),
            "testAlertWebhook": lambda: client.test_alert_webhook(resource_id),
            "listAuditEvents": client.list_audit_events,
            "exportAuditEvents": client.export_audit_events,
            "getAuditCheckpoint": client.get_audit_checkpoint,
            "listApprovals": client.list_approvals,
            "getApproval": lambda: client.get_approval(resource_id),
            "approveRequest": lambda: client.approve_request(resource_id, "approved"),
            "denyRequest": lambda: client.deny_request(resource_id, "denied"),
            "revokeApproval": lambda: client.revoke_approval(resource_id, "revoked"),
            "listMemoryNamespaces": client.list_memory_namespaces,
            "createMemoryNamespace": lambda: client.create_memory_namespace(CreateMemoryNamespaceRequest(id="team-notes", visibility="tenant")),
            "getMemoryNamespace": lambda: client.get_memory_namespace(resource_id),
            "updateMemoryNamespace": lambda: client.update_memory_namespace(resource_id, UpdateMemoryNamespaceRequest(display_name="Team Notes"), 3),
            "updateMemoryNamespaceShares": lambda: client.update_memory_namespace_shares(resource_id, UpdateMemorySharesRequest(visibility="shared"), 3),
            "deleteMemoryNamespace": lambda: client.delete_memory_namespace(resource_id, 3),
            "listMemoryEntries": lambda: client.list_memory_entries(resource_id),
            "getMemoryEntry": lambda: client.get_memory_entry(resource_id, resource_id),
            "putMemoryEntry": lambda: client.put_memory_entry(resource_id, resource_id, PutMemoryEntryRequest(text="hello"), 3),
            "deleteMemoryEntry": lambda: client.delete_memory_entry(resource_id, resource_id, 3),
            "searchMemory": lambda: client.search_memory(resource_id, SearchMemoryRequest(query="hello")),
            "createAttestation": lambda: client.create_attestation(CreateAttestationRequest(run_id="run-1")),
            "listAttestations": client.list_attestations,
            "getAttestation": lambda: client.get_attestation(resource_id),
            "listBudgets": client.list_budgets,
            "getBudget": lambda: client.get_budget(resource_id),
            "putBudget": lambda: client.put_budget(budget, 3),
            "deleteBudget": lambda: client.delete_budget(resource_id, 3),
            "getBudgetStatus": lambda: client.get_budget_status(resource_id),
            "previewBudget": lambda: client.preview_budget(BudgetPreviewRequest(subject=BudgetPreviewSubject(principal="user"))),
            "listBudgetAdjustments": lambda: client.list_budget_adjustments(resource_id),
            "putBudgetAdjustment": lambda: client.put_budget_adjustment(resource_id, BudgetAdjustment(id=resource_id, scope_key="user:u"), 1),
            "deleteBudgetAdjustment": lambda: client.delete_budget_adjustment(resource_id, adj_id, 1),
            "createBudgetTopUp": lambda: client.create_budget_top_up(resource_id, BudgetTopUpRequest(scope_key="user:u", amount="10")),
            "bulkBudgetAdjustments": lambda: client.bulk_budget_adjustments(resource_id, {"idempotency_key": "ik-1", "mode": "top_up", "unit": "usd", "items": []}),
            "listOverrideGroupAdjustments": lambda: client.list_override_group_adjustments(resource_id),
            "putOverrideGroupAdjustment": lambda: client.put_override_group_adjustment(resource_id, BudgetAdjustment(id=resource_id, scope_key="user:u"), 1),
            "deleteOverrideGroupAdjustment": lambda: client.delete_override_group_adjustment(resource_id, adj_id, 1),
            "createOverrideGroupTopUp": lambda: client.create_override_group_top_up(resource_id, BudgetTopUpRequest(scope_key="user:u", amount="10")),
            "bulkOverrideGroupAdjustments": lambda: client.bulk_override_group_adjustments(resource_id, {"mode": "replace", "items": []}),
            "listPolicyDenials": client.list_policy_denials,
            "recordPolicyDenial": lambda: client.record_policy_denial(PolicyDenial(id="d", plane="llm", agent_id="a", user_id="u", action="deny", scope="s", reason="r", request_id="req")),
            "getDashboardStats": client.get_dashboard_stats,
            "getSandboxPolicy": client.get_sandbox_policy,
            "putSandboxPolicy": lambda: client.put_sandbox_policy({"max_concurrent": 2}, 3),
            "getSandboxLease": lambda: client.get_sandbox_lease(resource_id),
            "listSandboxLeases": client.list_sandbox_leases,
            "admitSandbox": lambda: client.admit_sandbox({"id": resource_id}),
            "reserveSandbox": lambda: client.reserve_sandbox({"id": resource_id}),
            "activateSandbox": lambda: client.activate_sandbox({"id": resource_id}),
            "renewSandbox": lambda: client.renew_sandbox({"id": resource_id}),
            "cancelSandbox": lambda: client.cancel_sandbox({"id": resource_id}),
            "settleSandbox": lambda: client.settle_sandbox({"id": resource_id}),
            "reconcileSandboxLease": lambda: client.reconcile_sandbox_lease({"id": resource_id}),
            "evaluateEgress": lambda: client.evaluate_egress(EgressEvaluateRequest(proxy_id="p", destination_host="api.openai.com", destination_path="/v1/chat/completions", method="POST", wire_format="openai-chat")),
            "settleEgress": lambda: client.settle_egress(EgressSettleRequest(reservation_id="res_1", http_status=200)),
            "discoverOIDC": lambda: client.discover_oidc(OIDCDiscoveryRequest(issuer="https://accounts.google.com")),
            "listOAuthProfiles": client.list_oauth_profiles,
            "getOAuthProfile": lambda: client.get_oauth_profile(resource_id),
            "putOAuthProfile": lambda: client.put_oauth_profile(OAuthProfile(id=resource_id, issuer="https://idp.invalid", authorization_endpoint="https://idp.invalid/auth", token_endpoint="https://idp.invalid/token", client_id="cid"), 1),
            "deleteOAuthProfile": lambda: client.delete_oauth_profile(resource_id, 1),
            "startOAuthAuthorization": lambda: client.start_oauth_authorization(resource_id),
            "completeOAuthAuthorization": lambda: client.complete_oauth_authorization(resource_id, "code", "state"),
            "getOAuthStatus": lambda: client.get_oauth_status(resource_id),
            "revokeOAuthSession": lambda: client.revoke_oauth_session(resource_id),
            "listUserIdentityPresets": client.list_user_identity_presets,
            "verifyUserIdentityToken": lambda: client.verify_user_identity_token("eyJ.eyJ.sig"),
            "listUserIdentityProviders": client.list_user_identity_providers,
            "getUserIdentityProvider": lambda: client.get_user_identity_provider(resource_id),
            "putUserIdentityProvider": lambda: client.put_user_identity_provider(resource_id, UserProviderRequest(preset="google"), 1),
            "deleteUserIdentityProvider": lambda: client.delete_user_identity_provider(resource_id, 1),
            "planUserIdentityProvider": lambda: client.plan_user_identity_provider(resource_id),
            "invalidateUserMembership": lambda: client.invalidate_user_membership(resource_id, "user-1"),
            "inspectionCoverage": client.inspection_coverage,
            "previewInspection": lambda: client.preview_inspection(surface="demo"),
            "renderEnvoyLite": lambda: client.render_envoy_lite(EnvoyLiteRequest(name="gw", mode="sidecar", aiplex_upstream="http://aiplex:8080")),
            "getMDMCatalog": client.get_mdm_catalog,
            "renderMDM": lambda: client.render_mdm(MDMRenderRequest(access_point_id="team", base_url="https://aiplex.invalid", mdm_target="jamf", os="macos", clients=["claude-code"])),
            "listMarketplace": client.list_marketplace,
            "getMarketplaceAnalytics": lambda: client.get_marketplace_analytics(),
            "getToolConnection": lambda: client.get_tool_connection(resource_id),
            "revokeToolAuthorization": lambda: client.revoke_tool_authorization(resource_id),
            "getToolAuthorization": lambda: client.get_tool_authorization(resource_id),
            "startToolAuthorization": lambda: client.start_tool_authorization(resource_id),
            "completeToolAuthorization": lambda: client.complete_tool_authorization(resource_id, ToolAuthorizationResponse(flow_id="f", state="s", code="c")),
            "callConnectionTool": lambda: client.call_connection_tool(resource_id, "ping", {}),
            "testToolRules": lambda: client.test_tool_rules(resource_id, ToolRulesTestRequest(tool="ping", subject={"principal_id": "u"})),
            "listCapabilities": client.list_capabilities,
            "listOverviewAccessPoints": client.list_overview_access_points,
            "getOverviewAccessPoint": lambda: client.get_overview_access_point(resource_id),
            "connectAccessPoint": lambda: client.connect_access_point(resource_id),
            "getOverviewDiagnostics": client.get_overview_diagnostics,
            "listOverviewSubjects": lambda: client.list_overview_subjects("user"),
            "getOverviewSubject": lambda: client.get_overview_subject("user", resource_id),
            "getPlatformPosture": client.get_platform_posture,
            "listAccessPolicies": client.list_policies,
            "getAccessPolicy": lambda: client.get_policy(resource_id),
            "putAccessPolicy": lambda: client.put_policy(policy, 3),
            "deleteAccessPolicy": lambda: client.delete_policy(resource_id, 3),
            "explainAccessPolicy": lambda: client.explain_policy(AccessPolicyExplainRequest(input={"plane": "model", "caller": {"groups_known": True}})),
            "projectAccessPolicies": lambda: client.project_policies(AccessPolicyProjectRequest(access_point_id="ap", group=AccessPolicyGroupRef(id="eng"))),
            "testAccessPolicy": lambda: client.test_policy(resource_id, AccessPolicyTestRequest(input={"plane": "model", "caller": {"groups_known": True}})),
            "listRuns": client.list_runs,
            "getRunsHealth": client.get_runs_health,
            "getRun": lambda: client.get_run(resource_id),
            "listRunEvents": lambda: client.list_run_events(resource_id),
            "listRunEffects": lambda: client.list_run_effects(resource_id),
            "listRunObligations": lambda: client.list_run_obligations(resource_id),
            "listRunBudgets": lambda: client.list_run_budgets(resource_id),
            "listRunOperatorAudit": lambda: client.list_run_operator_audit(resource_id),
            "redriveRun": lambda: client.redrive_run(resource_id),
            "reconcileRun": lambda: client.reconcile_run(resource_id),
            "cancelRun": lambda: client.cancel_run(resource_id, "stop"),
            "signalRun": lambda: client.signal_run(resource_id, "approval", "{}"),
            "compensateRun": lambda: client.compensate_run(resource_id),
            "compactRun": lambda: client.compact_run(resource_id),
            "listSkillInvocations": client.list_skill_invocations,
            "recordSkillInvocation": lambda: client.record_skill_invocation(RecordSkillInvocationRequest(agent_id="a", instance_id="i", skill_name="s")),
            "getCurrentTenant": client.current_tenant,
            "listTenants": client.list_tenants,
            "getTenant": lambda: client.get_tenant(tenant_id),
            "putTenant": lambda: client.put_tenant(TenantSpec(id=tenant_id, display_name="Contract Tenant"), 1),
            "deleteTenant": lambda: client.delete_tenant(tenant_id, 1),
            "getTenantSummary": lambda: client.get_tenant_summary(tenant_id),
            "searchPriceCatalog": client.search_price_catalog,
            "importPriceCatalog": lambda: client.import_price_catalog(PriceCatalogImportRequest(ids=["openai/gpt-4o"])),
            "listLicensedRoster": client.list_licensed_roster,
            "syncLicensedRoster": lambda: client.sync_licensed_roster({"seats": []}),
            "deleteLicensedRoster": lambda: client.delete_licensed_roster(resource_id),
            "simulateAccessPoint": lambda: client.simulate_access_point(resource_id, "mock-gpt-ha"),
            "explainRequest": lambda: client.explain_request(resource_id),
            "queryUsageRecords": client.list_usage_records,
            "getUsageRecord": lambda: client.get_usage_record(resource_id),
            "summarizeUsage": client.usage_summary,
            "getReadiness": client.get_readiness,
            "bulkBudgetAdjustments": lambda: client.bulk_budget_adjustments(
                resource_id,
                BulkAdjustmentRequest(
                    idempotency_key="ik-1",
                    mode="top_up",
                    unit="usd",
                    items=[BulkAdjustmentItem(scope_key="user:alice", amount="10.00")],
                ),
            ),
            "getMyBudgets": client.my_budgets,
            "getMyUsage": client.my_usage,
            "listMyTopUpRequests": client.list_my_top_up_requests,
            "createMyTopUpRequest": lambda: client.create_my_top_up_request(
                CreateTopUpRequestBody(
                    budget_id=resource_id,
                    requested_amount="25.00",
                    justification="release deadline",
                )
            ),
            "listTopUpRequests": client.list_top_up_requests,
            "getTopUpRequest": lambda: client.get_top_up_request(resource_id),
            "decideTopUpRequest": lambda: client.decide_top_up_request(
                resource_id, DecideTopUpRequestBody(decision="approve")
            ),
            "exportUsage": client.export_usage,
            "recordUsageProductivity": lambda: client.record_usage_productivity(
                ProductivityReportRequest(client_request_id="cr-1", tool_calls_accepted=3)
            ),
            "listContractDiscounts": client.list_contract_discounts,
            "getContractDiscount": lambda: client.get_contract_discount(resource_id),
            "putContractDiscount": lambda: client.put_contract_discount(
                ContractDiscount(
                    id=resource_id,
                    effective_from="2026-01-01T00:00:00Z",
                    discount_pct="15.0",
                ),
                3,
            ),
            "deleteContractDiscount": lambda: client.delete_contract_discount(resource_id, 3),
            "listLicensedSeats": client.list_licensed_seats,
            "bulkPutLicensedSeats": lambda: client.bulk_put_licensed_seats(
                BulkLicensedSeatsRequest(seats=[LicensedSeat(principal_id="alice", active=True)])
            ),
            "getLicensedSeat": lambda: client.get_licensed_seat(resource_id),
            "putLicensedSeat": lambda: client.put_licensed_seat(
                resource_id, LicensedSeat(principal_id="alice", active=True), 3
            ),
            "deleteLicensedSeat": lambda: client.delete_licensed_seat(resource_id, 3),
        }
        seen = set()
        without_method = set()
        quoted = quote(resource_id, safe="")
        for path, methods in SCHEMA["paths"].items():
            for method, operation in methods.items():
                if "python" not in operation["x-aiplex-clients"]:
                    assert "Fleet" in operation["operationId"]
                    without_method.add(operation["operationId"])
                    continue
                with pytest.raises(AiplexError) as refusal:
                    calls[operation["operationId"]]()
                assert refusal.value.code == "CONTRACT_PROBE"
                request = requests[-1]
                assert request.method == method.upper()
                if path.startswith("/api/v1/tenants/"):
                    expected_path = path.replace("{id}", quote(tenant_id, safe=""))
                else:
                    expected_path = (
                        path.replace("{id}", quoted)
                        .replace("{run_id}", quoted)
                        .replace("{apid}", quoted)
                        .replace("{agent}", quoted)
                        .replace("{kind}", "user")
                        .replace("{clientId}", quoted)
                        .replace("{group}", quoted)
                        .replace("{adj_id}", quote(adj_id, safe=""))
                        .replace("{key}", quoted)
                        .replace("{roster_id}", quoted)
                    )
                assert urlsplit(str(request.url)).path.rstrip("/") == expected_path.rstrip("/")
                seen.add(operation["operationId"])
        assert seen == set(calls)
        assert len(without_method) == 16


def test_async_enterprise_operations_send_manifest_methods_and_paths():
    import asyncio
    from aiplex import AsyncClient

    enterprise_specs: list[tuple[str, str, str]] = [
        ("bulkBudgetAdjustments", "POST", "/api/v1/budgets/{id}/adjustments:bulk"),
        ("getMyBudgets", "GET", "/api/v1/me/budgets"),
        ("getMyUsage", "GET", "/api/v1/me/usage"),
        ("listMyTopUpRequests", "GET", "/api/v1/me/top-up-requests"),
        ("createMyTopUpRequest", "POST", "/api/v1/me/top-up-requests"),
        ("listTopUpRequests", "GET", "/api/v1/top-up-requests"),
        ("getTopUpRequest", "GET", "/api/v1/top-up-requests/{id}"),
        ("decideTopUpRequest", "POST", "/api/v1/top-up-requests/{id}/decide"),
        ("exportUsage", "GET", "/api/v1/usage/export"),
        ("recordUsageProductivity", "POST", "/api/v1/usage/productivity"),
        ("listContractDiscounts", "GET", "/api/v1/usage/discounts"),
        ("getContractDiscount", "GET", "/api/v1/usage/discounts/{id}"),
        ("putContractDiscount", "PUT", "/api/v1/usage/discounts/{id}"),
        ("deleteContractDiscount", "DELETE", "/api/v1/usage/discounts/{id}"),
        ("listLicensedSeats", "GET", "/api/v1/usage/licensed-seats"),
        ("bulkPutLicensedSeats", "PUT", "/api/v1/usage/licensed-seats"),
        ("getLicensedSeat", "GET", "/api/v1/usage/licensed-seats/{id}"),
        ("putLicensedSeat", "PUT", "/api/v1/usage/licensed-seats/{id}"),
        ("deleteLicensedSeat", "DELETE", "/api/v1/usage/licensed-seats/{id}"),
    ]

    async def run() -> None:
        requests: list[httpx.Request] = []
        resource_id = "contract?probe"
        quoted = quote(resource_id, safe="")

        async def probe(request: httpx.Request) -> httpx.Response:
            requests.append(request)
            return httpx.Response(418, json={"code": "CONTRACT_PROBE", "message": "probe"})

        async with httpx.AsyncClient(transport=httpx.MockTransport(probe)) as transport:
            client = AsyncClient("https://aiplex.invalid", "session", http_client=transport)
            async_calls = {
                "bulkBudgetAdjustments": lambda: client.bulk_budget_adjustments(
                    resource_id,
                    {"idempotency_key": "ik-1", "mode": "top_up", "unit": "usd", "items": []},
                ),
                "getMyBudgets": client.my_budgets,
                "getMyUsage": client.my_usage,
                "listMyTopUpRequests": client.list_my_top_up_requests,
                "createMyTopUpRequest": lambda: client.create_my_top_up_request(
                    {"budget_id": resource_id, "requested_amount": "10.00", "justification": "test"}
                ),
                "listTopUpRequests": client.list_top_up_requests,
                "getTopUpRequest": lambda: client.get_top_up_request(resource_id),
                "decideTopUpRequest": lambda: client.decide_top_up_request(
                    resource_id, {"decision": "approve"}
                ),
                "exportUsage": client.export_usage,
                "recordUsageProductivity": lambda: client.record_usage_productivity(
                    {"client_request_id": "cr-1", "tool_calls_accepted": 1}
                ),
                "listContractDiscounts": client.list_contract_discounts,
                "getContractDiscount": lambda: client.get_contract_discount(resource_id),
                "putContractDiscount": lambda: client.put_contract_discount(
                    {"id": resource_id, "effective_from": "2026-01-01T00:00:00Z", "discount_pct": "10"}, 3
                ),
                "deleteContractDiscount": lambda: client.delete_contract_discount(resource_id, 3),
                "listLicensedSeats": client.list_licensed_seats,
                "bulkPutLicensedSeats": lambda: client.bulk_put_licensed_seats({"seats": []}),
                "getLicensedSeat": lambda: client.get_licensed_seat(resource_id),
                "putLicensedSeat": lambda: client.put_licensed_seat(
                    resource_id, {"principal_id": "alice", "active": True}, 3
                ),
                "deleteLicensedSeat": lambda: client.delete_licensed_seat(resource_id, 3),
            }
            for op_id, expected_method, tmpl_path in enterprise_specs:
                with pytest.raises(AiplexError) as refusal:
                    await async_calls[op_id]()
                assert refusal.value.code == "CONTRACT_PROBE"
                req = requests[-1]
                assert req.method == expected_method
                assert urlsplit(str(req.url)).path == tmpl_path.replace("{id}", quoted)

    asyncio.run(run())
