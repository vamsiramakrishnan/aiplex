// Generated from schemas/control-plane/openapi.json. Do not edit.
// Regenerate with npm --prefix sdk/typescript run generate:contract.

export interface paths {
    "/.well-known/aiplex-auth": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["discoverLogin"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/ap/{apid}/.well-known/agent.json": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getAccessPointAgentCard"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/ap/{apid}/a2a/{agent}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description JSON-RPC 2.0 A2A gateway for tasks/send, tasks/get, tasks/cancel, and tasks/sendSubscribe (SSE). */
        post: operations["callA2AGateway"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/a2a/delegations": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listDelegations"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/a2a/delegations/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getDelegation"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/a2a/delegations/{id}/chain": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getDelegationChain"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/a2a/shared": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listSharedAgents"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/a2a/shared/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getSharedAgent"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/a2a/shared/{id}/invoke": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["invokeSharedAgent"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/access-points/": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description Operators receive full resource records; other admitted callers receive reduced views. limit or cursor opts into a page envelope; no paging keys retains the legacy array. */
        get: operations["listAccessPoints"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/access-points/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getAccessPoint"];
        /** @description Create at revision 0 or replace the complete saved spec at its current revision. This is not a PATCH; omitted policy fields are removed. Unknown fields are rejected by this server version. */
        put: operations["putAccessPoint"];
        post?: never;
        delete: operations["deleteAccessPoint"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/access-points/{id}/simulate": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Check a model with the signed-in administrator's grants and an optional draft access policy. Never calls a provider or reserves quota. A result of eligible does not authorize dispatch. */
        post: operations["simulateAccessPoint"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/agents/identities/verify": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["verifyAgentIdentityToken"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/agents/identity-presets": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listAgentIdentityPresets"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/agents/{clientId}/identities": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listAgentIdentities"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/agents/{clientId}/identities/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getAgentIdentity"];
        put: operations["putAgentIdentity"];
        post?: never;
        delete: operations["deleteAgentIdentity"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/agents/{clientId}/identities/{id}/plan": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["planAgentIdentity"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/alerts/event-types": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listAlertEventTypes"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/alerts/webhooks": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listAlertWebhooks"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/alerts/webhooks/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getAlertWebhook"];
        put: operations["putAlertWebhook"];
        post?: never;
        delete: operations["deleteAlertWebhook"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/alerts/webhooks/{id}/test": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["testAlertWebhook"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/approvals": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listApprovals"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/approvals/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getApproval"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/approvals/{id}/approve": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["approveRequest"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/approvals/{id}/deny": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["denyRequest"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/approvals/{id}/revoke": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["revokeApproval"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/attestations": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listAttestations"];
        put?: never;
        post: operations["createAttestation"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/attestations/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getAttestation"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/audit": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listAuditEvents"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/audit/checkpoint": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getAuditCheckpoint"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/audit/export": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["exportAuditEvents"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listBudgets"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/override-groups/{group}/adjustments": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listOverrideGroupAdjustments"];
        put: operations["putOverrideGroupAdjustment"];
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/override-groups/{group}/adjustments/{adj_id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post?: never;
        delete: operations["deleteOverrideGroupAdjustment"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/override-groups/{group}/adjustments:bulk": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Apply up to 25,000 override-group adjustments (replace, idempotent top_up, or delete) in bounded transactional storage chunks. */
        post: operations["bulkOverrideGroupAdjustments"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/override-groups/{group}/top-ups": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["createOverrideGroupTopUp"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/preview": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["previewBudget"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getBudget"];
        put: operations["putBudget"];
        post?: never;
        delete: operations["deleteBudget"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/{id}/adjustments": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listBudgetAdjustments"];
        put: operations["putBudgetAdjustment"];
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/{id}/adjustments/{adj_id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post?: never;
        delete: operations["deleteBudgetAdjustment"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/{id}/adjustments:bulk": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Validate or apply up to 20,000 per-principal budget adjustments (16 MiB) for a budget. The API applies an idempotency_key once and answers a repeat of the same request with the first result, so a request without an answer can be sent again unchanged. */
        post: operations["bulkBudgetAdjustments"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/{id}/status": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description Top spenders and zero-usage seats are summed from the usage ledger, which takes longer the more calls the window holds. Both need the admin role. */
        get: operations["getBudgetStatus"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/budgets/{id}/top-ups": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["createBudgetTopUp"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/dashboard/denials": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listPolicyDenials"];
        put?: never;
        post: operations["recordPolicyDenial"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/dashboard/stats": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getDashboardStats"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/egress/evaluate": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["evaluateEgress"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/egress/settle": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["settleEgress"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/fleet/devices": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listFleetDevices"];
        put?: never;
        /** @description Pins one agent identity binding to a device, a ring and an operating system. The device principal is derived from the binding; the body cannot supply it. */
        post: operations["enrollFleetDevice"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/fleet/devices/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getFleetDevice"];
        /** @description Moves an enrolled device to another ring or operating system at its current revision. It cannot create a device; enrollment is the POST. */
        put: operations["updateFleetDevice"];
        post?: never;
        /** @description Removes the device and, best effort, its current enrollment's evidence. */
        delete: operations["deleteFleetDevice"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/fleet/receipts": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description One device or developer receipt, keyed by receipt_id. Sending the same receipt again returns 200 with replayed true and applied false; the same receipt_id with a different body is FLEET_RECEIPT_CONFLICT. The tenant, device and developer come from the verified credential, never the body. */
        post: operations["submitFleetReceipt"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/fleet/rings": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listFleetRings"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/fleet/rings/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getFleetRing"];
        /** @description Create at revision 0 or replace the complete ring at its current revision. Setting retired true takes the ring out of new rollouts, enrollments and moves; setting it false brings it back. */
        put: operations["putFleetRing"];
        post?: never;
        /** @description Removes a retired ring that no rollout (in any state) and no device lists. */
        delete: operations["deleteFleetRing"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/fleet/rollouts": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listFleetRollouts"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/fleet/rollouts/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getFleetRollout"];
        /** @description Without a positive If-Match this creates the rollout: it is saved as preparing, takes one claim per ring and operating system, and is activated in one revision-checked write (revision 2). Repeating the same create resumes an interrupted one. With If-Match it updates the editable fields of the rollout; the server owns status. */
        put: operations["putFleetRollout"];
        post?: never;
        /** @description Removes a preparing, completed or rolled back rollout and releases its claims. */
        delete: operations["deleteFleetRollout"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/fleet/rollouts/{id}/decisions": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Apply one decision (promote, pause, resume, rollback or complete) to the rollout at its current revision. A promotion needs the gate of the ring it leaves to be met unless override_gate is set with a reason. */
        post: operations["decideFleetRollout"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/fleet/rollouts/{id}/status": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getFleetRolloutStatus"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/iam/whoami": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description Resolve the caller's verified identity, roles, scopes, tenant status, groups_known, and token expiration. */
        get: operations["getIdentity"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/discover": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["discoverOIDC"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/oauth-profiles": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listOAuthProfiles"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/oauth-profiles/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getOAuthProfile"];
        put: operations["putOAuthProfile"];
        post?: never;
        delete: operations["deleteOAuthProfile"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/oauth-profiles/{id}/authorize": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["startOAuthAuthorization"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/oauth-profiles/{id}/callback": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["completeOAuthAuthorization"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/oauth-profiles/{id}/session": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post?: never;
        /** @description Revokes the authenticated caller's own delegated OAuth session without resource CAS. */
        delete: operations["revokeOAuthSession"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/oauth-profiles/{id}/status": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getOAuthStatus"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/user-provider-presets": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listUserIdentityPresets"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/user-providers": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listUserIdentityProviders"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/user-providers/verify": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["verifyUserIdentityToken"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/user-providers/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getUserIdentityProvider"];
        put: operations["putUserIdentityProvider"];
        post?: never;
        delete: operations["deleteUserIdentityProvider"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/user-providers/{id}/membership/invalidate": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["invalidateUserMembership"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/identity/user-providers/{id}/plan": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["planUserIdentityProvider"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/inspection/coverage": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["inspectionCoverage"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/inspection/preview": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["previewInspection"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/integrations/envoylite/render": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["renderEnvoyLite"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/integrations/mdm/catalog": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getMDMCatalog"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/integrations/mdm/render": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["renderMDM"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/marketplace": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listMarketplace"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/marketplace/analytics": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getMarketplaceAnalytics"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/mcp/connections/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getToolConnection"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/mcp/connections/{id}/authorization": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getToolAuthorization"];
        put?: never;
        post: operations["startToolAuthorization"];
        /** @description Revokes the authenticated caller's own delegated OAuth tool session without resource CAS. */
        delete: operations["revokeToolAuthorization"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/mcp/connections/{id}/authorization/complete": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["completeToolAuthorization"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/mcp/connections/{id}/invoke": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description JSON-RPC 2.0 MCP connection invocation (tools/list and tools/call). */
        post: operations["callConnectionTool"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/mcp/connections/{id}/rules/test": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["testToolRules"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/me/budgets": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description List effective direct budgets, current window headroom, and active top-ups for the verified caller principal. */
        get: operations["getMyBudgets"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/me/top-up-requests": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description List self-service top-up requests submitted by the verified caller principal. */
        get: operations["listMyTopUpRequests"];
        put?: never;
        /** @description Submit a self-service budget top-up request for the current window of a per_principal budget. */
        post: operations["createMyTopUpRequest"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/me/usage": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description Summarize usage strictly scoped to the verified caller principal by model, billing tier, workflow loop, and time window. */
        get: operations["getMyUsage"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/memory/namespaces": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listMemoryNamespaces"];
        put?: never;
        post: operations["createMemoryNamespace"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/memory/namespaces/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getMemoryNamespace"];
        put: operations["updateMemoryNamespace"];
        post?: never;
        delete: operations["deleteMemoryNamespace"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/memory/namespaces/{id}/entries": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listMemoryEntries"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/memory/namespaces/{id}/entries/{key}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getMemoryEntry"];
        put: operations["putMemoryEntry"];
        post?: never;
        delete: operations["deleteMemoryEntry"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/memory/namespaces/{id}/search": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["searchMemory"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/memory/namespaces/{id}/shares": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put: operations["updateMemoryNamespaceShares"];
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/modules/capabilities": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description Availability is explanatory metadata, never authorization. Missing or unavailable capability data must not enable an action. */
        get: operations["listCapabilities"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/overview/access-points": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listOverviewAccessPoints"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/overview/access-points/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getOverviewAccessPoint"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/overview/access-points/{id}/connect": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["connectAccessPoint"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/overview/diagnostics": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getOverviewDiagnostics"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/overview/subjects": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listOverviewSubjects"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/overview/subjects/{kind}/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getOverviewSubject"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/platform/posture": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getPlatformPosture"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/policies/": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listAccessPolicies"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/policies/explain": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Dry-run the tenant access policy stack (optionally overlaying an unsaved candidate policy) without writing ledger records. */
        post: operations["explainAccessPolicy"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/policies/project": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Compute effective allowed and denied models for a single group against a saved access point. */
        post: operations["projectAccessPolicies"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/policies/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getAccessPolicy"];
        /** @description Create at revision 0 or replace the complete access policy spec at its current revision. */
        put: operations["putAccessPolicy"];
        post?: never;
        delete: operations["deleteAccessPolicy"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/policies/{id}/test": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Dry-run a saved or inline access policy against synthetic request facts. */
        post: operations["testAccessPolicy"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listRuns"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/_health": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getRunsHealth"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getRun"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}/budgets": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listRunBudgets"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}/cancel": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["cancelRun"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}/compact": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["compactRun"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}/compensate": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["compensateRun"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}/effects": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listRunEffects"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}/events": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listRunEvents"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}/obligations": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listRunObligations"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}/operator-audit": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listRunOperatorAudit"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}/reconcile": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["reconcileRun"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}/redrive": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["redriveRun"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/runs/{run_id}/signal": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["signalRun"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/sandboxes/activate": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Bind the runtime ID to a reserved lease at its current generation. */
        post: operations["activateSandbox"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/sandboxes/admit": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Preview eligibility for an attempt without holding capacity. Does not authorize a launch. */
        post: operations["admitSandbox"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/sandboxes/cancel": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Request cancellation of this lease and its descendants. Each lease retains capacity until teardown is confirmed. */
        post: operations["cancelSandbox"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/sandboxes/leases": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description List outstanding reservations, including expired leases pending teardown. Administrators see all schedulers in the tenant. */
        get: operations["listSandboxLeases"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/sandboxes/leases/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description Read a lease including any final receipt. Administrators can inspect any scheduler in the tenant. */
        get: operations["getSandboxLease"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/sandboxes/policy": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description Read the current tenant policy and its revision. */
        get: operations["getSandboxPolicy"];
        /** @description Create the tenant policy at revision 0 or replace it with the current revision in If-Match. Existing reservations continue to count. */
        put: operations["putSandboxPolicy"];
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/sandboxes/reconcile": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Record administrator evidence of teardown for a tenant lease. A settled receipt cannot be replaced. */
        post: operations["reconcileSandboxLease"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/sandboxes/renew": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Extend an active lease from now, within the total lifetime limit. Use the new generation for subsequent operations. */
        post: operations["renewSandbox"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/sandboxes/reserve": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Hold tenant capacity for a scheduler attempt. Replaying an identical attempt returns its current lease, including a terminal result. */
        post: operations["reserveSandbox"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/sandboxes/settle": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Record a scheduler receipt for this generation. An unknown outcome retains capacity until administrator reconciliation. */
        post: operations["settleSandbox"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/skills/invocations": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listSkillInvocations"];
        put?: never;
        post: operations["recordSkillInvocation"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/tenant": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getCurrentTenant"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/tenants": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["listTenants"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/tenants/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getTenant"];
        put: operations["putTenant"];
        post?: never;
        delete: operations["deleteTenant"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/tenants/{id}/summary": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getTenantSummary"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/top-up-requests": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description List top-up requests visible to the caller as an operator, eligible approver, or requester. */
        get: operations["listTopUpRequests"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/top-up-requests/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description Retrieve a visible top-up request; invisible requests return 404 NOT_FOUND. */
        get: operations["getTopUpRequest"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/top-up-requests/{id}/decide": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Approve or reject a pending top-up request, atomically granting a window-expiring top-up adjustment on approval while blocking self-approval. */
        post: operations["decideTopUpRequest"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/discounts": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description List effective-dated tenant contract discounts (requires admin, deployer, or finops_viewer role). */
        get: operations["listContractDiscounts"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/discounts/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description Retrieve one tenant contract discount with its revision ETag. */
        get: operations["getContractDiscount"];
        /** @description Create or replace an effective-dated contract discount with If-Match CAS. */
        put: operations["putContractDiscount"];
        post?: never;
        /** @description Delete a contract discount with required positive If-Match CAS revision. */
        delete: operations["deleteContractDiscount"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/export": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description Export usage records or grouped summaries as CSV or JSONL for admin or finops_viewer callers. */
        get: operations["exportUsage"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/licensed-roster": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description List seats in a tenant's imported licensed roster using prefix-scoped cursor pagination. */
        get: operations["listLicensedRoster"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/licensed-roster/{roster_id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post?: never;
        /** @description Delete every seat in the named licensed roster idempotently in bounded chunks. */
        delete: operations["deleteLicensedRoster"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/licensed-roster:sync": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Import or reconcile up to 25,000 seats in a licensed roster in bounded 250-op chunks. */
        post: operations["syncLicensedRoster"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/licensed-seats": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description List licensed-seat roster resources used for zero-usage seat export joins. */
        get: operations["listLicensedSeats"];
        /** @description Upsert up to 20,000 licensed-seat records atomically against current stored revisions without a single-resource If-Match header. */
        put: operations["bulkPutLicensedSeats"];
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/licensed-seats/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /** @description Retrieve one licensed-seat resource with its revision ETag. */
        get: operations["getLicensedSeat"];
        /** @description Create or replace a single licensed-seat record with If-Match CAS. */
        put: operations["putLicensedSeat"];
        post?: never;
        /** @description Delete a licensed-seat record with required positive If-Match CAS revision. */
        delete: operations["deleteLicensedSeat"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/price-catalog": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["searchPriceCatalog"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/price-catalog/import": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        post: operations["importPriceCatalog"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/productivity": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /** @description Record metadata-only developer productivity metrics attributed strictly to the verified caller. */
        post: operations["recordUsageProductivity"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/records": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["queryUsageRecords"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/records/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getUsageRecord"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/requests/{id}/explanation": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["explainRequest"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/api/v1/usage/summary": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["summarizeUsage"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/readyz": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getReadiness"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
}
export type webhooks = Record<string, never>;
export interface components {
    schemas: {
        /** A2AGatewayRPCRequest */
        A2AGatewayRPCRequest: {
            jsonrpc: string;
            id: unknown;
            method: string;
            params?: {
                [key: string]: unknown;
            };
        };
        /** A2AGatewayRPCResponse */
        A2AGatewayRPCResponse: {
            jsonrpc: string;
            id: unknown;
            result?: unknown;
            error?: null | {
                code: number;
                message: string;
                data?: unknown;
            };
        };
        /** APIError */
        APIError: {
            code: string;
            message: string;
            details?: {
                [key: string]: unknown;
            };
            request_id?: string;
            trace_id?: string;
        };
        /** AccessPoint */
        AccessPoint: {
            id: string;
            display_name?: string;
            caller_kinds: null | string[];
            subjects: {
                groups?: null | {
                    source: string;
                    id: string;
                }[];
                principals?: null | string[];
                agents?: null | string[];
                client_registrations?: null | string[];
            };
            models?: null | {
                name: string;
                surface_ref?: string;
                native_model?: string;
                bridge?: string;
                capabilities?: null | {
                    default_tier?: string;
                    /** Format: int64 */
                    input_token_limit?: number;
                    /** Format: int64 */
                    output_token_limit?: number;
                    thinking_supported?: boolean;
                };
                backends?: null | {
                    surface_ref: string;
                    native_model: string;
                    bridge?: string;
                    weight?: null | number;
                    priority?: number;
                }[];
                routing?: null | {
                    strategy?: string;
                    retry?: null | {
                        max_attempts?: number;
                        on?: null | string[];
                        /** Format: int64 */
                        base_backoff_ms?: number;
                        /** Format: int64 */
                        max_backoff_ms?: number;
                        /** Format: int64 */
                        max_retry_after_ms?: number;
                    };
                    fallback?: null | {
                        disabled?: boolean;
                        on?: null | string[];
                        on_quota_denied?: string;
                        on_rate_limited?: string;
                    };
                    breaker?: null | {
                        disabled?: boolean;
                        failure_threshold?: number;
                        /** Format: int64 */
                        open_ms?: number;
                    };
                    lowest_cost?: null | {
                        input_weight?: number;
                        output_weight?: number;
                        require_price?: boolean;
                    };
                    affinity?: null | {
                        mode?: string;
                        max_prefix_bytes?: number;
                    };
                    /** Format: int64 */
                    deadline_ms?: number;
                };
                cache?: null | {
                    ttl: string;
                    scope?: string;
                    /** Format: int64 */
                    max_entry_bytes?: number;
                };
            }[];
            tools?: null | {
                connection_ref: string;
                expose?: null | string[];
                rules?: null | {
                    id: string;
                    description?: string;
                    when: string;
                    effect: string;
                    message?: string;
                }[];
            }[];
            skills?: null | {
                instance_ref: string;
            }[];
            agents?: null | {
                name: string;
                connection_ref: string;
            }[];
            memory_namespaces?: null | string[];
            min_skill_trust_tier?: string;
            min_agent_trust_tier?: string;
            skill_rules?: null | {
                id: string;
                description?: string;
                when: string;
                effect: string;
                message?: string;
            }[];
            agent_rules?: null | {
                id: string;
                description?: string;
                when: string;
                effect: string;
                message?: string;
            }[];
            qos?: null | {
                class: string;
                weight?: number;
                scope?: string;
                limits?: null | {
                    /** Format: int64 */
                    requests_per_minute?: number;
                    /** Format: int64 */
                    tokens_per_minute?: number;
                    /** Format: int64 */
                    concurrency?: number;
                };
                budget_refs?: null | string[];
            };
            project?: string;
            labels?: {
                [key: string]: string;
            };
            telemetry_ack_verbs?: null | string[];
            /** Format: int64 */
            max_telemetry_body_bytes?: number;
            browser_policy?: null | {
                allowed_origins?: null | string[];
                allow_credentials?: boolean;
                max_age_seconds?: number;
            };
        };
        /** AccessPointAgent */
        AccessPointAgent: {
            name: string;
            connection_ref: string;
        };
        AccessPointCallerView: {
            id: string;
            display_name?: string;
            endpoints: null | {
                kind: string;
                url: string;
            }[];
        };
        /** @description Operators receive a full resource record; admitted nonoperators receive only the caller view. Typed record SDK methods require operator access. */
        AccessPointDetail: components["schemas"]["AccessPointRecord"] | components["schemas"]["AccessPointCallerView"];
        /** AccessPointLimit */
        AccessPointLimit: {
            /** Format: int64 */
            requests_per_minute?: number;
            /** Format: int64 */
            tokens_per_minute?: number;
            /** Format: int64 */
            concurrency?: number;
        };
        AccessPointList: ((components["schemas"]["AccessPointRecord"] | components["schemas"]["AccessPointCallerView"])[] | null) | components["schemas"]["AccessPointPage"];
        /** AccessPointModel */
        AccessPointModel: {
            name: string;
            surface_ref?: string;
            native_model?: string;
            bridge?: string;
            capabilities?: null | {
                default_tier?: string;
                /** Format: int64 */
                input_token_limit?: number;
                /** Format: int64 */
                output_token_limit?: number;
                thinking_supported?: boolean;
            };
            backends?: null | {
                surface_ref: string;
                native_model: string;
                bridge?: string;
                weight?: null | number;
                priority?: number;
            }[];
            routing?: null | {
                strategy?: string;
                retry?: null | {
                    max_attempts?: number;
                    on?: null | string[];
                    /** Format: int64 */
                    base_backoff_ms?: number;
                    /** Format: int64 */
                    max_backoff_ms?: number;
                    /** Format: int64 */
                    max_retry_after_ms?: number;
                };
                fallback?: null | {
                    disabled?: boolean;
                    on?: null | string[];
                    on_quota_denied?: string;
                    on_rate_limited?: string;
                };
                breaker?: null | {
                    disabled?: boolean;
                    failure_threshold?: number;
                    /** Format: int64 */
                    open_ms?: number;
                };
                lowest_cost?: null | {
                    input_weight?: number;
                    output_weight?: number;
                    require_price?: boolean;
                };
                affinity?: null | {
                    mode?: string;
                    max_prefix_bytes?: number;
                };
                /** Format: int64 */
                deadline_ms?: number;
            };
            cache?: null | {
                ttl: string;
                scope?: string;
                /** Format: int64 */
                max_entry_bytes?: number;
            };
        };
        /** @description Continue while next_cursor is present, including an empty records page. scanned counts backend work, not total matches. */
        AccessPointPage: {
            next_cursor?: string;
            records: (components["schemas"]["AccessPointRecord"] | components["schemas"]["AccessPointCallerView"])[] | null;
            scanned?: number;
        };
        /** AccessPointQoS */
        AccessPointQoS: {
            class: string;
            weight?: number;
            scope?: string;
            limits?: null | {
                /** Format: int64 */
                requests_per_minute?: number;
                /** Format: int64 */
                tokens_per_minute?: number;
                /** Format: int64 */
                concurrency?: number;
            };
            budget_refs?: null | string[];
        };
        /** AccessPointRecord */
        AccessPointRecord: {
            tenant_id: string;
            kind: string;
            id: string;
            /** Format: uint64 */
            revision: number;
            spec: {
                id: string;
                display_name?: string;
                caller_kinds: null | string[];
                subjects: {
                    groups?: null | {
                        source: string;
                        id: string;
                    }[];
                    principals?: null | string[];
                    agents?: null | string[];
                    client_registrations?: null | string[];
                };
                models?: null | {
                    name: string;
                    surface_ref?: string;
                    native_model?: string;
                    bridge?: string;
                    capabilities?: null | {
                        default_tier?: string;
                        /** Format: int64 */
                        input_token_limit?: number;
                        /** Format: int64 */
                        output_token_limit?: number;
                        thinking_supported?: boolean;
                    };
                    backends?: null | {
                        surface_ref: string;
                        native_model: string;
                        bridge?: string;
                        weight?: null | number;
                        priority?: number;
                    }[];
                    routing?: null | {
                        strategy?: string;
                        retry?: null | {
                            max_attempts?: number;
                            on?: null | string[];
                            /** Format: int64 */
                            base_backoff_ms?: number;
                            /** Format: int64 */
                            max_backoff_ms?: number;
                            /** Format: int64 */
                            max_retry_after_ms?: number;
                        };
                        fallback?: null | {
                            disabled?: boolean;
                            on?: null | string[];
                            on_quota_denied?: string;
                            on_rate_limited?: string;
                        };
                        breaker?: null | {
                            disabled?: boolean;
                            failure_threshold?: number;
                            /** Format: int64 */
                            open_ms?: number;
                        };
                        lowest_cost?: null | {
                            input_weight?: number;
                            output_weight?: number;
                            require_price?: boolean;
                        };
                        affinity?: null | {
                            mode?: string;
                            max_prefix_bytes?: number;
                        };
                        /** Format: int64 */
                        deadline_ms?: number;
                    };
                    cache?: null | {
                        ttl: string;
                        scope?: string;
                        /** Format: int64 */
                        max_entry_bytes?: number;
                    };
                }[];
                tools?: null | {
                    connection_ref: string;
                    expose?: null | string[];
                    rules?: null | {
                        id: string;
                        description?: string;
                        when: string;
                        effect: string;
                        message?: string;
                    }[];
                }[];
                skills?: null | {
                    instance_ref: string;
                }[];
                agents?: null | {
                    name: string;
                    connection_ref: string;
                }[];
                memory_namespaces?: null | string[];
                min_skill_trust_tier?: string;
                min_agent_trust_tier?: string;
                skill_rules?: null | {
                    id: string;
                    description?: string;
                    when: string;
                    effect: string;
                    message?: string;
                }[];
                agent_rules?: null | {
                    id: string;
                    description?: string;
                    when: string;
                    effect: string;
                    message?: string;
                }[];
                qos?: null | {
                    class: string;
                    weight?: number;
                    scope?: string;
                    limits?: null | {
                        /** Format: int64 */
                        requests_per_minute?: number;
                        /** Format: int64 */
                        tokens_per_minute?: number;
                        /** Format: int64 */
                        concurrency?: number;
                    };
                    budget_refs?: null | string[];
                };
                project?: string;
                labels?: {
                    [key: string]: string;
                };
                telemetry_ack_verbs?: null | string[];
                /** Format: int64 */
                max_telemetry_body_bytes?: number;
                browser_policy?: null | {
                    allowed_origins?: null | string[];
                    allow_credentials?: boolean;
                    max_age_seconds?: number;
                };
            };
        };
        /** AccessPointSkill */
        AccessPointSkill: {
            instance_ref: string;
        };
        /** AccessPointSubjects */
        AccessPointSubjects: {
            groups?: null | {
                source: string;
                id: string;
            }[];
            principals?: null | string[];
            agents?: null | string[];
            client_registrations?: null | string[];
        };
        /** AccessPointTool */
        AccessPointTool: {
            connection_ref: string;
            expose?: null | string[];
            rules?: null | {
                id: string;
                description?: string;
                when: string;
                effect: string;
                message?: string;
            }[];
        };
        /** AccessPolicy */
        AccessPolicy: {
            id?: string;
            description?: string;
            scope: {
                kind: string;
                id?: string;
            };
            planes?: null | string[];
            mode: string;
            default_effect?: string;
            subjects?: null | {
                any?: boolean;
                principals?: null | string[];
                subjects?: null | string[];
                groups?: null | {
                    source?: string;
                    id: string;
                }[];
                roles?: null | string[];
                workloads?: null | string[];
                scopes?: null | string[];
            };
            rules?: null | {
                id: string;
                description?: string;
                planes?: null | string[];
                effect: string;
                approval?: null | {
                    ttl_seconds?: number;
                    max_uses?: number;
                    approver_roles?: null | string[];
                    approver_groups?: null | {
                        source?: string;
                        id: string;
                    }[];
                    require_justification?: boolean;
                };
                subjects?: {
                    any?: boolean;
                    principals?: null | string[];
                    subjects?: null | string[];
                    groups?: null | {
                        source?: string;
                        id: string;
                    }[];
                    roles?: null | string[];
                    workloads?: null | string[];
                    scopes?: null | string[];
                };
                except?: null | {
                    any?: boolean;
                    principals?: null | string[];
                    subjects?: null | string[];
                    groups?: null | {
                        source?: string;
                        id: string;
                    }[];
                    roles?: null | string[];
                    workloads?: null | string[];
                    scopes?: null | string[];
                };
                targets?: {
                    any?: boolean;
                    models?: null | string[];
                    native_models?: null | string[];
                    providers?: null | string[];
                    surfaces?: null | string[];
                    protocols?: null | string[];
                    operations?: null | string[];
                    model_labels?: {
                        [key: string]: null | string[];
                    };
                    connections?: null | string[];
                    tools?: null | string[];
                    tool_sets?: null | string[];
                    skills?: null | string[];
                    agents?: null | string[];
                    access_points?: null | string[];
                };
                when?: string;
                message?: string;
                expires_at?: null | string;
            }[];
            expires_at?: null | string;
        };
        /** AccessPolicyDecision */
        AccessPolicyDecision: {
            allowed: boolean;
            decision: string;
            requires_approval?: boolean;
            approval?: null | {
                ttl_seconds?: number;
                max_uses?: number;
                approver_roles?: null | string[];
                approver_groups?: null | {
                    source?: string;
                    id: string;
                }[];
                require_justification?: boolean;
            };
            approval_requirements?: null | {
                policy_id?: string;
                rule_id: string;
                scope: {
                    kind: string;
                    id?: string;
                };
                approval: null | {
                    ttl_seconds?: number;
                    max_uses?: number;
                    approver_roles?: null | string[];
                    approver_groups?: null | {
                        source?: string;
                        id: string;
                    }[];
                    require_justification?: boolean;
                };
            }[];
            class: string;
            reason: string;
            policy_id?: string;
            rule_id?: string;
            mode?: string;
            scope?: {
                kind: string;
                id?: string;
            };
            message?: string;
            error?: string;
        };
        /** AccessPolicyExplainRequest */
        AccessPolicyExplainRequest: {
            input: {
                plane: string;
                now?: string;
                caller: {
                    principal?: string;
                    subject?: string;
                    kind?: string;
                    workload?: string;
                    groups_known: boolean;
                    groups?: null | string[];
                    group_refs?: null | {
                        source?: string;
                        id: string;
                    }[];
                    roles?: null | string[];
                    scopes?: null | string[];
                    auth_method?: string;
                };
                access_point?: {
                    id?: string;
                    group_provider?: string;
                    labels?: {
                        [key: string]: string;
                    };
                };
                request?: {
                    tenant_id?: string;
                    method?: string;
                    path?: string;
                    protocol?: string;
                    operation?: string;
                    alias?: string;
                    client_kind?: string;
                    trace_id?: string;
                };
                model?: {
                    id?: string;
                    alias?: string;
                    native_model?: string;
                    provider?: string;
                    protocol?: string;
                    operation?: string;
                    surface_id?: string;
                    labels?: {
                        [key: string]: string;
                    };
                };
                surface?: {
                    id?: string;
                    provider?: string;
                    protocol?: string;
                    origin?: string;
                    location?: string;
                    publisher?: string;
                };
                tool?: {
                    connection_id?: string;
                    name?: string;
                    title?: string;
                    tool_set?: string;
                    annotations?: {
                        read_only_hint?: null | boolean;
                        destructive_hint?: null | boolean;
                        idempotent_hint?: null | boolean;
                        open_world_hint?: null | boolean;
                    };
                };
                args?: unknown;
                skill?: {
                    id?: string;
                    name?: string;
                    owner?: string;
                    tenant_id?: string;
                    visibility?: string;
                    scope?: string;
                    tags?: null | string[];
                    trust?: {
                        available: boolean;
                        verified: boolean;
                        tier?: string;
                        digest?: string;
                        attested: boolean;
                        quarantined: boolean;
                        has_metrics: boolean;
                        /** Format: int64 */
                        deduplicated_uses: number;
                        /** Format: int64 */
                        distinct_principals: number;
                        /** Format: int64 */
                        distinct_non_owner_principals: number;
                        score?: null | number;
                        trust_score?: null | number;
                        success_rate?: null | number;
                        wilson_lower_bound?: null | number;
                        /** Format: int64 */
                        distinct_groups?: null | number;
                    };
                };
                agent?: {
                    id?: string;
                    name?: string;
                    owner?: string;
                    tenant_id?: string;
                    visibility?: string;
                    protocol?: string;
                    skills?: null | string[];
                    trust?: {
                        available: boolean;
                        verified: boolean;
                        tier?: string;
                        digest?: string;
                        attested: boolean;
                        quarantined: boolean;
                        has_metrics: boolean;
                        /** Format: int64 */
                        deduplicated_uses: number;
                        /** Format: int64 */
                        distinct_principals: number;
                        /** Format: int64 */
                        distinct_non_owner_principals: number;
                        score?: null | number;
                        trust_score?: null | number;
                        success_rate?: null | number;
                        wilson_lower_bound?: null | number;
                        /** Format: int64 */
                        distinct_groups?: null | number;
                    };
                };
                memory?: {
                    namespace?: string;
                    key?: string;
                    operation?: string;
                    visibility?: string;
                    tags?: null | string[];
                };
                trust?: null | {
                    available: boolean;
                    verified: boolean;
                    tier?: string;
                    digest?: string;
                    attested: boolean;
                    quarantined: boolean;
                    has_metrics: boolean;
                    /** Format: int64 */
                    deduplicated_uses: number;
                    /** Format: int64 */
                    distinct_principals: number;
                    /** Format: int64 */
                    distinct_non_owner_principals: number;
                    score?: null | number;
                    trust_score?: null | number;
                    success_rate?: null | number;
                    wilson_lower_bound?: null | number;
                    /** Format: int64 */
                    distinct_groups?: null | number;
                };
            };
            candidate?: null | {
                id?: string;
                description?: string;
                scope: {
                    kind: string;
                    id?: string;
                };
                planes?: null | string[];
                mode: string;
                default_effect?: string;
                subjects?: null | {
                    any?: boolean;
                    principals?: null | string[];
                    subjects?: null | string[];
                    groups?: null | {
                        source?: string;
                        id: string;
                    }[];
                    roles?: null | string[];
                    workloads?: null | string[];
                    scopes?: null | string[];
                };
                rules?: null | {
                    id: string;
                    description?: string;
                    planes?: null | string[];
                    effect: string;
                    approval?: null | {
                        ttl_seconds?: number;
                        max_uses?: number;
                        approver_roles?: null | string[];
                        approver_groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        require_justification?: boolean;
                    };
                    subjects?: {
                        any?: boolean;
                        principals?: null | string[];
                        subjects?: null | string[];
                        groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        roles?: null | string[];
                        workloads?: null | string[];
                        scopes?: null | string[];
                    };
                    except?: null | {
                        any?: boolean;
                        principals?: null | string[];
                        subjects?: null | string[];
                        groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        roles?: null | string[];
                        workloads?: null | string[];
                        scopes?: null | string[];
                    };
                    targets?: {
                        any?: boolean;
                        models?: null | string[];
                        native_models?: null | string[];
                        providers?: null | string[];
                        surfaces?: null | string[];
                        protocols?: null | string[];
                        operations?: null | string[];
                        model_labels?: {
                            [key: string]: null | string[];
                        };
                        connections?: null | string[];
                        tools?: null | string[];
                        tool_sets?: null | string[];
                        skills?: null | string[];
                        agents?: null | string[];
                        access_points?: null | string[];
                    };
                    when?: string;
                    message?: string;
                    expires_at?: null | string;
                }[];
                expires_at?: null | string;
            };
        };
        /** AccessPolicyGroupProjection */
        AccessPolicyGroupProjection: {
            group: {
                source?: string;
                id: string;
            };
            allowed?: null | {
                model: {
                    id?: string;
                    alias?: string;
                    native_model?: string;
                    provider?: string;
                    protocol?: string;
                    operation?: string;
                    surface_id?: string;
                    labels?: {
                        [key: string]: string;
                    };
                };
                allowed: boolean;
                conditional?: boolean;
                class?: string;
                reason?: string;
                policy_id?: string;
                rule_id?: string;
                scope?: {
                    kind: string;
                    id?: string;
                };
                message?: string;
            }[];
            denied?: null | {
                model: {
                    id?: string;
                    alias?: string;
                    native_model?: string;
                    provider?: string;
                    protocol?: string;
                    operation?: string;
                    surface_id?: string;
                    labels?: {
                        [key: string]: string;
                    };
                };
                allowed: boolean;
                conditional?: boolean;
                class?: string;
                reason?: string;
                policy_id?: string;
                rule_id?: string;
                scope?: {
                    kind: string;
                    id?: string;
                };
                message?: string;
            }[];
        };
        AccessPolicyList: (components["schemas"]["AccessPolicyRecord"][] | null) | components["schemas"]["AccessPolicyPage"];
        /** @description Continue while next_cursor is present, including an empty records page. scanned counts backend work, not total matches. */
        AccessPolicyPage: {
            next_cursor?: string;
            records: components["schemas"]["AccessPolicyRecord"][] | null;
            scanned?: number;
        };
        /** AccessPolicyProjectRequest */
        AccessPolicyProjectRequest: {
            access_point_id: string;
            group: {
                source?: string;
                id: string;
            };
            now?: null | string;
        };
        /** AccessPolicyRecord */
        AccessPolicyRecord: {
            tenant_id: string;
            kind: string;
            id: string;
            /** Format: uint64 */
            revision: number;
            spec: {
                id?: string;
                description?: string;
                scope: {
                    kind: string;
                    id?: string;
                };
                planes?: null | string[];
                mode: string;
                default_effect?: string;
                subjects?: null | {
                    any?: boolean;
                    principals?: null | string[];
                    subjects?: null | string[];
                    groups?: null | {
                        source?: string;
                        id: string;
                    }[];
                    roles?: null | string[];
                    workloads?: null | string[];
                    scopes?: null | string[];
                };
                rules?: null | {
                    id: string;
                    description?: string;
                    planes?: null | string[];
                    effect: string;
                    approval?: null | {
                        ttl_seconds?: number;
                        max_uses?: number;
                        approver_roles?: null | string[];
                        approver_groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        require_justification?: boolean;
                    };
                    subjects?: {
                        any?: boolean;
                        principals?: null | string[];
                        subjects?: null | string[];
                        groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        roles?: null | string[];
                        workloads?: null | string[];
                        scopes?: null | string[];
                    };
                    except?: null | {
                        any?: boolean;
                        principals?: null | string[];
                        subjects?: null | string[];
                        groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        roles?: null | string[];
                        workloads?: null | string[];
                        scopes?: null | string[];
                    };
                    targets?: {
                        any?: boolean;
                        models?: null | string[];
                        native_models?: null | string[];
                        providers?: null | string[];
                        surfaces?: null | string[];
                        protocols?: null | string[];
                        operations?: null | string[];
                        model_labels?: {
                            [key: string]: null | string[];
                        };
                        connections?: null | string[];
                        tools?: null | string[];
                        tool_sets?: null | string[];
                        skills?: null | string[];
                        agents?: null | string[];
                        access_points?: null | string[];
                    };
                    when?: string;
                    message?: string;
                    expires_at?: null | string;
                }[];
                expires_at?: null | string;
            };
        };
        /** AccessPolicyStackDecision */
        AccessPolicyStackDecision: {
            allowed: boolean;
            decision: string;
            requires_approval?: boolean;
            approval?: null | {
                ttl_seconds?: number;
                max_uses?: number;
                approver_roles?: null | string[];
                approver_groups?: null | {
                    source?: string;
                    id: string;
                }[];
                require_justification?: boolean;
            };
            approval_requirements?: null | {
                policy_id?: string;
                rule_id: string;
                scope: {
                    kind: string;
                    id?: string;
                };
                approval: null | {
                    ttl_seconds?: number;
                    max_uses?: number;
                    approver_roles?: null | string[];
                    approver_groups?: null | {
                        source?: string;
                        id: string;
                    }[];
                    require_justification?: boolean;
                };
            }[];
            class: string;
            reason: string;
            policy_id?: string;
            rule_id?: string;
            scope?: {
                kind: string;
                id?: string;
            };
            message?: string;
            error?: string;
            evaluated: number;
            matched?: null | {
                allowed: boolean;
                decision: string;
                requires_approval?: boolean;
                approval?: null | {
                    ttl_seconds?: number;
                    max_uses?: number;
                    approver_roles?: null | string[];
                    approver_groups?: null | {
                        source?: string;
                        id: string;
                    }[];
                    require_justification?: boolean;
                };
                approval_requirements?: null | {
                    policy_id?: string;
                    rule_id: string;
                    scope: {
                        kind: string;
                        id?: string;
                    };
                    approval: null | {
                        ttl_seconds?: number;
                        max_uses?: number;
                        approver_roles?: null | string[];
                        approver_groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        require_justification?: boolean;
                    };
                }[];
                class: string;
                reason: string;
                policy_id?: string;
                rule_id?: string;
                mode?: string;
                scope?: {
                    kind: string;
                    id?: string;
                };
                message?: string;
                error?: string;
            }[];
            audit_hits?: null | {
                allowed: boolean;
                decision: string;
                requires_approval?: boolean;
                approval?: null | {
                    ttl_seconds?: number;
                    max_uses?: number;
                    approver_roles?: null | string[];
                    approver_groups?: null | {
                        source?: string;
                        id: string;
                    }[];
                    require_justification?: boolean;
                };
                approval_requirements?: null | {
                    policy_id?: string;
                    rule_id: string;
                    scope: {
                        kind: string;
                        id?: string;
                    };
                    approval: null | {
                        ttl_seconds?: number;
                        max_uses?: number;
                        approver_roles?: null | string[];
                        approver_groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        require_justification?: boolean;
                    };
                }[];
                class: string;
                reason: string;
                policy_id?: string;
                rule_id?: string;
                mode?: string;
                scope?: {
                    kind: string;
                    id?: string;
                };
                message?: string;
                error?: string;
            }[];
        };
        /** AccessPolicyTestRequest */
        AccessPolicyTestRequest: {
            policy?: null | {
                id?: string;
                description?: string;
                scope: {
                    kind: string;
                    id?: string;
                };
                planes?: null | string[];
                mode: string;
                default_effect?: string;
                subjects?: null | {
                    any?: boolean;
                    principals?: null | string[];
                    subjects?: null | string[];
                    groups?: null | {
                        source?: string;
                        id: string;
                    }[];
                    roles?: null | string[];
                    workloads?: null | string[];
                    scopes?: null | string[];
                };
                rules?: null | {
                    id: string;
                    description?: string;
                    planes?: null | string[];
                    effect: string;
                    approval?: null | {
                        ttl_seconds?: number;
                        max_uses?: number;
                        approver_roles?: null | string[];
                        approver_groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        require_justification?: boolean;
                    };
                    subjects?: {
                        any?: boolean;
                        principals?: null | string[];
                        subjects?: null | string[];
                        groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        roles?: null | string[];
                        workloads?: null | string[];
                        scopes?: null | string[];
                    };
                    except?: null | {
                        any?: boolean;
                        principals?: null | string[];
                        subjects?: null | string[];
                        groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        roles?: null | string[];
                        workloads?: null | string[];
                        scopes?: null | string[];
                    };
                    targets?: {
                        any?: boolean;
                        models?: null | string[];
                        native_models?: null | string[];
                        providers?: null | string[];
                        surfaces?: null | string[];
                        protocols?: null | string[];
                        operations?: null | string[];
                        model_labels?: {
                            [key: string]: null | string[];
                        };
                        connections?: null | string[];
                        tools?: null | string[];
                        tool_sets?: null | string[];
                        skills?: null | string[];
                        agents?: null | string[];
                        access_points?: null | string[];
                    };
                    when?: string;
                    message?: string;
                    expires_at?: null | string;
                }[];
                expires_at?: null | string;
            };
            input: {
                plane: string;
                now?: string;
                caller: {
                    principal?: string;
                    subject?: string;
                    kind?: string;
                    workload?: string;
                    groups_known: boolean;
                    groups?: null | string[];
                    group_refs?: null | {
                        source?: string;
                        id: string;
                    }[];
                    roles?: null | string[];
                    scopes?: null | string[];
                    auth_method?: string;
                };
                access_point?: {
                    id?: string;
                    group_provider?: string;
                    labels?: {
                        [key: string]: string;
                    };
                };
                request?: {
                    tenant_id?: string;
                    method?: string;
                    path?: string;
                    protocol?: string;
                    operation?: string;
                    alias?: string;
                    client_kind?: string;
                    trace_id?: string;
                };
                model?: {
                    id?: string;
                    alias?: string;
                    native_model?: string;
                    provider?: string;
                    protocol?: string;
                    operation?: string;
                    surface_id?: string;
                    labels?: {
                        [key: string]: string;
                    };
                };
                surface?: {
                    id?: string;
                    provider?: string;
                    protocol?: string;
                    origin?: string;
                    location?: string;
                    publisher?: string;
                };
                tool?: {
                    connection_id?: string;
                    name?: string;
                    title?: string;
                    tool_set?: string;
                    annotations?: {
                        read_only_hint?: null | boolean;
                        destructive_hint?: null | boolean;
                        idempotent_hint?: null | boolean;
                        open_world_hint?: null | boolean;
                    };
                };
                args?: unknown;
                skill?: {
                    id?: string;
                    name?: string;
                    owner?: string;
                    tenant_id?: string;
                    visibility?: string;
                    scope?: string;
                    tags?: null | string[];
                    trust?: {
                        available: boolean;
                        verified: boolean;
                        tier?: string;
                        digest?: string;
                        attested: boolean;
                        quarantined: boolean;
                        has_metrics: boolean;
                        /** Format: int64 */
                        deduplicated_uses: number;
                        /** Format: int64 */
                        distinct_principals: number;
                        /** Format: int64 */
                        distinct_non_owner_principals: number;
                        score?: null | number;
                        trust_score?: null | number;
                        success_rate?: null | number;
                        wilson_lower_bound?: null | number;
                        /** Format: int64 */
                        distinct_groups?: null | number;
                    };
                };
                agent?: {
                    id?: string;
                    name?: string;
                    owner?: string;
                    tenant_id?: string;
                    visibility?: string;
                    protocol?: string;
                    skills?: null | string[];
                    trust?: {
                        available: boolean;
                        verified: boolean;
                        tier?: string;
                        digest?: string;
                        attested: boolean;
                        quarantined: boolean;
                        has_metrics: boolean;
                        /** Format: int64 */
                        deduplicated_uses: number;
                        /** Format: int64 */
                        distinct_principals: number;
                        /** Format: int64 */
                        distinct_non_owner_principals: number;
                        score?: null | number;
                        trust_score?: null | number;
                        success_rate?: null | number;
                        wilson_lower_bound?: null | number;
                        /** Format: int64 */
                        distinct_groups?: null | number;
                    };
                };
                memory?: {
                    namespace?: string;
                    key?: string;
                    operation?: string;
                    visibility?: string;
                    tags?: null | string[];
                };
                trust?: null | {
                    available: boolean;
                    verified: boolean;
                    tier?: string;
                    digest?: string;
                    attested: boolean;
                    quarantined: boolean;
                    has_metrics: boolean;
                    /** Format: int64 */
                    deduplicated_uses: number;
                    /** Format: int64 */
                    distinct_principals: number;
                    /** Format: int64 */
                    distinct_non_owner_principals: number;
                    score?: null | number;
                    trust_score?: null | number;
                    success_rate?: null | number;
                    wilson_lower_bound?: null | number;
                    /** Format: int64 */
                    distinct_groups?: null | number;
                };
            };
        };
        /** AgentBindingRequest */
        AgentBindingRequest: {
            preset: string;
            inputs: {
                [key: string]: string;
            };
            required_claims?: {
                [key: string]: string;
            };
            display_name?: string;
            disabled?: boolean;
            acknowledge_overlap?: boolean;
        };
        /** AgentIdentityPlan */
        AgentIdentityPlan: {
            binding: {
                client_id: string;
                id: string;
                preset: string;
            };
            cloud: string;
            issuer: string;
            audience: string;
            subject: string;
            steps: null | {
                title: string;
                description: string;
                language?: string;
                content?: string;
            }[];
            token_snippet: {
                title: string;
                description: string;
                language?: string;
                content?: string;
            };
            aiplex_steps: null | {
                title: string;
                description: string;
                language?: string;
                content?: string;
            }[];
            notes?: null | string[];
        };
        /** AgentIdentityPresetCatalog */
        AgentIdentityPresetCatalog: {
            presets: null | {
                id: string;
                display_name: string;
                cloud: string;
                description: string;
                inputs: null | {
                    name: string;
                    label: string;
                    description: string;
                    required: boolean;
                    example?: string;
                    enum?: null | string[];
                    default?: string;
                }[];
                subject_shape: string;
                issuer_shape: string;
                allows_required_claims: boolean;
                algorithms: null | string[];
                notes?: null | string[];
            }[];
            default_audience?: string;
            live_authentication: boolean;
        };
        /** AgentVerifyRequest */
        AgentVerifyRequest: {
            token: string;
            client_id?: string;
            binding_id?: string;
        };
        /** AgentVerifyResponse */
        AgentVerifyResponse: {
            valid: boolean;
            checks: null | {
                name: string;
                status: string;
                reason: string;
            }[];
            issuer?: string;
            subject?: string;
            audience?: null | string[];
            binding?: null | {
                client_id: string;
                id: string;
                preset: string;
            };
            actor_subject?: string;
            principal_id?: string;
            actor_id?: string;
            live_authentication: boolean;
        };
        /** AlertDeliveryResult */
        AlertDeliveryResult: {
            webhook_id: string;
            event_id: string;
            status_code: number;
            delivered: boolean;
            /** Format: int64 */
            duration_ms: number;
            error?: string;
        };
        /** AlertEventCatalog */
        AlertEventCatalog: {
            events: null | string[];
            event_types?: null | {
                type: string;
                severities: null | string[];
                description: string;
                details?: null | string[];
            }[];
            formats: null | string[];
        };
        AlertWebhookList: {
            webhooks: components["schemas"]["AlertWebhookRecord"][] | null;
        };
        /** AlertWebhookRecord */
        AlertWebhookRecord: {
            id: string;
            /** Format: uint64 */
            revision: number;
            spec: {
                id: string;
                display_name: string;
                enabled: boolean;
                format: string;
                url: string;
                signing_secret_ref?: string;
                events: null | string[];
                budget_ids?: null | string[];
                timeout_ms?: number;
            };
        };
        /** AlertWebhookSpec */
        AlertWebhookSpec: {
            id: string;
            display_name: string;
            enabled: boolean;
            format: string;
            url: string;
            signing_secret_ref?: string;
            events: null | string[];
            budget_ids?: null | string[];
            timeout_ms?: number;
        };
        /** ApprovalDecisionRequest */
        ApprovalDecisionRequest: {
            reason?: string;
        };
        /** ApprovalListResponse */
        ApprovalListResponse: {
            approvals: null | {
                id: string;
                tenant_id: string;
                canonical_uri: string;
                plane: string;
                resource_id?: string;
                action?: string;
                args_digest?: string;
                principal_id: string;
                actor_id?: string;
                access_point_id?: string;
                policy_id?: string;
                rule_id?: string;
                policy_context_hash?: string;
                approver_roles?: null | string[];
                approver_groups?: null | string[];
                approver_requirements?: null | {
                    policy_id?: string;
                    rule_id?: string;
                    approver_roles?: null | string[];
                    approver_groups?: null | string[];
                }[];
                require_justification?: boolean;
                justification?: string;
                status: string;
                created_at: string;
                expires_at: string;
                grant_ttl_seconds: number;
                grant_expires_at?: null | string;
                max_uses: number;
                use_count: number;
                decided_by?: string;
                decided_at?: null | string;
                decision_reason?: string;
                request_id?: string;
                /** Format: uint64 */
                revision?: number;
            }[];
        };
        /** ApprovalRequest */
        ApprovalRequest: {
            id: string;
            tenant_id: string;
            canonical_uri: string;
            plane: string;
            resource_id?: string;
            action?: string;
            args_digest?: string;
            principal_id: string;
            actor_id?: string;
            access_point_id?: string;
            policy_id?: string;
            rule_id?: string;
            policy_context_hash?: string;
            approver_roles?: null | string[];
            approver_groups?: null | string[];
            approver_requirements?: null | {
                policy_id?: string;
                rule_id?: string;
                approver_roles?: null | string[];
                approver_groups?: null | string[];
            }[];
            require_justification?: boolean;
            justification?: string;
            status: string;
            created_at: string;
            expires_at: string;
            grant_ttl_seconds: number;
            grant_expires_at?: null | string;
            max_uses: number;
            use_count: number;
            decided_by?: string;
            decided_at?: null | string;
            decision_reason?: string;
            request_id?: string;
            /** Format: uint64 */
            revision?: number;
        };
        /** AttestationListResponse */
        AttestationListResponse: {
            attestations: null | {
                id: string;
                tenant_id: string;
                run_id?: string;
                request_id?: string;
                access_point_id?: string;
                canonical_uri?: string;
                principal_id?: string;
                actor_id?: string;
                workspace: {
                    before_tree_hash?: string;
                    after_tree_hash?: string;
                    diff_digest?: string;
                    snapshot_id?: string;
                    parent_snapshot_id?: string;
                    changed_files?: null | number;
                    added_files?: null | number;
                    modified_files?: null | number;
                    deleted_files?: null | number;
                };
                sandbox: {
                    runtime: string;
                    isolation_level: string;
                    network_policy: string;
                    seccomp_enforced?: null | boolean;
                    read_only_base?: null | boolean;
                };
                runner_key_id?: string;
                runner_public_key_pem?: string;
                runner_signature?: string;
                signature_status: string;
                attestation_hash: string;
                created_at: string;
                /** Format: uint64 */
                revision: number;
            }[];
        };
        /** AuditCheckpoint */
        AuditCheckpoint: {
            tenant_id: string;
            key_id: string;
            algorithm: string;
            /** Format: uint64 */
            chain_seq: number;
            head_hash: string;
            public_key_pem: string;
            /** Format: uint64 */
            event_count: number;
            generated_at: string;
            signature: string;
        };
        /** AuditEvent */
        AuditEvent: {
            id: string;
            timestamp: string;
            tenant_id: string;
            principal_id: string;
            actor_id?: string;
            method: string;
            path: string;
            action: string;
            resource_kind: string;
            resource_id?: string;
            status_code: number;
            /** Format: int64 */
            duration_ms: number;
            request_id?: string;
            trace_id?: string;
            summary?: string;
            /** Format: uint64 */
            chain_seq?: number;
            prev_hash?: string;
            entry_hash?: string;
            canonical_uri?: string;
        };
        /** @description One NDJSON line from GET /api/v1/audit/export. Streams end with an AuditExportTrailer whose export_status is complete, truncated, or error. */
        AuditExportLine: components["schemas"]["AuditEvent"] | components["schemas"]["AuditExportTrailer"];
        /** AuditExportTrailer */
        AuditExportTrailer: {
            export_status: string;
            events: number;
            next_cursor?: string;
            error?: string;
            tenant_id?: string;
            /** Format: uint64 */
            first_seq?: number;
            /** Format: uint64 */
            last_seq?: number;
            /** Format: uint64 */
            chain_head_seq?: number;
            chain_head_hash?: string;
            key_id?: string;
            algorithm?: string;
            signature?: string;
            public_key_pem?: string;
        };
        /** AuditPage */
        AuditPage: {
            events: null | {
                id: string;
                timestamp: string;
                tenant_id: string;
                principal_id: string;
                actor_id?: string;
                method: string;
                path: string;
                action: string;
                resource_kind: string;
                resource_id?: string;
                status_code: number;
                /** Format: int64 */
                duration_ms: number;
                request_id?: string;
                trace_id?: string;
                summary?: string;
                /** Format: uint64 */
                chain_seq?: number;
                prev_hash?: string;
                entry_hash?: string;
                canonical_uri?: string;
            }[];
            next_cursor?: string;
            total?: number;
        };
        /** BindingView */
        BindingView: {
            id: string;
            client_id: string;
            preset: string;
            inputs: {
                [key: string]: string;
            };
            display_name?: string;
            disabled: boolean;
            issuer: string;
            jwks_url: string;
            audience: string;
            subject_claim: string;
            subject: string;
            required_claims?: {
                [key: string]: string;
            };
            extra_claims?: {
                [key: string]: string;
            };
            /** Format: uint64 */
            revision: number;
            principal_id: string;
            actor_id?: string;
            warnings?: null | string[];
        };
        BindingViewList: components["schemas"]["BindingView"][] | null;
        /** Budget */
        Budget: {
            id: string;
            /** @description At most 128 characters. */
            display_name?: string;
            parent?: string;
            limit?: {
                unit: string;
                currency?: string;
                amount: string;
            };
            window?: {
                kind: string;
                unit?: string;
                time_zone?: string;
                hours?: number;
                minutes?: number;
                anchor?: string;
                day_of_month?: number;
                weekday?: string;
                reset_hour?: null | number;
            };
            windows?: null | {
                id: string;
                limit: {
                    unit: string;
                    currency?: string;
                    amount: string;
                };
                window: {
                    kind: string;
                    unit?: string;
                    time_zone?: string;
                    hours?: number;
                    minutes?: number;
                    anchor?: string;
                    day_of_month?: number;
                    weekday?: string;
                    reset_hour?: null | number;
                };
            }[];
            members?: {
                groups?: null | {
                    source: string;
                    id: string;
                }[];
                principals?: null | string[];
                agents?: null | string[];
                client_registrations?: null | string[];
                access_points?: null | string[];
                projects?: null | string[];
                providers?: null | string[];
                surfaces?: null | string[];
                models?: null | string[];
                model_prefixes?: null | string[];
            };
            partition?: string;
            override_group?: string;
            counter_scope?: string;
            precedence?: number;
            on_unknown_cost?: string;
            metering_basis?: string;
            include_tool_calls?: boolean;
            include_agent_calls?: boolean;
            include_skill_calls?: boolean;
            thresholds?: null | number[];
            self_service_topup?: null | boolean;
            refusal_message?: string;
        };
        /** BudgetAdjustment */
        BudgetAdjustment: {
            id: string;
            target_kind: string;
            target_id: string;
            scope_key: string;
            principal_id?: string;
            entries: null | {
                id: string;
                mode: string;
                unit: string;
                currency?: string;
                amount: string;
                window_id?: string;
                model?: string;
                window_start?: null | string;
                expires_at?: null | string;
                reason?: string;
                granted_by?: string;
                created_at?: string;
            }[];
        };
        BudgetAdjustmentList: (components["schemas"]["BudgetAdjustmentRecord"][] | null) | components["schemas"]["BudgetAdjustmentPage"];
        /** @description Continue while next_cursor is present, including an empty records page. scanned counts backend work, not total matches. */
        BudgetAdjustmentPage: {
            next_cursor?: string;
            records: components["schemas"]["BudgetAdjustmentRecord"][] | null;
            scanned?: number;
        };
        /** BudgetAdjustmentRecord */
        BudgetAdjustmentRecord: {
            id: string;
            tenant_id?: string;
            kind?: string;
            /** Format: uint64 */
            revision: number;
            adjustment: {
                id: string;
                target_kind: string;
                target_id: string;
                scope_key: string;
                principal_id?: string;
                entries: null | {
                    id: string;
                    mode: string;
                    unit: string;
                    currency?: string;
                    amount: string;
                    window_id?: string;
                    model?: string;
                    window_start?: null | string;
                    expires_at?: null | string;
                    reason?: string;
                    granted_by?: string;
                    created_at?: string;
                }[];
            };
            spec: unknown;
        };
        BudgetList: (components["schemas"]["BudgetRecord"][] | null) | components["schemas"]["BudgetPage"];
        /** @description Continue while next_cursor is present, including an empty records page. scanned counts backend work, not total matches. */
        BudgetPage: {
            next_cursor?: string;
            records: components["schemas"]["BudgetRecord"][] | null;
            scanned?: number;
        };
        /** BudgetPreview */
        BudgetPreview: {
            hypothetical: boolean;
            plane: string;
            access_point?: string;
            project?: string;
            surface?: string;
            draws: null | {
                id: string;
                display_name?: string;
                parent?: string;
                direct: boolean;
                reasons?: null | string[];
                via_child?: string;
                unit: string;
                currency?: string;
                limit: string;
                window: {
                    kind: string;
                    unit?: string;
                    time_zone?: string;
                    hours?: number;
                    minutes?: number;
                    anchor?: string;
                    day_of_month?: number;
                    weekday?: string;
                    reset_hour?: null | number;
                };
                windows?: null | {
                    id: string;
                    limit: {
                        unit: string;
                        currency?: string;
                        amount: string;
                    };
                    window: {
                        kind: string;
                        unit?: string;
                        time_zone?: string;
                        hours?: number;
                        minutes?: number;
                        anchor?: string;
                        day_of_month?: number;
                        weekday?: string;
                        reset_hour?: null | number;
                    };
                }[];
                window_start?: null | string;
                window_end?: null | string;
                resolved_windows?: null | {
                    window_id?: string;
                    window_start: string;
                    window_end: string;
                    unit: string;
                    currency?: string;
                    limit: string;
                }[];
                partition?: string;
                override_group?: string;
                counter_scope?: string;
                precedence?: number;
                draft?: boolean;
                include_tool_calls?: boolean;
                include_agent_calls?: boolean;
                include_skill_calls?: boolean;
            }[];
            skipped: null | {
                id: string;
                reason: string;
            }[];
            superseded?: null | {
                id: string;
                display_name?: string;
                override_group: string;
                precedence: number;
                winner_id: string;
                winner_precedence: number;
                reasons?: null | string[];
            }[];
            override_groups?: null | {
                override_group: string;
                winner_id?: string;
                winner_precedence?: number;
                superseded?: null | {
                    id: string;
                    display_name?: string;
                    override_group: string;
                    precedence: number;
                    winner_id: string;
                    winner_precedence: number;
                    reasons?: null | string[];
                }[];
                conflict?: null | {
                    override_group: string;
                    precedence: number;
                    budget_ids: null | string[];
                    message: string;
                };
            }[];
            conflicts?: null | {
                override_group: string;
                precedence: number;
                budget_ids: null | string[];
                message: string;
            }[];
            draft?: null | {
                valid: boolean;
                field?: string;
                error?: string;
            };
            notes: null | string[];
        };
        /** BudgetPreviewRequest */
        BudgetPreviewRequest: {
            subject: {
                principal?: string;
                groups?: null | {
                    source: string;
                    id: string;
                }[];
                actor_groups?: null | {
                    source: string;
                    id: string;
                }[];
                agent?: string;
                client?: string;
            };
            access_point?: string;
            plane?: string;
            provider?: string;
            surface?: string;
            model?: string;
            draft?: null | {
                id: string;
                /** @description At most 128 characters. */
                display_name?: string;
                parent?: string;
                limit?: {
                    unit: string;
                    currency?: string;
                    amount: string;
                };
                window?: {
                    kind: string;
                    unit?: string;
                    time_zone?: string;
                    hours?: number;
                    minutes?: number;
                    anchor?: string;
                    day_of_month?: number;
                    weekday?: string;
                    reset_hour?: null | number;
                };
                windows?: null | {
                    id: string;
                    limit: {
                        unit: string;
                        currency?: string;
                        amount: string;
                    };
                    window: {
                        kind: string;
                        unit?: string;
                        time_zone?: string;
                        hours?: number;
                        minutes?: number;
                        anchor?: string;
                        day_of_month?: number;
                        weekday?: string;
                        reset_hour?: null | number;
                    };
                }[];
                members?: {
                    groups?: null | {
                        source: string;
                        id: string;
                    }[];
                    principals?: null | string[];
                    agents?: null | string[];
                    client_registrations?: null | string[];
                    access_points?: null | string[];
                    projects?: null | string[];
                    providers?: null | string[];
                    surfaces?: null | string[];
                    models?: null | string[];
                    model_prefixes?: null | string[];
                };
                partition?: string;
                override_group?: string;
                counter_scope?: string;
                precedence?: number;
                on_unknown_cost?: string;
                metering_basis?: string;
                include_tool_calls?: boolean;
                include_agent_calls?: boolean;
                include_skill_calls?: boolean;
                thresholds?: null | number[];
                self_service_topup?: null | boolean;
                refusal_message?: string;
            };
        };
        /** BudgetRecord */
        BudgetRecord: {
            tenant_id: string;
            kind: string;
            id: string;
            /** Format: uint64 */
            revision: number;
            spec: {
                id: string;
                /** @description At most 128 characters. */
                display_name?: string;
                parent?: string;
                limit?: {
                    unit: string;
                    currency?: string;
                    amount: string;
                };
                window?: {
                    kind: string;
                    unit?: string;
                    time_zone?: string;
                    hours?: number;
                    minutes?: number;
                    anchor?: string;
                    day_of_month?: number;
                    weekday?: string;
                    reset_hour?: null | number;
                };
                windows?: null | {
                    id: string;
                    limit: {
                        unit: string;
                        currency?: string;
                        amount: string;
                    };
                    window: {
                        kind: string;
                        unit?: string;
                        time_zone?: string;
                        hours?: number;
                        minutes?: number;
                        anchor?: string;
                        day_of_month?: number;
                        weekday?: string;
                        reset_hour?: null | number;
                    };
                }[];
                members?: {
                    groups?: null | {
                        source: string;
                        id: string;
                    }[];
                    principals?: null | string[];
                    agents?: null | string[];
                    client_registrations?: null | string[];
                    access_points?: null | string[];
                    projects?: null | string[];
                    providers?: null | string[];
                    surfaces?: null | string[];
                    models?: null | string[];
                    model_prefixes?: null | string[];
                };
                partition?: string;
                override_group?: string;
                counter_scope?: string;
                precedence?: number;
                on_unknown_cost?: string;
                metering_basis?: string;
                include_tool_calls?: boolean;
                include_agent_calls?: boolean;
                include_skill_calls?: boolean;
                thresholds?: null | number[];
                self_service_topup?: null | boolean;
                refusal_message?: string;
            };
        };
        /** BudgetStatus */
        BudgetStatus: {
            id: string;
            display_name?: string;
            parent?: string;
            unit: string;
            currency?: string;
            limit?: string;
            spent?: string;
            reserved?: string;
            remaining?: string;
            over_limit?: boolean;
            window: {
                start: string;
                end: string;
            };
            windows?: null | {
                id: string;
                limit: string;
                spent: string;
                reserved: string;
                remaining: string;
                over_limit?: boolean;
                window: {
                    start: string;
                    end: string;
                };
            }[];
            partition?: string;
            scope_key?: string;
            include_tool_calls?: boolean;
            include_agent_calls?: boolean;
            include_skill_calls?: boolean;
            override_group?: string;
            precedence?: number;
            /** Format: int64 */
            unknown_cost_requests?: null | number;
            /** Format: int64 */
            estimated_requests?: null | number;
            on_unknown_cost?: string;
            thresholds?: null | number[];
            threshold_events?: null | {
                percent: number;
                at: string;
                consumed: string;
            }[];
            children?: null | {
                id: string;
                display_name?: string;
                unit: string;
                currency?: string;
                limit: string;
                spent: string;
                reserved: string;
                remaining: string;
            }[];
            top_spenders?: null | {
                principal_id: string;
                display?: string;
                /** Format: int64 */
                requests: number;
                tokens?: {
                    [key: string]: number;
                };
                cost?: null | {
                    currency: string;
                    basis: string;
                    amount: string;
                    scale: number;
                    /** Format: int64 */
                    records: number;
                    exact?: string;
                    gross_amount?: string;
                    gross_exact?: string;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                    /** @description gross_amount as an exact decimal at scale (derived). */
                    gross_amount_decimal?: string;
                }[];
                /** Format: int64 */
                unknown_cost_records: number;
            }[];
            licensed_roster_id?: string;
            licensed_seats_total?: null | number;
            zero_usage_seats_total?: null | number;
            zero_usage_seats_truncated?: boolean;
            zero_usage_seats?: null | {
                principal_id: string;
                display_name?: string;
                email?: string;
                department?: string;
                tier?: string;
            }[];
            notes?: null | string[];
        };
        /** BudgetTopUpRequest */
        BudgetTopUpRequest: {
            scope_key: string;
            entry_id?: string;
            amount: string;
            unit?: string;
            currency?: string;
            model?: string;
            window_id?: string;
            window_start?: null | string;
            expires_at?: null | string;
            /** Format: int64 */
            expires_in_seconds?: number;
            reason?: string;
        };
        /** BulkAdjustmentRequest */
        BulkAdjustmentRequest: {
            idempotency_key: string;
            dry_run?: boolean;
            mode: string;
            unit: string;
            currency?: string;
            window_id?: string;
            model?: string;
            expires_at?: null | string;
            /** Format: int64 */
            expires_in_seconds?: null | number;
            reason?: string;
            items: null | {
                principal_id?: string;
                scope_key?: string;
                amount: string;
                entry_id?: string;
                /** Format: uint64 */
                expected_revision?: number;
            }[];
        };
        /** BulkAdjustmentResponse */
        BulkAdjustmentResponse: {
            id: string;
            budget_id: string;
            idempotency_key: string;
            request_sha256: string;
            dry_run?: boolean;
            replayed?: boolean;
            results_truncated?: boolean;
            created_by?: string;
            created_at: string;
            total: number;
            applied: number;
            failed: number;
            valid?: number;
            invalid?: number;
            results?: null | {
                row: number;
                scope_key: string;
                principal_id?: string;
                mode?: string;
                amount?: string;
                adjustment_id?: string;
                entry_id?: string;
                status: string;
                error?: string;
                /** Format: uint64 */
                revision?: number;
            }[];
        };
        /** BulkBudgetAdjustmentsReceipt */
        BulkBudgetAdjustmentsReceipt: {
            batch_id?: string;
            target_kind: string;
            target_id: string;
            mode: string;
            total: number;
            applied: number;
            skipped_idempotent: number;
            skipped_missing: number;
            chunks: number;
            chunk_size: number;
        };
        /** BulkBudgetAdjustmentsRequest */
        BulkBudgetAdjustmentsRequest: {
            batch_id?: string;
            mode: string;
            items: null | {
                scope_key: string;
                principal_id?: string;
                entries?: null | {
                    id: string;
                    mode: string;
                    unit: string;
                    currency?: string;
                    amount: string;
                    window_id?: string;
                    model?: string;
                    window_start?: null | string;
                    expires_at?: null | string;
                    reason?: string;
                    granted_by?: string;
                    created_at?: string;
                }[];
                entry_id?: string;
                amount?: string;
                unit?: string;
                currency?: string;
                model?: string;
                window_id?: string;
                window_start?: null | string;
                expires_at?: null | string;
                /** Format: int64 */
                expires_in_seconds?: number;
                reason?: string;
            }[];
        };
        /** BulkLicensedSeatsRequest */
        BulkLicensedSeatsRequest: {
            seats: null | {
                principal_id: string;
                display_name?: string;
                groups?: null | string[];
                license_tier?: string;
                active: boolean;
                updated_at?: string;
            }[];
        };
        /** BulkLicensedSeatsResponse */
        BulkLicensedSeatsResponse: {
            total: number;
            created: number;
            updated: number;
            failed: number;
            errors?: null | {
                index: number;
                seat_id?: string;
                error: string;
            }[];
        };
        /** CancelRunRequest */
        CancelRunRequest: {
            reason?: string;
        };
        /** CapabilityAvailability */
        CapabilityAvailability: {
            id: string;
            module: string;
            enabled: boolean;
            configured: boolean;
            ready: boolean;
            simulated: boolean;
            state: string;
            reason_code?: string;
            reason?: string;
        };
        /** CapabilityList */
        CapabilityList: {
            capabilities: null | {
                id: string;
                module: string;
                enabled: boolean;
                configured: boolean;
                ready: boolean;
                simulated: boolean;
                state: string;
                reason_code?: string;
                reason?: string;
            }[];
        };
        /** ContractDiscount */
        ContractDiscount: {
            id: string;
            display_name?: string;
            provider?: string;
            surface_id?: string;
            model_prefix?: string;
            effective_from: string;
            effective_to?: null | string;
            discount_pct: string;
            priority?: number;
        };
        ContractDiscountList: components["schemas"]["ContractDiscountRecord"][] | null;
        /** ContractDiscountRecord */
        ContractDiscountRecord: {
            tenant_id: string;
            kind: string;
            id: string;
            /** Format: uint64 */
            revision: number;
            spec: {
                id: string;
                display_name?: string;
                provider?: string;
                surface_id?: string;
                model_prefix?: string;
                effective_from: string;
                effective_to?: null | string;
                discount_pct: string;
                priority?: number;
            };
        };
        /** CreateAttestationRequest */
        CreateAttestationRequest: {
            id?: string;
            run_id?: string;
            request_id?: string;
            access_point_id?: string;
            canonical_uri?: string;
            workspace: {
                before_tree_hash?: string;
                after_tree_hash?: string;
                diff_digest?: string;
                snapshot_id?: string;
                parent_snapshot_id?: string;
                changed_files?: null | number;
                added_files?: null | number;
                modified_files?: null | number;
                deleted_files?: null | number;
            };
            sandbox: {
                runtime: string;
                isolation_level: string;
                network_policy: string;
                seccomp_enforced?: null | boolean;
                read_only_base?: null | boolean;
            };
            runner_key_id?: string;
            runner_public_key_pem?: string;
            runner_signature?: string;
        };
        /** CreateMemoryNamespaceRequest */
        CreateMemoryNamespaceRequest: {
            id: string;
            display_name?: string;
            description?: string;
            visibility?: string;
            owner?: {
                principal_id?: string;
                group?: string;
                agent_id?: string;
            };
            grants?: null | {
                id?: string;
                subject_kind: string;
                subject: string;
                verbs: null | string[];
                pinned_version?: string;
                pinned_digest?: string;
                min_trust_tier?: string;
                expires_at?: null | string;
                granted_by?: string;
                granted_at?: string;
            }[];
            max_entries?: number;
            max_value_bytes?: number;
            default_ttl_seconds?: number;
            max_ttl_seconds?: number;
            tags?: {
                [key: string]: string;
            };
            enable_hooks?: null | boolean;
        };
        /** CreateTopUpRequestBody */
        CreateTopUpRequestBody: {
            budget_id: string;
            window_id?: string;
            requested_amount: string;
            justification: string;
            survey_responses?: {
                [key: string]: string;
            };
        };
        /** CurrentTenantResponse */
        CurrentTenantResponse: {
            tenant: {
                id: string;
                /** Format: uint64 */
                revision: number;
                registered: boolean;
                is_home: boolean;
                spec: {
                    id: string;
                    display_name: string;
                    description?: string;
                    status: string;
                    isolation_tier: string;
                    allowed_domains?: null | string[];
                    default_budget_usd?: string;
                    contact_email?: string;
                    self_service_topup_url?: string;
                    tags?: {
                        [key: string]: string;
                    };
                    created_at?: string;
                    updated_at?: string;
                };
                counts: {
                    access_points: number;
                    access_policies: number;
                    budgets: number;
                    model_surfaces: number;
                    tool_connections: number;
                    agent_connections: number;
                    hook_policies: number;
                    alert_webhooks: number;
                };
                usage_24h?: null | {
                    /** Format: int64 */
                    requests: number;
                    /** Format: int64 */
                    denied: number;
                    /** Format: int64 */
                    errors: number;
                    /** Format: int64 */
                    unknown_cost_records: number;
                    cost_totals: null | {
                        currency: string;
                        basis: string;
                        amount: string;
                        scale: number;
                        /** Format: int64 */
                        records: number;
                        exact?: string;
                        gross_amount?: string;
                        gross_exact?: string;
                        /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                        amount_decimal?: string;
                        /** @description gross_amount as an exact decimal at scale (derived). */
                        gross_amount_decimal?: string;
                    }[];
                };
            };
            tenancy_mode: string;
            home_tenant?: string;
        };
        /** DashboardStats */
        DashboardStats: {
            total_instances: number;
            running_instances: number;
            registered_agents: number;
            active_planes: number;
            mcplex_instances: number;
            a2aplex_instances: number;
            llmplex_instances: number;
            skillsplex_instances: number;
            daily_cost_usd: null | number;
            daily_cost: null | {
                currency: string;
                basis: string;
                amount: string;
                scale: number;
                /** Format: int64 */
                records: number;
                exact?: string;
                gross_amount?: string;
                gross_exact?: string;
                /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                amount_decimal?: string;
                /** @description gross_amount as an exact decimal at scale (derived). */
                gross_amount_decimal?: string;
            }[];
            /** Format: int64 */
            daily_tokens: null | number;
            /** Format: int64 */
            daily_requests: null | number;
            daily_usage_truncated?: boolean;
            /** Format: int64 */
            daily_unknown_cost_records: number;
            /** Format: int64 */
            daily_unknown_usage_records: number;
            usage_source: string;
            /** Format: int64 */
            tool_calls_24h: null | number;
            /** Format: int64 */
            delegations_recorded_total: number;
            /** Format: int64 */
            a2a_delegations_24h: number;
            /** Format: int64 */
            policy_denials_24h: number;
        };
        /** DecideTopUpRequestBody */
        DecideTopUpRequestBody: {
            decision: string;
            approved_amount?: string;
            note?: string;
        };
        /** Delegation */
        Delegation: {
            reported_by?: string;
            reported_at: string;
            updated_by?: string;
            updated_at?: null | string;
            id: string;
            caller_agent_id: string;
            callee_agent_id: string;
            caller_instance_id: string;
            callee_instance_id: string;
            task_type: string;
            status: string;
            user_id: string;
            started_at: string;
            completed_at?: null | string;
            /** Format: int64 */
            duration_ms?: number;
            error?: string;
            parent_id?: string;
            trace_id?: string;
            span_id?: string;
            parent_span_id?: string;
        };
        /** DelegationChain */
        DelegationChain: {
            root: {
                reported_by?: string;
                reported_at: string;
                updated_by?: string;
                updated_at?: null | string;
                id: string;
                caller_agent_id: string;
                callee_agent_id: string;
                caller_instance_id: string;
                callee_instance_id: string;
                task_type: string;
                status: string;
                user_id: string;
                started_at: string;
                completed_at?: null | string;
                /** Format: int64 */
                duration_ms?: number;
                error?: string;
                parent_id?: string;
                trace_id?: string;
                span_id?: string;
                parent_span_id?: string;
            };
            children?: null | {
                reported_by?: string;
                reported_at: string;
                updated_by?: string;
                updated_at?: null | string;
                id: string;
                caller_agent_id: string;
                callee_agent_id: string;
                caller_instance_id: string;
                callee_instance_id: string;
                task_type: string;
                status: string;
                user_id: string;
                started_at: string;
                completed_at?: null | string;
                /** Format: int64 */
                duration_ms?: number;
                error?: string;
                parent_id?: string;
                trace_id?: string;
                span_id?: string;
                parent_span_id?: string;
            }[];
            depth: number;
            /** Format: int64 */
            total_duration_ms: number;
        };
        /** DelegationsPage */
        DelegationsPage: {
            delegations: null | {
                reported_by?: string;
                reported_at: string;
                updated_by?: string;
                updated_at?: null | string;
                completed_at?: null | string;
                error?: string;
                trace_id?: string;
                span_id?: string;
                parent_span_id?: string;
                id: string;
                caller_agent_id: string;
                callee_agent_id: string;
                caller_instance_id: string;
                callee_instance_id: string;
                task_type: string;
                status: string;
                user_id: string;
                started_at: string;
                /** Format: int64 */
                duration_ms?: number;
                parent_id?: string;
            }[];
            next_cursor?: string;
        };
        /** EgressEvaluateRequest */
        EgressEvaluateRequest: {
            require_baic_token_budget?: boolean;
            proxy_id: string;
            destination_host: string;
            destination_path: string;
            method: string;
            wire_format: string;
            access_point_id?: string;
            model?: string;
            body?: unknown;
        };
        /** EgressEvaluateResponse */
        EgressEvaluateResponse: {
            baic_token_budget?: boolean;
            decision: string;
            reservation_id?: string;
            code?: string;
            message?: string;
            policy_id?: string;
            policy_rule?: string;
            audit_policy_rules?: null | string[];
            hook_decision?: string;
            budget_ids?: null | string[];
            /** Format: int64 */
            retry_after_seconds?: number;
            observed_model?: string;
            observed_provider?: string;
            usage_unknown_hint?: boolean;
            transformed_body?: unknown;
            elevation_id?: string;
            www_authenticate?: string;
            self_service_top_up_url?: string;
            budget_id?: string;
            remaining?: string;
            reservation?: string;
        };
        /** EgressSettleRequest */
        EgressSettleRequest: {
            reservation_id: string;
            http_status: number;
            aborted?: boolean;
            /** Format: int64 */
            latency_ms?: number;
            response_content_type?: string;
            response_body?: unknown;
            response_text?: string;
            observed_usage?: null | {
                /** Format: int64 */
                input_tokens?: null | number;
                /** Format: int64 */
                output_tokens?: null | number;
                /** Format: int64 */
                cached_tokens?: null | number;
                /** Format: int64 */
                cache_write_tokens?: null | number;
                /** Format: int64 */
                thought_tokens?: null | number;
                /** Format: int64 */
                total_tokens?: null | number;
                usage_unknown?: boolean;
            };
        };
        /** EgressSettleResponse */
        EgressSettleResponse: {
            settled: boolean;
            decision?: string;
            ledger_record_id?: string;
            hook_decision?: string;
            unknown_exposure?: boolean;
            code?: string;
            message?: string;
            transformed_body?: unknown;
            transformed_text?: string;
        };
        /** EnvoyLiteBundle */
        EnvoyLiteBundle: {
            name: string;
            mode: string;
            artifacts: null | {
                path: string;
                format: string;
                description: string;
                content: string;
            }[];
            notes: null | string[];
        };
        /** EnvoyLiteRequest */
        EnvoyLiteRequest: {
            name: string;
            mode: string;
            listen_port?: number;
            admin_port?: number;
            aiplex_upstream: string;
            authz_mode?: string;
            authz_upstream?: string;
            enable_iap: boolean;
            iap_audience?: string;
            enable_otlp: boolean;
            otlp_endpoint?: string;
            access_point_id?: string;
            namespace?: string;
            gateway_class_name?: string;
            require_access_point?: boolean;
            allow_egress_callout?: boolean;
            browser_origins?: null | string[];
            external_processing?: null | {
                upstream: string;
                timeout_ms?: number;
                max_body_bytes?: number;
                response_mode?: string;
            };
            egress_proxy?: null | {
                downstream_mtls?: boolean;
                ext_proc_upstream: string;
                ext_authz_upstream?: string;
                timeout_ms?: number;
                max_request_body_bytes?: number;
                stream_idle_timeout_seconds?: number;
                exempt_auth_hosts?: null | string[];
                governed_hosts?: null | string[];
                upstream_overrides?: {
                    [key: string]: string;
                };
                identity_header?: string;
                metadata_namespaces?: null | string[];
            };
            limits?: null | {
                /** Format: int64 */
                max_heap_bytes?: number;
                /** Format: int64 */
                max_downstream_connections?: number;
            };
        };
        /** ExecutionEvent */
        ExecutionEvent: {
            run_id: string;
            /** Format: int64 */
            seq: number;
            tenant_id: string;
            agent_id: string;
            plane: string;
            actor: string;
            subject: string;
            aiplex_instance_id?: string;
            kind: string;
            scope?: string;
            tool?: string;
            timestamp: string;
            payload_json?: string;
        };
        ExecutionEventList: {
            events: components["schemas"]["ExecutionEvent"][] | null;
        };
        /** ExecutionRun */
        ExecutionRun: {
            run_id: string;
            tenant_id: string;
            agent_id: string;
            plane: string;
            actor: string;
            subject: string;
            aiplex_instance_id?: string;
            status: string;
            started_at: string;
            ended_at?: null | string;
            /** Format: int64 */
            decisions_count: number;
            /** Format: int64 */
            effects_count: number;
            /** Format: int64 */
            unknown_effects: number;
            /** Format: int64 */
            obligations: number;
            /** Format: int64 */
            policy_violations: number;
            budget_usd_charged: number;
            budget_charged: null | {
                basis: string;
                currency?: string;
                amount?: string;
                scale: number;
                exact?: string;
                price_id?: string;
                backfilled_at?: null | string;
                gross_amount?: string;
                gross_exact?: string;
                /** Format: int64 */
                discount_basis_points?: number;
                discount_id?: string;
                /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                amount_decimal?: string;
                /** @description gross_amount as an exact decimal at scale (derived). */
                gross_amount_decimal?: string;
            };
            compacted: boolean;
            compacted_at?: null | string;
            retained_until?: null | string;
        };
        /** FleetDecisionRequest */
        FleetDecisionRequest: {
            action: string;
            reason: string;
            override_gate?: boolean;
        };
        /** FleetDecisionResult */
        FleetDecisionResult: {
            decision: {
                action: string;
                from_state?: string;
                to_state: string;
                from_stage: number;
                to_stage: number;
                /** Format: uint64 */
                from_revision: number;
                principal_id: string;
                actor_id?: string;
                at: string;
                reason: string;
                gate_overridden?: boolean;
                gate?: null | {
                    met: boolean;
                    rings: null | {
                        ring: string;
                        targeted: boolean;
                        gate?: null | {
                            min_verified_percent: number;
                            min_verified_devices: number;
                            max_failed_devices: number;
                        };
                        gate_met?: null | boolean;
                        counts: {
                            devices: number;
                            verified: number;
                            pending: number;
                            conflict: number;
                            failed: number;
                            stale: number;
                            offline: number;
                            unknown: number;
                            files_reported: number;
                        };
                    }[];
                };
            };
            /** Format: uint64 */
            revision: number;
            rollout: {
                id: string;
                display_name?: string;
                access_point: string;
                bundles: null | {
                    os: string;
                    digest: string;
                    previous_digest?: string;
                }[];
                rings: null | string[];
                required_evidence: null | string[];
                freshness: {
                    /** Format: int64 */
                    stale_after_seconds: number;
                    /** Format: int64 */
                    offline_after_seconds: number;
                };
                content_policy?: null | {
                    hook: string;
                    /** Format: uint64 */
                    policy_revision: number;
                    phase: string;
                    rule: string;
                };
                status?: null | {
                    state: string;
                    stage: number;
                    decisions: null | {
                        action: string;
                        from_state?: string;
                        to_state: string;
                        from_stage: number;
                        to_stage: number;
                        /** Format: uint64 */
                        from_revision: number;
                        principal_id: string;
                        actor_id?: string;
                        at: string;
                        reason: string;
                        gate_overridden?: boolean;
                        gate?: null | {
                            met: boolean;
                            rings: null | {
                                ring: string;
                                targeted: boolean;
                                gate?: null | {
                                    min_verified_percent: number;
                                    min_verified_devices: number;
                                    max_failed_devices: number;
                                };
                                gate_met?: null | boolean;
                                counts: {
                                    devices: number;
                                    verified: number;
                                    pending: number;
                                    conflict: number;
                                    failed: number;
                                    stale: number;
                                    offline: number;
                                    unknown: number;
                                    files_reported: number;
                                };
                            }[];
                        };
                    }[];
                };
            };
            notices?: null | string[];
        };
        /** FleetDevice */
        FleetDevice: {
            id: string;
            principal_id: string;
            agent: string;
            binding: string;
            enrollment_id: string;
            ring: string;
            os: string;
            enrolled_at: string;
            enrolled_by: string;
        };
        /** FleetDeviceDetail */
        FleetDeviceDetail: {
            device: {
                tenant_id: string;
                kind: string;
                id: string;
                /** Format: uint64 */
                revision: number;
                spec: {
                    id: string;
                    principal_id: string;
                    agent: string;
                    binding: string;
                    enrollment_id: string;
                    ring: string;
                    os: string;
                    enrolled_at: string;
                    enrolled_by: string;
                };
            };
            rollout_id?: string;
            report: {
                device_id: string;
                ring: string;
                os: string;
                targeted: boolean;
                expected_digest?: string;
                state: string;
                reason?: string;
                last_seen_at?: null | string;
                evidence: null | {
                    kind: string;
                    required: boolean;
                    state: string;
                    outcome?: string;
                    reason?: string;
                    observed_at?: null | string;
                    verification?: string;
                    digest?: string;
                    request_id?: string;
                    record_id?: string;
                    harness?: string;
                    principal_id?: string;
                    provider?: string;
                    claim?: string;
                    hook?: string;
                }[];
                next_action?: string;
                baseline_digest?: string;
            };
        };
        FleetDeviceList: (components["schemas"]["FleetDeviceRecord"][] | null) | components["schemas"]["FleetDevicePage"];
        /** @description Continue while next_cursor is present, including an empty records page. scanned counts backend work, not total matches. */
        FleetDevicePage: {
            next_cursor?: string;
            records: components["schemas"]["FleetDeviceRecord"][] | null;
            scanned?: number;
        };
        /** FleetDeviceRecord */
        FleetDeviceRecord: {
            tenant_id: string;
            kind: string;
            id: string;
            /** Format: uint64 */
            revision: number;
            spec: {
                id: string;
                principal_id: string;
                agent: string;
                binding: string;
                enrollment_id: string;
                ring: string;
                os: string;
                enrolled_at: string;
                enrolled_by: string;
            };
        };
        /** FleetDeviceUpdate */
        FleetDeviceUpdate: {
            ring: string;
            os: string;
        };
        /** FleetEnrollRequest */
        FleetEnrollRequest: {
            agent: string;
            binding: string;
            ring: string;
            os: string;
        };
        /** FleetReceipt */
        FleetReceipt: {
            receipt_id: string;
            kind: string;
            observed_at: string;
            device_id?: string;
            presence_code?: string;
            files?: null | {
                stage: string;
                digest: string;
                previous_digest?: string;
                decisions: null | {
                    path: string;
                    action: string;
                }[];
                reason?: string;
            };
            sign_in?: null | {
                named_context_matches: boolean;
                active_context_matches: boolean;
                url_source: string;
            };
            inference?: null | {
                request_id: string;
                harness?: string;
            };
            content_policy?: null | {
                request_id: string;
                harness?: string;
            };
            network?: null | {
                provider: string;
                outcome: string;
                reason?: string;
            };
        };
        /** FleetReceiptResult */
        FleetReceiptResult: {
            device_id: string;
            kind: string;
            applied: boolean;
            replayed: boolean;
            outcome: string;
            reason?: string;
            claim?: string;
            hook?: string;
            presence_code?: string;
            presence_expires_at?: null | string;
        };
        /** FleetRing */
        FleetRing: {
            id: string;
            display_name?: string;
            description?: string;
            gate: {
                min_verified_percent: number;
                min_verified_devices: number;
                max_failed_devices: number;
            };
            retired?: boolean;
        };
        FleetRingList: (components["schemas"]["FleetRingRecord"][] | null) | components["schemas"]["FleetRingPage"];
        /** @description Continue while next_cursor is present, including an empty records page. scanned counts backend work, not total matches. */
        FleetRingPage: {
            next_cursor?: string;
            records: components["schemas"]["FleetRingRecord"][] | null;
            scanned?: number;
        };
        /** FleetRingRecord */
        FleetRingRecord: {
            tenant_id: string;
            kind: string;
            id: string;
            /** Format: uint64 */
            revision: number;
            spec: {
                id: string;
                display_name?: string;
                description?: string;
                gate: {
                    min_verified_percent: number;
                    min_verified_devices: number;
                    max_failed_devices: number;
                };
                retired?: boolean;
            };
        };
        /** FleetRollout */
        FleetRollout: {
            id: string;
            display_name?: string;
            access_point: string;
            bundles: null | {
                os: string;
                digest: string;
                previous_digest?: string;
            }[];
            rings: null | string[];
            required_evidence: null | string[];
            freshness: {
                /** Format: int64 */
                stale_after_seconds: number;
                /** Format: int64 */
                offline_after_seconds: number;
            };
            content_policy?: null | {
                hook: string;
                /** Format: uint64 */
                policy_revision: number;
                phase: string;
                rule: string;
            };
            status?: null | {
                state: string;
                stage: number;
                decisions: null | {
                    action: string;
                    from_state?: string;
                    to_state: string;
                    from_stage: number;
                    to_stage: number;
                    /** Format: uint64 */
                    from_revision: number;
                    principal_id: string;
                    actor_id?: string;
                    at: string;
                    reason: string;
                    gate_overridden?: boolean;
                    gate?: null | {
                        met: boolean;
                        rings: null | {
                            ring: string;
                            targeted: boolean;
                            gate?: null | {
                                min_verified_percent: number;
                                min_verified_devices: number;
                                max_failed_devices: number;
                            };
                            gate_met?: null | boolean;
                            counts: {
                                devices: number;
                                verified: number;
                                pending: number;
                                conflict: number;
                                failed: number;
                                stale: number;
                                offline: number;
                                unknown: number;
                                files_reported: number;
                            };
                        }[];
                    };
                }[];
            };
        };
        FleetRolloutList: (components["schemas"]["FleetRolloutRecord"][] | null) | components["schemas"]["FleetRolloutPage"];
        /** @description Continue while next_cursor is present, including an empty records page. scanned counts backend work, not total matches. */
        FleetRolloutPage: {
            next_cursor?: string;
            records: components["schemas"]["FleetRolloutRecord"][] | null;
            scanned?: number;
        };
        /** FleetRolloutRecord */
        FleetRolloutRecord: {
            tenant_id: string;
            kind: string;
            id: string;
            /** Format: uint64 */
            revision: number;
            spec: {
                id: string;
                display_name?: string;
                access_point: string;
                bundles: null | {
                    os: string;
                    digest: string;
                    previous_digest?: string;
                }[];
                rings: null | string[];
                required_evidence: null | string[];
                freshness: {
                    /** Format: int64 */
                    stale_after_seconds: number;
                    /** Format: int64 */
                    offline_after_seconds: number;
                };
                content_policy?: null | {
                    hook: string;
                    /** Format: uint64 */
                    policy_revision: number;
                    phase: string;
                    rule: string;
                };
                status?: null | {
                    state: string;
                    stage: number;
                    decisions: null | {
                        action: string;
                        from_state?: string;
                        to_state: string;
                        from_stage: number;
                        to_stage: number;
                        /** Format: uint64 */
                        from_revision: number;
                        principal_id: string;
                        actor_id?: string;
                        at: string;
                        reason: string;
                        gate_overridden?: boolean;
                        gate?: null | {
                            met: boolean;
                            rings: null | {
                                ring: string;
                                targeted: boolean;
                                gate?: null | {
                                    min_verified_percent: number;
                                    min_verified_devices: number;
                                    max_failed_devices: number;
                                };
                                gate_met?: null | boolean;
                                counts: {
                                    devices: number;
                                    verified: number;
                                    pending: number;
                                    conflict: number;
                                    failed: number;
                                    stale: number;
                                    offline: number;
                                    unknown: number;
                                    files_reported: number;
                                };
                            }[];
                        };
                    }[];
                };
            };
        };
        /** FleetRolloutReport */
        FleetRolloutReport: {
            rollout_id: string;
            /** Format: uint64 */
            revision: number;
            state: string;
            stage: number;
            access_point: string;
            generated_at: string;
            rings: null | {
                ring: string;
                targeted: boolean;
                gate?: null | {
                    min_verified_percent: number;
                    min_verified_devices: number;
                    max_failed_devices: number;
                };
                gate_met?: null | boolean;
                counts: {
                    devices: number;
                    verified: number;
                    pending: number;
                    conflict: number;
                    failed: number;
                    stale: number;
                    offline: number;
                    unknown: number;
                    files_reported: number;
                };
            }[];
            devices: null | {
                device_id: string;
                ring: string;
                os: string;
                targeted: boolean;
                expected_digest?: string;
                state: string;
                reason?: string;
                last_seen_at?: null | string;
                evidence: null | {
                    kind: string;
                    required: boolean;
                    state: string;
                    outcome?: string;
                    reason?: string;
                    observed_at?: null | string;
                    verification?: string;
                    digest?: string;
                    request_id?: string;
                    record_id?: string;
                    harness?: string;
                    principal_id?: string;
                    provider?: string;
                    claim?: string;
                    hook?: string;
                }[];
                next_action?: string;
                baseline_digest?: string;
            }[];
            truncated: boolean;
            notices?: null | string[];
        };
        /** GatewayAgentCard */
        GatewayAgentCard: {
            name: string;
            description?: string;
            url: string;
            version: string;
            capabilities: {
                streaming: boolean;
            };
            skills: null | {
                id: string;
                name: string;
                description?: string;
                tags?: null | string[];
            }[];
            defaultInputModes?: null | string[];
            defaultOutputModes?: null | string[];
        };
        /** InspectionCoverage */
        InspectionCoverage: {
            version: string;
            adapter: string;
            wires: null | {
                wire: string;
                request: string;
                response: string;
                stream: string;
            }[];
        };
        /** InspectionPreview */
        InspectionPreview: {
            plane: string;
            access_point?: string;
            /** Format: uint64 */
            access_point_revision?: number;
            surfaces?: null | string[];
            connection?: string;
            streaming: string;
            non_text: string;
            hooks: null | {
                name: string;
                type: string;
                /** Format: uint64 */
                policy_revision: number;
                scope: {
                    kind: string;
                    id?: string;
                };
                phases: null | string[];
                on_uninspectable: string;
                fail_open: boolean;
            }[];
            shadow_hooks?: null | {
                name: string;
                type: string;
                /** Format: uint64 */
                policy_revision: number;
                scope: {
                    kind: string;
                    id?: string;
                };
                phases: null | string[];
                on_uninspectable: string;
                fail_open: boolean;
            }[];
        };
        /** InvalidateRequest */
        InvalidateRequest: {
            subject: string;
        };
        /** InvalidateResponse */
        InvalidateResponse: {
            principal_id: string;
            not_before: string;
            scope: string;
        };
        /** LicensedRosterDeleteReceipt */
        LicensedRosterDeleteReceipt: {
            roster_id: string;
            deleted: number;
            chunks: number;
        };
        /** LicensedRosterList */
        LicensedRosterList: {
            roster_id: string;
            items: null | {
                roster_id: string;
                principal_id: string;
                display_name?: string;
                email?: string;
                department?: string;
                tier?: string;
                status?: string;
                effective_from?: null | string;
                effective_until?: null | string;
                updated_at?: string;
            }[];
            next_cursor?: string;
            total_returned: number;
        };
        /** LicensedRosterSeat */
        LicensedRosterSeat: {
            roster_id: string;
            principal_id: string;
            display_name?: string;
            email?: string;
            department?: string;
            tier?: string;
            status?: string;
            effective_from?: null | string;
            effective_until?: null | string;
            updated_at?: string;
        };
        /** LicensedRosterSyncReceipt */
        LicensedRosterSyncReceipt: {
            roster_id: string;
            mode: string;
            received: number;
            upserted: number;
            deleted: number;
            active_seats: number;
            chunks: number;
            chunk_size: number;
        };
        /** LicensedRosterSyncRequest */
        LicensedRosterSyncRequest: {
            roster_id?: string;
            mode?: string;
            seats: null | {
                roster_id: string;
                principal_id: string;
                display_name?: string;
                email?: string;
                department?: string;
                tier?: string;
                status?: string;
                effective_from?: null | string;
                effective_until?: null | string;
                updated_at?: string;
            }[];
        };
        /** LicensedSeat */
        LicensedSeat: {
            principal_id: string;
            display_name?: string;
            groups?: null | string[];
            license_tier?: string;
            active: boolean;
            updated_at?: string;
        };
        LicensedSeatList: components["schemas"]["LicensedSeatRecord"][] | null;
        /** LicensedSeatRecord */
        LicensedSeatRecord: {
            tenant_id: string;
            kind: string;
            id: string;
            /** Format: uint64 */
            revision: number;
            spec: {
                principal_id: string;
                display_name?: string;
                groups?: null | string[];
                license_tier?: string;
                active: boolean;
                updated_at?: string;
            };
        };
        /** LoginDiscovery */
        LoginDiscovery: {
            tenant: string;
            hydra_enabled: boolean;
            device_endpoint?: string;
            providers: null | {
                provider_id: string;
                display_name?: string;
                preset: string;
                shape: string;
                issuer: string;
                authorization_endpoint: string;
                token_endpoint: string;
                device_authorization_endpoint?: string;
                client_id: string;
                scopes?: null | string[];
                token_use: string;
                pkce_required: boolean;
                hosted_domain?: string;
            }[];
        };
        /** MDMBundle */
        MDMBundle: {
            access_point_id: string;
            mdm_target: string;
            os: string;
            clients: null | string[];
            artifacts: null | {
                path: string;
                target_path?: string;
                format: string;
                description: string;
                content: string;
            }[];
            warnings: null | string[];
            next_steps: null | string[];
        };
        /** MDMCatalog */
        MDMCatalog: {
            mdm_targets: null | {
                id: string;
                label: string;
                description: string;
            }[];
            oses: null | {
                id: string;
                label: string;
                description: string;
            }[];
            clients: null | {
                id: string;
                label: string;
                description: string;
            }[];
        };
        /** MDMRenderRequest */
        MDMRenderRequest: {
            previous_enrollment?: null | {
                version: string;
                os: string;
                files: null | {
                    path: string;
                    content: string;
                }[];
            };
            browser_policy?: null | {
                allowed_workspace_domains?: null | string[];
                proxy_pac_url?: string;
                block_unmanaged_antigravity_web?: boolean;
                extension_id?: string;
                extension_update_url?: string;
                egress_callout_url?: string;
                managed_origins?: null | string[];
            };
            model_tiers?: null | {
                flash_lite?: string;
            };
            access_point_id: string;
            base_url: string;
            context_name?: string;
            organization?: string;
            mdm_target: string;
            os: string;
            clients: null | string[];
            default_model?: string;
            group?: string;
            group_source?: string;
            allowed_models?: null | string[];
            model_discovery?: string;
            pinned_client_models?: null | string[];
            token_proxy_addr?: string;
            guardrails: {
                disable_bypass_permissions: boolean;
                managed_permissions_only: boolean;
                managed_hooks_only: boolean;
                managed_mcp_servers_only: boolean;
                enable_telemetry: boolean;
                include_token_proxy_daemon: boolean;
            };
        };
        /** MarketplaceAnalyticsReport */
        MarketplaceAnalyticsReport: {
            rows: null | {
                plane: string;
                resource_kind: string;
                resource_id: string;
                version?: string;
                digest?: string;
                /** Format: int64 */
                invocations: number;
                /** Format: int64 */
                ok_count: number;
                /** Format: int64 */
                error_count: number;
                /** Format: int64 */
                denied_count: number;
                /** Format: int64 */
                reported_count?: null | number;
                /** Format: int64 */
                reported_unique_principals?: null | number;
                success_rate?: null | number;
                /** Format: int64 */
                unique_principals: number;
                /** Format: int64 */
                unique_groups: number;
                /** Format: int64 */
                latency_p50_ms?: null | number;
                /** Format: int64 */
                latency_p95_ms?: null | number;
                currency?: string;
                total_cost_minor?: null | string;
                known_cost_minor?: null | string;
                cost?: null | {
                    currency: string;
                    basis: string;
                    amount: string;
                    scale: number;
                    /** Format: int64 */
                    records: number;
                    exact?: string;
                    gross_amount?: string;
                    gross_exact?: string;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                    /** @description gross_amount as an exact decimal at scale (derived). */
                    gross_amount_decimal?: string;
                }[];
                /** Format: int64 */
                unknown_cost_count: number;
                activations?: null | {
                    /** Format: int64 */
                    reported_activations: number;
                    /** Format: int64 */
                    corroborated_activations: number;
                    /** Format: int64 */
                    corroborated_traces: number;
                    /** Format: int64 */
                    corroborated_principals: number;
                    /** Format: int64 */
                    trigger_explicit: number;
                    /** Format: int64 */
                    trigger_proactive: number;
                    /** Format: int64 */
                    trigger_nested: number;
                    /** Format: int64 */
                    trigger_unknown: number;
                    /** Format: int64 */
                    corroborated_explicit: number;
                    /** Format: int64 */
                    corroborated_proactive: number;
                    /** Format: int64 */
                    corroborated_nested: number;
                    /** Format: int64 */
                    corroborated_trigger_unknown: number;
                    /** Format: int64 */
                    plugin_installed_count?: number;
                    /** Format: int64 */
                    plugin_loaded_count?: number;
                    /** Format: int64 */
                    redacted_count?: number;
                    /** Format: int64 */
                    managed_llm_records?: number;
                    managed_tokens?: {
                        [key: string]: number;
                    };
                    managed_tokens_unknown?: {
                        [key: string]: number;
                    };
                    managed_cache_hit_ratio?: null | number;
                    /** Format: int64 */
                    managed_uncached_input_tokens?: null | number;
                    managed_cost?: null | {
                        currency: string;
                        basis: string;
                        amount: string;
                        scale: number;
                        /** Format: int64 */
                        records: number;
                        exact?: string;
                        gross_amount?: string;
                        gross_exact?: string;
                        /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                        amount_decimal?: string;
                        /** @description gross_amount as an exact decimal at scale (derived). */
                        gross_amount_decimal?: string;
                    }[];
                    /** Format: int64 */
                    managed_unknown_cost_records?: number;
                };
            }[];
            deltas: null | {
                asset_id: string;
                plane: string;
                from_version: string;
                from_digest: string;
                to_version: string;
                to_digest: string;
                from_success_rate?: null | number;
                to_success_rate?: null | number;
                success_rate_delta?: null | number;
                /** Format: int64 */
                from_p95_ms?: null | number;
                /** Format: int64 */
                to_p95_ms?: null | number;
                notes?: string;
            }[];
            truncated: boolean;
        };
        /** MarketplaceCatalogPage */
        MarketplaceCatalogPage: {
            entries: null | {
                id: string;
                plane: string;
                resource_kind: string;
                name: string;
                description?: string;
                latest_version?: string;
                latest_digest?: string;
                owner: {
                    principal_id?: string;
                    group?: string;
                    agent_id?: string;
                };
                visibility: string;
                tags?: {
                    [key: string]: string;
                };
                trust_tier: string;
                trust_score?: null | number;
                /** Format: int64 */
                sample_count?: null | number;
                /** Format: int64 */
                distinct_principals?: null | number;
                /** Format: int64 */
                distinct_workforce_users?: null | number;
                /** Format: int64 */
                distinct_groups?: null | number;
                capabilities?: null | string[];
            }[];
            total: number;
            limit: number;
            offset: number;
        };
        /** MeBudgetsResponse */
        MeBudgetsResponse: {
            principal_id: string;
            principal_display?: string;
            as_of: string;
            budgets: null | {
                id: string;
                display_name?: string;
                tier_category: string;
                partition?: string;
                scope_key?: string;
                override_group?: string;
                unit: string;
                currency?: string;
                counters: string;
                limit?: null | string;
                spent?: null | string;
                held?: null | string;
                unknown_held?: null | string;
                unknown_attempts?: number;
                /** Format: int64 */
                estimated_requests?: number;
                remaining?: null | string;
                over_limit?: boolean;
                window_id?: string;
                window_start?: null | string;
                window_end?: null | string;
                windows?: null | {
                    id?: string;
                    limit?: null | string;
                    spent?: null | string;
                    held?: null | string;
                    unknown_held?: null | string;
                    unknown_attempts?: number;
                    /** Format: int64 */
                    estimated_requests?: number;
                    remaining?: null | string;
                    over_limit?: boolean;
                    window_start?: null | string;
                    window_end?: null | string;
                }[];
                active_top_ups?: null | {
                    id: string;
                    amount: string;
                    unit: string;
                    currency?: string;
                    window_id?: string;
                    model?: string;
                    expires_at?: null | string;
                    reason?: string;
                    granted_by?: string;
                    created_at?: string;
                }[];
                can_request_top_up: boolean;
            }[];
            summary: null | {
                tier_category: string;
                unit: string;
                currency?: string;
                budget_count: number;
                limit?: null | string;
                spent?: null | string;
                held?: null | string;
                remaining?: null | string;
                has_unknown: boolean;
            }[];
            survey_questions?: null | {
                key: string;
                prompt: string;
                required?: boolean;
                allowed_values?: null | string[];
            }[];
            top_up_url?: string;
            unknown_incomplete?: boolean;
        };
        /** MeUsageResponse */
        MeUsageResponse: {
            principal_id: string;
            principal_display?: string;
            bucket: string;
            since?: null | string;
            until?: null | string;
            by_model: null | {
                key: {
                    [key: string]: string;
                };
                labels?: {
                    [key: string]: string;
                };
                bucket_start?: null | string;
                /** Format: int64 */
                records: number;
                /** Format: int64 */
                requests: number;
                /** Format: int64 */
                errors: number;
                /** Format: int64 */
                denied: number;
                /** Format: int64 */
                unknown_status: number;
                distinct_principals: number;
                distinct_workforce_users: number;
                distinct_actors: number;
                distinct_groups?: null | number;
                success_rate?: null | number;
                /** Format: int64 */
                p50_latency_ms?: null | number;
                /** Format: int64 */
                p95_latency_ms?: null | number;
                tokens: {
                    [key: string]: number;
                };
                tokens_unknown: {
                    [key: string]: number;
                };
                /** Format: int64 */
                unknown_usage_records: number;
                /** Format: int64 */
                bounded_usage_records?: number;
                /** Format: int64 */
                lower_bound_records?: number;
                /** Format: int64 */
                ambiguous_usage_records?: number;
                /** Format: int64 */
                partial_usage_records?: number;
                cost: null | {
                    currency: string;
                    basis: string;
                    amount: string;
                    scale: number;
                    /** Format: int64 */
                    records: number;
                    exact?: string;
                    gross_amount?: string;
                    gross_exact?: string;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                    /** @description gross_amount as an exact decimal at scale (derived). */
                    gross_amount_decimal?: string;
                }[];
                /** Format: int64 */
                unknown_cost_records: number;
                modality_tokens?: {
                    [key: string]: number;
                };
                units?: {
                    [key: string]: number;
                };
                unit_records?: {
                    [key: string]: number;
                };
                /** Format: int64 */
                batch_records?: number;
                /** Format: int64 */
                cached_response_records?: number;
                cache_hit_ratio?: null | number;
                /** Format: int64 */
                uncached_input_tokens?: null | number;
                feedback?: null | {
                    /** Format: int64 */
                    records: number;
                    /** Format: int64 */
                    without_feedback: number;
                    /** Format: int64 */
                    positive: number;
                    /** Format: int64 */
                    negative: number;
                    /** Format: int64 */
                    neutral: number;
                    average_score: null | number;
                };
                gross_cost_usd?: string;
                net_cost_usd?: string;
                /** Format: int64 */
                unknown_gross_cost_records?: number;
                /** Format: int64 */
                unknown_net_cost_records?: number;
                productivity?: null | {
                    /** Format: int64 */
                    tool_calls_accepted: number;
                    /** Format: int64 */
                    tool_calls_modified: number;
                    /** Format: int64 */
                    tool_calls_rejected: number;
                    /** Format: int64 */
                    pr_correlated_events: number;
                    tool_acceptance_rate?: null | number;
                };
            }[];
            by_billing_tier: null | {
                key: {
                    [key: string]: string;
                };
                labels?: {
                    [key: string]: string;
                };
                bucket_start?: null | string;
                /** Format: int64 */
                records: number;
                /** Format: int64 */
                requests: number;
                /** Format: int64 */
                errors: number;
                /** Format: int64 */
                denied: number;
                /** Format: int64 */
                unknown_status: number;
                distinct_principals: number;
                distinct_workforce_users: number;
                distinct_actors: number;
                distinct_groups?: null | number;
                success_rate?: null | number;
                /** Format: int64 */
                p50_latency_ms?: null | number;
                /** Format: int64 */
                p95_latency_ms?: null | number;
                tokens: {
                    [key: string]: number;
                };
                tokens_unknown: {
                    [key: string]: number;
                };
                /** Format: int64 */
                unknown_usage_records: number;
                /** Format: int64 */
                bounded_usage_records?: number;
                /** Format: int64 */
                lower_bound_records?: number;
                /** Format: int64 */
                ambiguous_usage_records?: number;
                /** Format: int64 */
                partial_usage_records?: number;
                cost: null | {
                    currency: string;
                    basis: string;
                    amount: string;
                    scale: number;
                    /** Format: int64 */
                    records: number;
                    exact?: string;
                    gross_amount?: string;
                    gross_exact?: string;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                    /** @description gross_amount as an exact decimal at scale (derived). */
                    gross_amount_decimal?: string;
                }[];
                /** Format: int64 */
                unknown_cost_records: number;
                modality_tokens?: {
                    [key: string]: number;
                };
                units?: {
                    [key: string]: number;
                };
                unit_records?: {
                    [key: string]: number;
                };
                /** Format: int64 */
                batch_records?: number;
                /** Format: int64 */
                cached_response_records?: number;
                cache_hit_ratio?: null | number;
                /** Format: int64 */
                uncached_input_tokens?: null | number;
                feedback?: null | {
                    /** Format: int64 */
                    records: number;
                    /** Format: int64 */
                    without_feedback: number;
                    /** Format: int64 */
                    positive: number;
                    /** Format: int64 */
                    negative: number;
                    /** Format: int64 */
                    neutral: number;
                    average_score: null | number;
                };
                gross_cost_usd?: string;
                net_cost_usd?: string;
                /** Format: int64 */
                unknown_gross_cost_records?: number;
                /** Format: int64 */
                unknown_net_cost_records?: number;
                productivity?: null | {
                    /** Format: int64 */
                    tool_calls_accepted: number;
                    /** Format: int64 */
                    tool_calls_modified: number;
                    /** Format: int64 */
                    tool_calls_rejected: number;
                    /** Format: int64 */
                    pr_correlated_events: number;
                    tool_acceptance_rate?: null | number;
                };
            }[];
            by_workflow_loop: null | {
                key: {
                    [key: string]: string;
                };
                labels?: {
                    [key: string]: string;
                };
                bucket_start?: null | string;
                /** Format: int64 */
                records: number;
                /** Format: int64 */
                requests: number;
                /** Format: int64 */
                errors: number;
                /** Format: int64 */
                denied: number;
                /** Format: int64 */
                unknown_status: number;
                distinct_principals: number;
                distinct_workforce_users: number;
                distinct_actors: number;
                distinct_groups?: null | number;
                success_rate?: null | number;
                /** Format: int64 */
                p50_latency_ms?: null | number;
                /** Format: int64 */
                p95_latency_ms?: null | number;
                tokens: {
                    [key: string]: number;
                };
                tokens_unknown: {
                    [key: string]: number;
                };
                /** Format: int64 */
                unknown_usage_records: number;
                /** Format: int64 */
                bounded_usage_records?: number;
                /** Format: int64 */
                lower_bound_records?: number;
                /** Format: int64 */
                ambiguous_usage_records?: number;
                /** Format: int64 */
                partial_usage_records?: number;
                cost: null | {
                    currency: string;
                    basis: string;
                    amount: string;
                    scale: number;
                    /** Format: int64 */
                    records: number;
                    exact?: string;
                    gross_amount?: string;
                    gross_exact?: string;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                    /** @description gross_amount as an exact decimal at scale (derived). */
                    gross_amount_decimal?: string;
                }[];
                /** Format: int64 */
                unknown_cost_records: number;
                modality_tokens?: {
                    [key: string]: number;
                };
                units?: {
                    [key: string]: number;
                };
                unit_records?: {
                    [key: string]: number;
                };
                /** Format: int64 */
                batch_records?: number;
                /** Format: int64 */
                cached_response_records?: number;
                cache_hit_ratio?: null | number;
                /** Format: int64 */
                uncached_input_tokens?: null | number;
                feedback?: null | {
                    /** Format: int64 */
                    records: number;
                    /** Format: int64 */
                    without_feedback: number;
                    /** Format: int64 */
                    positive: number;
                    /** Format: int64 */
                    negative: number;
                    /** Format: int64 */
                    neutral: number;
                    average_score: null | number;
                };
                gross_cost_usd?: string;
                net_cost_usd?: string;
                /** Format: int64 */
                unknown_gross_cost_records?: number;
                /** Format: int64 */
                unknown_net_cost_records?: number;
                productivity?: null | {
                    /** Format: int64 */
                    tool_calls_accepted: number;
                    /** Format: int64 */
                    tool_calls_modified: number;
                    /** Format: int64 */
                    tool_calls_rejected: number;
                    /** Format: int64 */
                    pr_correlated_events: number;
                    tool_acceptance_rate?: null | number;
                };
            }[];
            by_window: null | {
                key: {
                    [key: string]: string;
                };
                labels?: {
                    [key: string]: string;
                };
                bucket_start?: null | string;
                /** Format: int64 */
                records: number;
                /** Format: int64 */
                requests: number;
                /** Format: int64 */
                errors: number;
                /** Format: int64 */
                denied: number;
                /** Format: int64 */
                unknown_status: number;
                distinct_principals: number;
                distinct_workforce_users: number;
                distinct_actors: number;
                distinct_groups?: null | number;
                success_rate?: null | number;
                /** Format: int64 */
                p50_latency_ms?: null | number;
                /** Format: int64 */
                p95_latency_ms?: null | number;
                tokens: {
                    [key: string]: number;
                };
                tokens_unknown: {
                    [key: string]: number;
                };
                /** Format: int64 */
                unknown_usage_records: number;
                /** Format: int64 */
                bounded_usage_records?: number;
                /** Format: int64 */
                lower_bound_records?: number;
                /** Format: int64 */
                ambiguous_usage_records?: number;
                /** Format: int64 */
                partial_usage_records?: number;
                cost: null | {
                    currency: string;
                    basis: string;
                    amount: string;
                    scale: number;
                    /** Format: int64 */
                    records: number;
                    exact?: string;
                    gross_amount?: string;
                    gross_exact?: string;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                    /** @description gross_amount as an exact decimal at scale (derived). */
                    gross_amount_decimal?: string;
                }[];
                /** Format: int64 */
                unknown_cost_records: number;
                modality_tokens?: {
                    [key: string]: number;
                };
                units?: {
                    [key: string]: number;
                };
                unit_records?: {
                    [key: string]: number;
                };
                /** Format: int64 */
                batch_records?: number;
                /** Format: int64 */
                cached_response_records?: number;
                cache_hit_ratio?: null | number;
                /** Format: int64 */
                uncached_input_tokens?: null | number;
                feedback?: null | {
                    /** Format: int64 */
                    records: number;
                    /** Format: int64 */
                    without_feedback: number;
                    /** Format: int64 */
                    positive: number;
                    /** Format: int64 */
                    negative: number;
                    /** Format: int64 */
                    neutral: number;
                    average_score: null | number;
                };
                gross_cost_usd?: string;
                net_cost_usd?: string;
                /** Format: int64 */
                unknown_gross_cost_records?: number;
                /** Format: int64 */
                unknown_net_cost_records?: number;
                productivity?: null | {
                    /** Format: int64 */
                    tool_calls_accepted: number;
                    /** Format: int64 */
                    tool_calls_modified: number;
                    /** Format: int64 */
                    tool_calls_rejected: number;
                    /** Format: int64 */
                    pr_correlated_events: number;
                    tool_acceptance_rate?: null | number;
                };
            }[];
            totals: {
                key: {
                    [key: string]: string;
                };
                labels?: {
                    [key: string]: string;
                };
                bucket_start?: null | string;
                /** Format: int64 */
                records: number;
                /** Format: int64 */
                requests: number;
                /** Format: int64 */
                errors: number;
                /** Format: int64 */
                denied: number;
                /** Format: int64 */
                unknown_status: number;
                distinct_principals: number;
                distinct_workforce_users: number;
                distinct_actors: number;
                distinct_groups?: null | number;
                success_rate?: null | number;
                /** Format: int64 */
                p50_latency_ms?: null | number;
                /** Format: int64 */
                p95_latency_ms?: null | number;
                tokens: {
                    [key: string]: number;
                };
                tokens_unknown: {
                    [key: string]: number;
                };
                /** Format: int64 */
                unknown_usage_records: number;
                /** Format: int64 */
                bounded_usage_records?: number;
                /** Format: int64 */
                lower_bound_records?: number;
                /** Format: int64 */
                ambiguous_usage_records?: number;
                /** Format: int64 */
                partial_usage_records?: number;
                cost: null | {
                    currency: string;
                    basis: string;
                    amount: string;
                    scale: number;
                    /** Format: int64 */
                    records: number;
                    exact?: string;
                    gross_amount?: string;
                    gross_exact?: string;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                    /** @description gross_amount as an exact decimal at scale (derived). */
                    gross_amount_decimal?: string;
                }[];
                /** Format: int64 */
                unknown_cost_records: number;
                modality_tokens?: {
                    [key: string]: number;
                };
                units?: {
                    [key: string]: number;
                };
                unit_records?: {
                    [key: string]: number;
                };
                /** Format: int64 */
                batch_records?: number;
                /** Format: int64 */
                cached_response_records?: number;
                cache_hit_ratio?: null | number;
                /** Format: int64 */
                uncached_input_tokens?: null | number;
                feedback?: null | {
                    /** Format: int64 */
                    records: number;
                    /** Format: int64 */
                    without_feedback: number;
                    /** Format: int64 */
                    positive: number;
                    /** Format: int64 */
                    negative: number;
                    /** Format: int64 */
                    neutral: number;
                    average_score: null | number;
                };
                gross_cost_usd?: string;
                net_cost_usd?: string;
                /** Format: int64 */
                unknown_gross_cost_records?: number;
                /** Format: int64 */
                unknown_net_cost_records?: number;
                productivity?: null | {
                    /** Format: int64 */
                    tool_calls_accepted: number;
                    /** Format: int64 */
                    tool_calls_modified: number;
                    /** Format: int64 */
                    tool_calls_rejected: number;
                    /** Format: int64 */
                    pr_correlated_events: number;
                    tool_acceptance_rate?: null | number;
                };
            };
            completeness: {
                complete: boolean;
                /** Format: int64 */
                known_write_failures: number;
            };
            /** Format: int64 */
            records_scanned: number;
            truncated: boolean;
        };
        /** MemoryEntriesPage */
        MemoryEntriesPage: {
            entries: null | (null | {
                tenant_id?: string;
                namespace: string;
                key: string;
                value?: unknown;
                text?: string;
                tags?: {
                    [key: string]: string;
                };
                embedding?: null | number[];
                content_digest: string;
                written_by_principal?: string;
                written_by_actor?: string;
                written_by_kind?: string;
                source_request_id?: string;
                created_at: string;
                updated_at: string;
                expires_at?: null | string;
                /** Format: uint64 */
                revision: number;
            })[];
            next_cursor?: string;
        };
        /** MemoryEntry */
        MemoryEntry: {
            tenant_id?: string;
            namespace: string;
            key: string;
            value?: unknown;
            text?: string;
            tags?: {
                [key: string]: string;
            };
            embedding?: null | number[];
            content_digest: string;
            written_by_principal?: string;
            written_by_actor?: string;
            written_by_kind?: string;
            source_request_id?: string;
            created_at: string;
            updated_at: string;
            expires_at?: null | string;
            /** Format: uint64 */
            revision: number;
        };
        /** MemoryNamespace */
        MemoryNamespace: {
            id: string;
            tenant_id?: string;
            display_name?: string;
            description?: string;
            visibility: string;
            owner: {
                principal_id?: string;
                group?: string;
                agent_id?: string;
            };
            grants?: null | {
                id?: string;
                subject_kind: string;
                subject: string;
                verbs: null | string[];
                pinned_version?: string;
                pinned_digest?: string;
                min_trust_tier?: string;
                expires_at?: null | string;
                granted_by?: string;
                granted_at?: string;
            }[];
            provenance?: {
                created_by_principal_id?: string;
                created_by_agent_id?: string;
                created_by_caller_kind?: string;
                created_at: string;
                forked_from?: null | {
                    resource_kind: string;
                    resource_id: string;
                    version?: string;
                    digest?: string;
                    owner_principal_id?: string;
                };
            };
            max_entries: number;
            max_value_bytes: number;
            default_ttl_seconds?: number;
            max_ttl_seconds: number;
            tags?: {
                [key: string]: string;
            };
            enable_hooks?: null | boolean;
            /** Format: uint64 */
            revision: number;
            created_at: string;
            updated_at: string;
        };
        /** MemoryNamespaceListResponse */
        MemoryNamespaceListResponse: {
            namespaces: null | {
                id: string;
                tenant_id?: string;
                display_name?: string;
                description?: string;
                visibility: string;
                owner: {
                    principal_id?: string;
                    group?: string;
                    agent_id?: string;
                };
                grants?: null | {
                    id?: string;
                    subject_kind: string;
                    subject: string;
                    verbs: null | string[];
                    pinned_version?: string;
                    pinned_digest?: string;
                    min_trust_tier?: string;
                    expires_at?: null | string;
                    granted_by?: string;
                    granted_at?: string;
                }[];
                provenance?: {
                    created_by_principal_id?: string;
                    created_by_agent_id?: string;
                    created_by_caller_kind?: string;
                    created_at: string;
                    forked_from?: null | {
                        resource_kind: string;
                        resource_id: string;
                        version?: string;
                        digest?: string;
                        owner_principal_id?: string;
                    };
                };
                max_entries: number;
                max_value_bytes: number;
                default_ttl_seconds?: number;
                max_ttl_seconds: number;
                tags?: {
                    [key: string]: string;
                };
                enable_hooks?: null | boolean;
                /** Format: uint64 */
                revision: number;
                created_at: string;
                updated_at: string;
            }[];
        };
        /** OAuthAuthorizationCallbackRequest */
        OAuthAuthorizationCallbackRequest: {
            code: string;
            state: string;
        };
        /** OAuthAuthorizationStart */
        OAuthAuthorizationStart: {
            authorization_url: string;
            state: string;
            expires_at: string;
            redirect_uri: string;
        };
        /** OAuthAuthorizationStartRequest */
        OAuthAuthorizationStartRequest: {
            redirect_uri?: string;
        };
        /** OAuthProfile */
        OAuthProfile: {
            id: string;
            display_name?: string;
            preset?: string;
            issuer: string;
            authorization_endpoint: string;
            token_endpoint: string;
            revocation_endpoint?: string;
            client_id: string;
            client_secret_ref?: string;
            scopes?: null | string[];
            redirect_uris: null | string[];
            pkce_required: boolean;
            hosted_domain?: string;
            access_type_offline?: boolean;
        };
        OAuthProfileList: components["schemas"]["OAuthProfileRecord"][] | null;
        /** OAuthProfileRecord */
        OAuthProfileRecord: {
            id: string;
            tenant_id?: string;
            kind?: string;
            /** Format: uint64 */
            revision: number;
            spec: {
                id: string;
                display_name?: string;
                preset?: string;
                issuer: string;
                authorization_endpoint: string;
                token_endpoint: string;
                revocation_endpoint?: string;
                client_id: string;
                client_secret_ref?: string;
                scopes?: null | string[];
                redirect_uris: null | string[];
                pkce_required: boolean;
                hosted_domain?: string;
                access_type_offline?: boolean;
            };
        };
        /** OAuthSessionStatus */
        OAuthSessionStatus: {
            profile_id: string;
            connected: boolean;
            scopes?: null | string[];
            expires_at?: string;
            has_refresh_token: boolean;
            reason?: string;
        };
        /** OIDCDiscoveryRequest */
        OIDCDiscoveryRequest: {
            issuer: string;
            audience?: string;
            project_or_account?: string;
            pool_id?: string;
        };
        /** OIDCDiscoveryResponse */
        OIDCDiscoveryResponse: {
            discovery: {
                issuer: string;
                jwks_uri: string;
                authorization_endpoint?: string;
                token_endpoint?: string;
                introspection_endpoint?: string;
                id_token_signing_alg_values_supported?: null | string[];
                claims_supported?: null | string[];
                suggested_preset: string;
                suggested_kind: string;
                notes?: null | string[];
            };
            iac: null | {
                path: string;
                format: string;
                content: string;
            }[];
        };
        /** OIDCDiscoveryResult */
        OIDCDiscoveryResult: {
            issuer: string;
            jwks_uri: string;
            authorization_endpoint?: string;
            token_endpoint?: string;
            introspection_endpoint?: string;
            id_token_signing_alg_values_supported?: null | string[];
            claims_supported?: null | string[];
            suggested_preset: string;
            suggested_kind: string;
            notes?: null | string[];
        };
        /** OperatorAudit */
        OperatorAudit: {
            id: string;
            run_id: string;
            action: string;
            actor: string;
            at: string;
            reason?: string;
            gate_name?: string;
            resolution?: string;
            status: string;
            error?: string;
        };
        OperatorAuditList: {
            audit: components["schemas"]["OperatorAudit"][] | null;
        };
        /** OperatorWarning */
        OperatorWarning: {
            code: string;
            severity: string;
            surface_id?: string;
            identity_ref?: string;
            budget_id?: string;
            message: string;
            remediation?: string;
        };
        /** OverviewAccessPoint */
        OverviewAccessPoint: {
            access_point: {
                id: string;
                display_name?: string;
                caller_kinds: null | string[];
                subjects: {
                    groups?: null | {
                        source: string;
                        id: string;
                    }[];
                    principals?: null | string[];
                    agents?: null | string[];
                    client_registrations?: null | string[];
                };
                models?: null | {
                    name: string;
                    surface_ref?: string;
                    native_model?: string;
                    bridge?: string;
                    capabilities?: null | {
                        default_tier?: string;
                        /** Format: int64 */
                        input_token_limit?: number;
                        /** Format: int64 */
                        output_token_limit?: number;
                        thinking_supported?: boolean;
                    };
                    backends?: null | {
                        surface_ref: string;
                        native_model: string;
                        bridge?: string;
                        weight?: null | number;
                        priority?: number;
                    }[];
                    routing?: null | {
                        strategy?: string;
                        retry?: null | {
                            max_attempts?: number;
                            on?: null | string[];
                            /** Format: int64 */
                            base_backoff_ms?: number;
                            /** Format: int64 */
                            max_backoff_ms?: number;
                            /** Format: int64 */
                            max_retry_after_ms?: number;
                        };
                        fallback?: null | {
                            disabled?: boolean;
                            on?: null | string[];
                            on_quota_denied?: string;
                            on_rate_limited?: string;
                        };
                        breaker?: null | {
                            disabled?: boolean;
                            failure_threshold?: number;
                            /** Format: int64 */
                            open_ms?: number;
                        };
                        lowest_cost?: null | {
                            input_weight?: number;
                            output_weight?: number;
                            require_price?: boolean;
                        };
                        affinity?: null | {
                            mode?: string;
                            max_prefix_bytes?: number;
                        };
                        /** Format: int64 */
                        deadline_ms?: number;
                    };
                    cache?: null | {
                        ttl: string;
                        scope?: string;
                        /** Format: int64 */
                        max_entry_bytes?: number;
                    };
                }[];
                tools?: null | {
                    connection_ref: string;
                    expose?: null | string[];
                    rules?: null | {
                        id: string;
                        description?: string;
                        when: string;
                        effect: string;
                        message?: string;
                    }[];
                }[];
                skills?: null | {
                    instance_ref: string;
                }[];
                agents?: null | {
                    name: string;
                    connection_ref: string;
                }[];
                memory_namespaces?: null | string[];
                min_skill_trust_tier?: string;
                min_agent_trust_tier?: string;
                skill_rules?: null | {
                    id: string;
                    description?: string;
                    when: string;
                    effect: string;
                    message?: string;
                }[];
                agent_rules?: null | {
                    id: string;
                    description?: string;
                    when: string;
                    effect: string;
                    message?: string;
                }[];
                qos?: null | {
                    class: string;
                    weight?: number;
                    scope?: string;
                    limits?: null | {
                        /** Format: int64 */
                        requests_per_minute?: number;
                        /** Format: int64 */
                        tokens_per_minute?: number;
                        /** Format: int64 */
                        concurrency?: number;
                    };
                    budget_refs?: null | string[];
                };
                project?: string;
                labels?: {
                    [key: string]: string;
                };
                telemetry_ack_verbs?: null | string[];
                /** Format: int64 */
                max_telemetry_body_bytes?: number;
                browser_policy?: null | {
                    allowed_origins?: null | string[];
                    allow_credentials?: boolean;
                    max_age_seconds?: number;
                };
            };
            /** Format: uint64 */
            revision: number;
            since: string;
            callers: {
                caller_kinds: null | string[];
                open_to_all_of_kind: null | string[];
                users: null | {
                    id: string;
                    display_name?: string;
                    declared: boolean;
                    observed: boolean;
                    note?: string;
                    last_seen: null | string;
                    usage: null | {
                        /** Format: int64 */
                        requests: number;
                        /** Format: int64 */
                        records: number;
                        /** Format: int64 */
                        errors: number;
                        /** Format: int64 */
                        denied: number;
                        tokens: {
                            [key: string]: number;
                        };
                        tokens_unknown: {
                            [key: string]: number;
                        };
                        cost: null | {
                            currency: string;
                            basis: string;
                            amount: string;
                            scale: number;
                            /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                            amount_decimal?: string;
                        }[];
                        /** Format: int64 */
                        unknown_cost_records: number;
                        /** Format: int64 */
                        bounded_usage_records?: number;
                        /** Format: int64 */
                        lower_bound_records?: number;
                        /** Format: int64 */
                        ambiguous_usage_records?: number;
                        /** Format: int64 */
                        partial_usage_records?: number;
                    };
                }[];
                agents: null | {
                    id: string;
                    display_name?: string;
                    declared: boolean;
                    observed: boolean;
                    note?: string;
                    last_seen: null | string;
                    usage: null | {
                        /** Format: int64 */
                        requests: number;
                        /** Format: int64 */
                        records: number;
                        /** Format: int64 */
                        errors: number;
                        /** Format: int64 */
                        denied: number;
                        tokens: {
                            [key: string]: number;
                        };
                        tokens_unknown: {
                            [key: string]: number;
                        };
                        cost: null | {
                            currency: string;
                            basis: string;
                            amount: string;
                            scale: number;
                            /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                            amount_decimal?: string;
                        }[];
                        /** Format: int64 */
                        unknown_cost_records: number;
                        /** Format: int64 */
                        bounded_usage_records?: number;
                        /** Format: int64 */
                        lower_bound_records?: number;
                        /** Format: int64 */
                        ambiguous_usage_records?: number;
                        /** Format: int64 */
                        partial_usage_records?: number;
                    };
                }[];
                clients: null | {
                    id: string;
                    display_name?: string;
                    declared: boolean;
                    observed: boolean;
                    note?: string;
                    last_seen: null | string;
                    usage: null | {
                        /** Format: int64 */
                        requests: number;
                        /** Format: int64 */
                        records: number;
                        /** Format: int64 */
                        errors: number;
                        /** Format: int64 */
                        denied: number;
                        tokens: {
                            [key: string]: number;
                        };
                        tokens_unknown: {
                            [key: string]: number;
                        };
                        cost: null | {
                            currency: string;
                            basis: string;
                            amount: string;
                            scale: number;
                            /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                            amount_decimal?: string;
                        }[];
                        /** Format: int64 */
                        unknown_cost_records: number;
                        /** Format: int64 */
                        bounded_usage_records?: number;
                        /** Format: int64 */
                        lower_bound_records?: number;
                        /** Format: int64 */
                        ambiguous_usage_records?: number;
                        /** Format: int64 */
                        partial_usage_records?: number;
                    };
                }[];
                groups: null | {
                    source: string;
                    id: string;
                }[];
                note?: string;
            };
            resources: {
                models: null | {
                    name: string;
                    native_model: string;
                    model_id?: string;
                    surface_ref: string;
                    publisher?: string;
                    surface_protocol?: string;
                    wire_protocols: null | string[];
                    resolved: boolean;
                }[];
                tools: null | {
                    connection_ref: string;
                    expose?: null | string[];
                    tools: null | string[];
                    resolved: boolean;
                }[];
                skills: null | {
                    instance_ref: string;
                    skills: null | string[];
                    resolved: boolean;
                }[];
            };
            qos: null | {
                class: string;
                weight?: number;
                scope?: string;
                limits?: null | {
                    /** Format: int64 */
                    requests_per_minute?: number;
                    /** Format: int64 */
                    tokens_per_minute?: number;
                    /** Format: int64 */
                    concurrency?: number;
                };
                budget_refs?: null | string[];
            };
            quota: {
                access_point_id: string;
                qos_class?: string;
                coverage: {
                    state: string;
                    detail: string;
                };
                allocations: {
                    budgets: null | {
                        id: string;
                        scope: {
                            kind: string;
                            id?: string;
                            group?: null | {
                                source: string;
                                id: string;
                            };
                            subject_role?: string;
                        };
                        match: {
                            plane?: string;
                            provider?: string;
                            resource_id?: string;
                            operation?: string;
                            pool_id?: string;
                            billing_account?: string;
                            region?: string;
                            model_version?: string;
                            access_point_id?: string;
                            caller_kind?: string;
                            client_id?: string;
                        };
                        meter_id: string;
                        /** Format: int64 */
                        limit: number;
                        period: {
                            kind: string;
                            start?: string;
                            end?: string;
                            anchor?: string;
                            duration?: number;
                            granularity?: number;
                            calendar_unit?: string;
                            time_zone?: string;
                        };
                        population?: null | {
                            ref: {
                                id: string;
                                version: string;
                            };
                            group: {
                                source: string;
                                id: string;
                            };
                            /** Format: int64 */
                            count: number;
                            /** Format: int64 */
                            per_member: number;
                            observed_at: string;
                        };
                    }[];
                    rates: null | {
                        id: string;
                        scope: {
                            kind: string;
                            id?: string;
                            group?: null | {
                                source: string;
                                id: string;
                            };
                            subject_role?: string;
                        };
                        match: {
                            plane?: string;
                            provider?: string;
                            resource_id?: string;
                            operation?: string;
                            pool_id?: string;
                            billing_account?: string;
                            region?: string;
                            model_version?: string;
                            access_point_id?: string;
                            caller_kind?: string;
                            client_id?: string;
                        };
                        meter_id: string;
                        /** Format: int64 */
                        rate: number;
                        interval: number;
                        /** Format: int64 */
                        burst: number;
                        basis: string;
                    }[];
                    concurrency: null | {
                        id: string;
                        scope: {
                            kind: string;
                            id?: string;
                            group?: null | {
                                source: string;
                                id: string;
                            };
                            subject_role?: string;
                        };
                        match: {
                            plane?: string;
                            provider?: string;
                            resource_id?: string;
                            operation?: string;
                            pool_id?: string;
                            billing_account?: string;
                            region?: string;
                            model_version?: string;
                            access_point_id?: string;
                            caller_kind?: string;
                            client_id?: string;
                        };
                        /** Format: int64 */
                        limit: number;
                    }[];
                };
            };
            balance: {
                available: boolean;
                reason?: string;
            };
            budgets: {
                applicable: null | {
                    id: string;
                    display_name?: string;
                    parent?: string;
                    direct: boolean;
                    matched_by?: null | string[];
                    via_child?: string;
                    via_access_points?: null | string[];
                    unit: string;
                    currency?: string;
                    limit: string;
                    counters: string;
                    spent?: string;
                    reserved?: string;
                    remaining?: string;
                    window?: null | {
                        start: string;
                        end: string;
                    };
                    windows?: null | {
                        id: string;
                        limit: string;
                        spent: string;
                        reserved: string;
                        remaining: string;
                        over_limit?: boolean;
                        window: {
                            start: string;
                            end: string;
                        };
                    }[];
                    partition?: string;
                }[];
                note?: string;
            };
            usage: {
                available: boolean;
                truncated: boolean;
                total: null | {
                    /** Format: int64 */
                    requests: number;
                    /** Format: int64 */
                    records: number;
                    /** Format: int64 */
                    errors: number;
                    /** Format: int64 */
                    denied: number;
                    tokens: {
                        [key: string]: number;
                    };
                    tokens_unknown: {
                        [key: string]: number;
                    };
                    cost: null | {
                        currency: string;
                        basis: string;
                        amount: string;
                        scale: number;
                        /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                        amount_decimal?: string;
                    }[];
                    /** Format: int64 */
                    unknown_cost_records: number;
                    /** Format: int64 */
                    bounded_usage_records?: number;
                    /** Format: int64 */
                    lower_bound_records?: number;
                    /** Format: int64 */
                    ambiguous_usage_records?: number;
                    /** Format: int64 */
                    partial_usage_records?: number;
                };
                by_caller_kind: null | {
                    key: {
                        [key: string]: string;
                    };
                    last_seen?: null | string;
                    usage: null | {
                        /** Format: int64 */
                        requests: number;
                        /** Format: int64 */
                        records: number;
                        /** Format: int64 */
                        errors: number;
                        /** Format: int64 */
                        denied: number;
                        tokens: {
                            [key: string]: number;
                        };
                        tokens_unknown: {
                            [key: string]: number;
                        };
                        cost: null | {
                            currency: string;
                            basis: string;
                            amount: string;
                            scale: number;
                            /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                            amount_decimal?: string;
                        }[];
                        /** Format: int64 */
                        unknown_cost_records: number;
                        /** Format: int64 */
                        bounded_usage_records?: number;
                        /** Format: int64 */
                        lower_bound_records?: number;
                        /** Format: int64 */
                        ambiguous_usage_records?: number;
                        /** Format: int64 */
                        partial_usage_records?: number;
                    };
                }[];
                by_model: null | {
                    key: {
                        [key: string]: string;
                    };
                    last_seen?: null | string;
                    usage: null | {
                        /** Format: int64 */
                        requests: number;
                        /** Format: int64 */
                        records: number;
                        /** Format: int64 */
                        errors: number;
                        /** Format: int64 */
                        denied: number;
                        tokens: {
                            [key: string]: number;
                        };
                        tokens_unknown: {
                            [key: string]: number;
                        };
                        cost: null | {
                            currency: string;
                            basis: string;
                            amount: string;
                            scale: number;
                            /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                            amount_decimal?: string;
                        }[];
                        /** Format: int64 */
                        unknown_cost_records: number;
                        /** Format: int64 */
                        bounded_usage_records?: number;
                        /** Format: int64 */
                        lower_bound_records?: number;
                        /** Format: int64 */
                        ambiguous_usage_records?: number;
                        /** Format: int64 */
                        partial_usage_records?: number;
                    };
                }[];
                by_tool: null | {
                    key: {
                        [key: string]: string;
                    };
                    last_seen?: null | string;
                    usage: null | {
                        /** Format: int64 */
                        requests: number;
                        /** Format: int64 */
                        records: number;
                        /** Format: int64 */
                        errors: number;
                        /** Format: int64 */
                        denied: number;
                        tokens: {
                            [key: string]: number;
                        };
                        tokens_unknown: {
                            [key: string]: number;
                        };
                        cost: null | {
                            currency: string;
                            basis: string;
                            amount: string;
                            scale: number;
                            /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                            amount_decimal?: string;
                        }[];
                        /** Format: int64 */
                        unknown_cost_records: number;
                        /** Format: int64 */
                        bounded_usage_records?: number;
                        /** Format: int64 */
                        lower_bound_records?: number;
                        /** Format: int64 */
                        ambiguous_usage_records?: number;
                        /** Format: int64 */
                        partial_usage_records?: number;
                    };
                }[];
            };
            notes: null | string[];
        };
        /** OverviewAccessPointList */
        OverviewAccessPointList: {
            access_points: null | {
                id: string;
                display_name?: string;
                caller_kinds: null | string[];
                qos_class?: string;
                counts: {
                    models: number;
                    tools: number;
                    skills: number;
                };
                quota_coverage: {
                    state: string;
                    detail: string;
                };
            }[];
            next_cursor?: string;
            skipped_invalid?: number;
        };
        /** OverviewConnect */
        OverviewConnect: {
            access_point_id: string;
            client: string;
            join_url: string;
            base_urls: {
                [key: string]: string;
            };
            endpoints: null | {
                protocol: string;
                transport: string;
                url: string;
                label?: string;
                query?: null | string[];
                models: null | string[];
            }[];
            models: null | {
                name: string;
                protocols: null | string[];
            }[];
            mcp_url?: string;
            mcp_catalog_url?: string;
            skills_url?: string;
            auth: {
                scheme: string;
                header: string;
                token_env: string;
                caller_kinds: null | string[];
                authorization_servers?: null | string[];
                resource_metadata_url?: string;
                steps: null | string[];
            };
            snippets: null | {
                title: string;
                language: string;
                content: string;
            }[];
            notes: null | string[];
        };
        /** OverviewDiagnostics */
        OverviewDiagnostics: {
            warnings: null | {
                code: string;
                severity: string;
                surface_id?: string;
                identity_ref?: string;
                budget_id?: string;
                message: string;
                remediation?: string;
            }[];
        };
        /** OverviewSubjectDetail */
        OverviewSubjectDetail: {
            kind: string;
            id: string;
            display_name?: string;
            identity: {
                source: string;
                detail: string;
            };
            aliases?: null | string[];
            identity_bindings?: null | {
                id: string;
                preset: string;
                issuer: string;
                subject: string;
                subject_claim: string;
            }[];
            user_identity_providers?: null | {
                id: string;
                display_name?: string;
                issuer: string;
                disabled: boolean;
            }[];
            access_points: null | {
                id: string;
                display_name?: string;
                admits: string;
                reason: string;
            }[];
            access: {
                models: null | {
                    kind: string;
                    name: string;
                    access_point_id: string;
                    resource?: string;
                    required_scope?: string;
                    state: string;
                    reasons: null | {
                        type: string;
                        ref?: string;
                        detail?: string;
                        conditional?: boolean;
                    }[];
                }[];
                tools: null | {
                    kind: string;
                    name: string;
                    access_point_id: string;
                    resource?: string;
                    required_scope?: string;
                    state: string;
                    reasons: null | {
                        type: string;
                        ref?: string;
                        detail?: string;
                        conditional?: boolean;
                    }[];
                }[];
                skills: null | {
                    kind: string;
                    name: string;
                    access_point_id: string;
                    resource?: string;
                    required_scope?: string;
                    state: string;
                    reasons: null | {
                        type: string;
                        ref?: string;
                        detail?: string;
                        conditional?: boolean;
                    }[];
                }[];
                scopes_known: boolean;
                scopes_note: string;
                truncated: boolean;
            };
            quota: {
                access_points: null | {
                    access_point_id: string;
                    qos_class?: string;
                    coverage: {
                        state: string;
                        detail: string;
                    };
                    allocations: {
                        budgets: null | {
                            id: string;
                            scope: {
                                kind: string;
                                id?: string;
                                group?: null | {
                                    source: string;
                                    id: string;
                                };
                                subject_role?: string;
                            };
                            match: {
                                plane?: string;
                                provider?: string;
                                resource_id?: string;
                                operation?: string;
                                pool_id?: string;
                                billing_account?: string;
                                region?: string;
                                model_version?: string;
                                access_point_id?: string;
                                caller_kind?: string;
                                client_id?: string;
                            };
                            meter_id: string;
                            /** Format: int64 */
                            limit: number;
                            period: {
                                kind: string;
                                start?: string;
                                end?: string;
                                anchor?: string;
                                duration?: number;
                                granularity?: number;
                                calendar_unit?: string;
                                time_zone?: string;
                            };
                            population?: null | {
                                ref: {
                                    id: string;
                                    version: string;
                                };
                                group: {
                                    source: string;
                                    id: string;
                                };
                                /** Format: int64 */
                                count: number;
                                /** Format: int64 */
                                per_member: number;
                                observed_at: string;
                            };
                        }[];
                        rates: null | {
                            id: string;
                            scope: {
                                kind: string;
                                id?: string;
                                group?: null | {
                                    source: string;
                                    id: string;
                                };
                                subject_role?: string;
                            };
                            match: {
                                plane?: string;
                                provider?: string;
                                resource_id?: string;
                                operation?: string;
                                pool_id?: string;
                                billing_account?: string;
                                region?: string;
                                model_version?: string;
                                access_point_id?: string;
                                caller_kind?: string;
                                client_id?: string;
                            };
                            meter_id: string;
                            /** Format: int64 */
                            rate: number;
                            interval: number;
                            /** Format: int64 */
                            burst: number;
                            basis: string;
                        }[];
                        concurrency: null | {
                            id: string;
                            scope: {
                                kind: string;
                                id?: string;
                                group?: null | {
                                    source: string;
                                    id: string;
                                };
                                subject_role?: string;
                            };
                            match: {
                                plane?: string;
                                provider?: string;
                                resource_id?: string;
                                operation?: string;
                                pool_id?: string;
                                billing_account?: string;
                                region?: string;
                                model_version?: string;
                                access_point_id?: string;
                                caller_kind?: string;
                                client_id?: string;
                            };
                            /** Format: int64 */
                            limit: number;
                        }[];
                    };
                }[];
                balance: {
                    available: boolean;
                    reason?: string;
                };
            };
            budgets: {
                applicable: null | {
                    id: string;
                    display_name?: string;
                    parent?: string;
                    direct: boolean;
                    matched_by?: null | string[];
                    via_child?: string;
                    via_access_points?: null | string[];
                    unit: string;
                    currency?: string;
                    limit: string;
                    counters: string;
                    spent?: string;
                    reserved?: string;
                    remaining?: string;
                    window?: null | {
                        start: string;
                        end: string;
                    };
                    windows?: null | {
                        id: string;
                        limit: string;
                        spent: string;
                        reserved: string;
                        remaining: string;
                        over_limit?: boolean;
                        window: {
                            start: string;
                            end: string;
                        };
                    }[];
                    partition?: string;
                }[];
                note?: string;
            };
            since: string;
            last_seen: null | string;
            last_seen_state?: string;
            usage: null | {
                /** Format: int64 */
                requests: number;
                /** Format: int64 */
                records: number;
                /** Format: int64 */
                errors: number;
                /** Format: int64 */
                denied: number;
                tokens: {
                    [key: string]: number;
                };
                tokens_unknown: {
                    [key: string]: number;
                };
                cost: null | {
                    currency: string;
                    basis: string;
                    amount: string;
                    scale: number;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                }[];
                /** Format: int64 */
                unknown_cost_records: number;
                /** Format: int64 */
                bounded_usage_records?: number;
                /** Format: int64 */
                lower_bound_records?: number;
                /** Format: int64 */
                ambiguous_usage_records?: number;
                /** Format: int64 */
                partial_usage_records?: number;
            };
            usage_by_model: null | {
                key: {
                    [key: string]: string;
                };
                last_seen?: null | string;
                usage: null | {
                    /** Format: int64 */
                    requests: number;
                    /** Format: int64 */
                    records: number;
                    /** Format: int64 */
                    errors: number;
                    /** Format: int64 */
                    denied: number;
                    tokens: {
                        [key: string]: number;
                    };
                    tokens_unknown: {
                        [key: string]: number;
                    };
                    cost: null | {
                        currency: string;
                        basis: string;
                        amount: string;
                        scale: number;
                        /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                        amount_decimal?: string;
                    }[];
                    /** Format: int64 */
                    unknown_cost_records: number;
                    /** Format: int64 */
                    bounded_usage_records?: number;
                    /** Format: int64 */
                    lower_bound_records?: number;
                    /** Format: int64 */
                    ambiguous_usage_records?: number;
                    /** Format: int64 */
                    partial_usage_records?: number;
                };
            }[];
            usage_by_tool: null | {
                key: {
                    [key: string]: string;
                };
                last_seen?: null | string;
                usage: null | {
                    /** Format: int64 */
                    requests: number;
                    /** Format: int64 */
                    records: number;
                    /** Format: int64 */
                    errors: number;
                    /** Format: int64 */
                    denied: number;
                    tokens: {
                        [key: string]: number;
                    };
                    tokens_unknown: {
                        [key: string]: number;
                    };
                    cost: null | {
                        currency: string;
                        basis: string;
                        amount: string;
                        scale: number;
                        /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                        amount_decimal?: string;
                    }[];
                    /** Format: int64 */
                    unknown_cost_records: number;
                    /** Format: int64 */
                    bounded_usage_records?: number;
                    /** Format: int64 */
                    lower_bound_records?: number;
                    /** Format: int64 */
                    ambiguous_usage_records?: number;
                    /** Format: int64 */
                    partial_usage_records?: number;
                };
            }[];
            notes: null | string[];
            known_from: null | string[];
        };
        /** OverviewSubjectPage */
        OverviewSubjectPage: {
            kind: string;
            since: string;
            subjects: null | {
                kind: string;
                id: string;
                display_name?: string;
                identity: {
                    source: string;
                    detail: string;
                };
                access_points: null | string[];
                last_seen: null | string;
                last_seen_state?: string;
                usage: null | {
                    /** Format: int64 */
                    requests: number;
                    /** Format: int64 */
                    records: number;
                    /** Format: int64 */
                    errors: number;
                    /** Format: int64 */
                    denied: number;
                    tokens: {
                        [key: string]: number;
                    };
                    tokens_unknown: {
                        [key: string]: number;
                    };
                    cost: null | {
                        currency: string;
                        basis: string;
                        amount: string;
                        scale: number;
                        /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                        amount_decimal?: string;
                    }[];
                    /** Format: int64 */
                    unknown_cost_records: number;
                    /** Format: int64 */
                    bounded_usage_records?: number;
                    /** Format: int64 */
                    lower_bound_records?: number;
                    /** Format: int64 */
                    ambiguous_usage_records?: number;
                    /** Format: int64 */
                    partial_usage_records?: number;
                };
                known_from: null | string[];
            }[];
            next_cursor?: string;
            usage_available: boolean;
            usage_truncated: boolean;
            derived_from: null | string[];
            limitations: null | string[];
        };
        /** PlatformPosture */
        PlatformPosture: {
            storage_backend: string;
            iap_enabled: boolean;
            otel_traces_exported: boolean;
            otel_metrics_exported: boolean;
            otel_logs_exported: boolean;
            development_mode: boolean;
            role_binding_pins_required: boolean;
        };
        /** PlatformPostureReport */
        PlatformPostureReport: {
            posture: {
                storage_backend: string;
                iap_enabled: boolean;
                otel_traces_exported: boolean;
                otel_metrics_exported: boolean;
                otel_logs_exported: boolean;
                development_mode: boolean;
                role_binding_pins_required: boolean;
            };
            tenancy_mode: string;
            enabled_modules?: null | string[];
            iap_audience_hint?: string;
            public_url?: string;
            license?: string;
            probes: null | {
                name: string;
                healthy: boolean;
                status?: string;
                detail?: string;
            }[];
        };
        /** PolicyDenial */
        PolicyDenial: {
            id: string;
            timestamp: string;
            plane: string;
            agent_id: string;
            user_id: string;
            action: string;
            scope: string;
            reason: string;
            request_id: string;
            trace_id?: string;
        };
        /** PolicyDenialsPage */
        PolicyDenialsPage: {
            denials: null | {
                id: string;
                timestamp: string;
                plane: string;
                agent_id: string;
                user_id: string;
                action: string;
                scope: string;
                reason: string;
                request_id: string;
                trace_id?: string;
            }[];
            next_cursor?: string;
        };
        /** PolicyRule */
        PolicyRule: {
            id: string;
            description?: string;
            when: string;
            effect: string;
            message?: string;
        };
        /** PriceCatalogEntry */
        PriceCatalogEntry: {
            provider: string;
            model: string;
            mode: string;
            /** Format: int64 */
            context_window?: number;
            /** Format: int64 */
            max_output_tokens?: number;
            source?: string;
            upstream: string;
            per_mtok: {
                input?: string;
                output?: string;
                cache_read?: string;
                cache_write?: string;
                cache_write_1h?: string;
                input_audio?: string;
                input_image?: string;
                input_video?: string;
                output_audio?: string;
                output_image?: string;
                tiers?: null | {
                    /** Format: int64 */
                    above_input_tokens: number;
                    rates: {
                        cache_read?: string;
                        cache_write?: string;
                        cache_write_1h?: string;
                        input?: string;
                        input_audio?: string;
                        input_image?: string;
                        input_video?: string;
                        output?: string;
                        output_audio?: string;
                        output_image?: string;
                    };
                }[];
            };
            batch_per_mtok?: null | {
                input?: string;
                output?: string;
                cache_read?: string;
                cache_write?: string;
                cache_write_1h?: string;
                input_audio?: string;
                input_image?: string;
                input_video?: string;
                output_audio?: string;
                output_image?: string;
                tiers?: null | {
                    /** Format: int64 */
                    above_input_tokens: number;
                    rates: {
                        cache_read?: string;
                        cache_write?: string;
                        cache_write_1h?: string;
                        input?: string;
                        input_audio?: string;
                        input_image?: string;
                        input_video?: string;
                        output?: string;
                        output_audio?: string;
                        output_image?: string;
                    };
                }[];
            };
            priority_per_mtok?: null | {
                input?: string;
                output?: string;
                cache_read?: string;
                cache_write?: string;
                cache_write_1h?: string;
                input_audio?: string;
                input_image?: string;
                input_video?: string;
                output_audio?: string;
                output_image?: string;
                tiers?: null | {
                    /** Format: int64 */
                    above_input_tokens: number;
                    rates: {
                        cache_read?: string;
                        cache_write?: string;
                        cache_write_1h?: string;
                        input?: string;
                        input_audio?: string;
                        input_image?: string;
                        input_video?: string;
                        output?: string;
                        output_audio?: string;
                        output_image?: string;
                    };
                }[];
            };
            flex_per_mtok?: null | {
                input?: string;
                output?: string;
                cache_read?: string;
                cache_write?: string;
                cache_write_1h?: string;
                input_audio?: string;
                input_image?: string;
                input_video?: string;
                output_audio?: string;
                output_image?: string;
                tiers?: null | {
                    /** Format: int64 */
                    above_input_tokens: number;
                    rates: {
                        cache_read?: string;
                        cache_write?: string;
                        cache_write_1h?: string;
                        input?: string;
                        input_audio?: string;
                        input_image?: string;
                        input_video?: string;
                        output?: string;
                        output_audio?: string;
                        output_image?: string;
                    };
                }[];
            };
            server_tools_per_call?: {
                [key: string]: string;
            };
            blocking?: null | string[];
            left_out?: null | string[];
        };
        /** PriceCatalogImportRequest */
        PriceCatalogImportRequest: {
            source?: string;
            ids: null | string[];
            replace?: boolean;
            accept_partial?: boolean;
            reasoning_included?: boolean;
            dry_run?: boolean;
            discounts?: null | {
                id: string;
                /** Format: int64 */
                percent_basis_points: number;
                effective_from: string;
                effective_until?: null | string;
                note?: string;
            }[];
        };
        /** PriceCatalogImportResponse */
        PriceCatalogImportResponse: {
            source: string;
            dry_run: boolean;
            imported: number;
            results: null | {
                catalog_id: string;
                price_id?: string;
                action: string;
                error?: string;
                warnings?: null | string[];
            }[];
        };
        /** PriceCatalogSearchResponse */
        PriceCatalogSearchResponse: {
            source: string;
            sources: null | string[];
            providers: null | string[];
            meta: {
                catalog: string;
                commit: string;
                retrieved_at: string;
                source_url: string;
                license: string;
                upstream_sha256: string;
                generator: string;
            };
            total: number;
            entries: null | {
                provider: string;
                model: string;
                mode: string;
                /** Format: int64 */
                context_window?: number;
                /** Format: int64 */
                max_output_tokens?: number;
                source?: string;
                upstream: string;
                per_mtok: {
                    input?: string;
                    output?: string;
                    cache_read?: string;
                    cache_write?: string;
                    cache_write_1h?: string;
                    input_audio?: string;
                    input_image?: string;
                    input_video?: string;
                    output_audio?: string;
                    output_image?: string;
                    tiers?: null | {
                        /** Format: int64 */
                        above_input_tokens: number;
                        rates: {
                            cache_read?: string;
                            cache_write?: string;
                            cache_write_1h?: string;
                            input?: string;
                            input_audio?: string;
                            input_image?: string;
                            input_video?: string;
                            output?: string;
                            output_audio?: string;
                            output_image?: string;
                        };
                    }[];
                };
                batch_per_mtok?: null | {
                    input?: string;
                    output?: string;
                    cache_read?: string;
                    cache_write?: string;
                    cache_write_1h?: string;
                    input_audio?: string;
                    input_image?: string;
                    input_video?: string;
                    output_audio?: string;
                    output_image?: string;
                    tiers?: null | {
                        /** Format: int64 */
                        above_input_tokens: number;
                        rates: {
                            cache_read?: string;
                            cache_write?: string;
                            cache_write_1h?: string;
                            input?: string;
                            input_audio?: string;
                            input_image?: string;
                            input_video?: string;
                            output?: string;
                            output_audio?: string;
                            output_image?: string;
                        };
                    }[];
                };
                priority_per_mtok?: null | {
                    input?: string;
                    output?: string;
                    cache_read?: string;
                    cache_write?: string;
                    cache_write_1h?: string;
                    input_audio?: string;
                    input_image?: string;
                    input_video?: string;
                    output_audio?: string;
                    output_image?: string;
                    tiers?: null | {
                        /** Format: int64 */
                        above_input_tokens: number;
                        rates: {
                            cache_read?: string;
                            cache_write?: string;
                            cache_write_1h?: string;
                            input?: string;
                            input_audio?: string;
                            input_image?: string;
                            input_video?: string;
                            output?: string;
                            output_audio?: string;
                            output_image?: string;
                        };
                    }[];
                };
                flex_per_mtok?: null | {
                    input?: string;
                    output?: string;
                    cache_read?: string;
                    cache_write?: string;
                    cache_write_1h?: string;
                    input_audio?: string;
                    input_image?: string;
                    input_video?: string;
                    output_audio?: string;
                    output_image?: string;
                    tiers?: null | {
                        /** Format: int64 */
                        above_input_tokens: number;
                        rates: {
                            cache_read?: string;
                            cache_write?: string;
                            cache_write_1h?: string;
                            input?: string;
                            input_audio?: string;
                            input_image?: string;
                            input_video?: string;
                            output?: string;
                            output_audio?: string;
                            output_image?: string;
                        };
                    }[];
                };
                server_tools_per_call?: {
                    [key: string]: string;
                };
                blocking?: null | string[];
                left_out?: null | string[];
            }[];
        };
        /** ProductivityReportRequest */
        ProductivityReportRequest: {
            plane?: string;
            provider?: string;
            model_id?: string;
            access_point_id?: string;
            request_id?: string;
            parent_request_id?: string;
            client_request_id?: string;
            trace_id?: string;
            session_id?: string;
            harness?: string;
            harness_version?: string;
            workflow_loop?: string;
            started_at?: null | string;
            finished_at?: null | string;
            productivity?: null | {
                /** Format: int64 */
                tool_calls_accepted?: null | number;
                /** Format: int64 */
                tool_calls_modified?: null | number;
                /** Format: int64 */
                tool_calls_rejected?: null | number;
                pr_correlation_id?: string;
                pr_state?: string;
            };
            /** Format: int64 */
            tool_calls_accepted?: null | number;
            /** Format: int64 */
            tool_calls_modified?: null | number;
            /** Format: int64 */
            tool_calls_rejected?: null | number;
            pr_correlation_id?: string;
            pr_state?: string;
        };
        /** PutMemoryEntryRequest */
        PutMemoryEntryRequest: {
            value?: unknown;
            text?: string;
            tags?: {
                [key: string]: string;
            };
            embedding?: null | number[];
            ttl_seconds?: number;
            expires_at?: null | string;
            /** Format: uint64 */
            expected_revision?: null | number;
        };
        /** ReadinessReport */
        ReadinessReport: {
            status: string;
            error?: string;
            probes?: null | {
                name: string;
                healthy: boolean;
                status?: string;
                detail?: string;
            }[];
        };
        /** RecordSkillInvocationRequest */
        RecordSkillInvocationRequest: {
            started_at?: string;
            span_id?: string;
            parent_span_id?: string;
            agent_id: string;
            instance_id: string;
            skill_name: string;
            user_id?: string;
            status?: string;
            /** Format: int64 */
            duration_ms?: number;
            error?: string;
            trace_id?: string;
        };
        /** RequestExplanation */
        RequestExplanation: {
            request_id: string;
            exchanges: null | {
                record_id: string;
                request_id: string;
                parent_request_id?: string;
                root_request_id?: string;
                delegation_run_id?: string;
                plane: string;
                operation: string;
                status: string;
                error_class?: string;
                policy_id?: string;
                policy_rule?: string;
                audit_policy_rules?: null | string[];
                approval_id?: string;
                dispatch: string;
                delivery: string;
                provider_status?: number;
                usage_bound: string;
                usage?: null | {
                    /** Format: int64 */
                    input_tokens: null | number;
                    /** Format: int64 */
                    output_tokens: null | number;
                    /** Format: int64 */
                    cache_read_tokens: null | number;
                    /** Format: int64 */
                    cache_write_tokens: null | number;
                    /** Format: int64 */
                    reasoning_tokens: null | number;
                    /** Format: int64 */
                    total_tokens: null | number;
                    /** Format: int64 */
                    input_text_tokens?: null | number;
                    /** Format: int64 */
                    input_audio_tokens?: null | number;
                    /** Format: int64 */
                    input_image_tokens?: null | number;
                    /** Format: int64 */
                    input_video_tokens?: null | number;
                    /** Format: int64 */
                    output_text_tokens?: null | number;
                    /** Format: int64 */
                    output_audio_tokens?: null | number;
                    /** Format: int64 */
                    output_image_tokens?: null | number;
                    /** Format: int64 */
                    audio_input_milliseconds?: null | number;
                    /** Format: int64 */
                    voice_session_milliseconds?: null | number;
                    /** Format: int64 */
                    video_output_milliseconds?: null | number;
                    /** Format: int64 */
                    generated_images?: null | number;
                    /** Format: int64 */
                    tool_response_bytes?: null | number;
                    /** Format: int64 */
                    tool_duration_milliseconds?: null | number;
                    /** Format: int64 */
                    cache_write_5m_tokens?: null | number;
                    /** Format: int64 */
                    cache_write_1h_tokens?: null | number;
                    /** Format: int64 */
                    cache_write_30m_tokens?: null | number;
                    /** Format: int64 */
                    cache_write_12h_tokens?: null | number;
                    /** Format: int64 */
                    tool_use_prompt_tokens?: null | number;
                };
                inspection?: null | {
                    decision: string;
                    uninspected_parts: number;
                    omitted_results?: number;
                    response_withheld?: null | boolean;
                    fail_open_used?: boolean;
                    results: null | {
                        /** Format: uint64 */
                        policy_revision?: number;
                        id: string;
                        type: string;
                        phase: string;
                        decision: string;
                        rules?: null | {
                            id: string;
                            count: number;
                        }[];
                        /** Format: int64 */
                        duration_ms: number;
                        fail_open_used?: boolean;
                        shadow?: boolean;
                    }[];
                };
                attempt_id?: string;
                quota_state: string;
                attempts?: null | {
                    surface_ref?: string;
                    native_model?: string;
                    outcome: string;
                    upstream_status?: number;
                    /** Format: int64 */
                    retry_after_ms?: null | number;
                    /** Format: int64 */
                    duration_ms: number;
                    breaker_state?: string;
                    reason?: string;
                }[];
            }[];
            attestations?: null | {
                id: string;
                tenant_id: string;
                run_id?: string;
                request_id?: string;
                access_point_id?: string;
                canonical_uri?: string;
                principal_id?: string;
                actor_id?: string;
                workspace: {
                    before_tree_hash?: string;
                    after_tree_hash?: string;
                    diff_digest?: string;
                    snapshot_id?: string;
                    parent_snapshot_id?: string;
                    changed_files?: null | number;
                    added_files?: null | number;
                    modified_files?: null | number;
                    deleted_files?: null | number;
                };
                sandbox: {
                    runtime: string;
                    isolation_level: string;
                    network_policy: string;
                    seccomp_enforced?: null | boolean;
                    read_only_base?: null | boolean;
                };
                runner_key_id?: string;
                runner_public_key_pem?: string;
                runner_signature?: string;
                signature_status: string;
                attestation_hash: string;
                created_at: string;
                /** Format: uint64 */
                revision: number;
            }[];
            truncated: boolean;
        };
        /** ResponseCache */
        ResponseCache: {
            ttl: string;
            scope?: string;
            /** Format: int64 */
            max_entry_bytes?: number;
        };
        /** RoutingBackend */
        RoutingBackend: {
            surface_ref: string;
            native_model: string;
            bridge?: string;
            weight?: null | number;
            priority?: number;
        };
        /** RunsHealth */
        RunsHealth: {
            last_ingest_at?: null | string;
            has_runs?: null | boolean;
            tape_instances_count?: null | number;
            operator_actions_available?: null | boolean;
            now: string;
        };
        /** RunsPage */
        RunsPage: {
            runs: null | {
                run_id: string;
                tenant_id: string;
                agent_id: string;
                plane: string;
                actor: string;
                subject: string;
                aiplex_instance_id?: string;
                status: string;
                started_at: string;
                ended_at?: null | string;
                /** Format: int64 */
                decisions_count: number;
                /** Format: int64 */
                effects_count: number;
                /** Format: int64 */
                unknown_effects: number;
                /** Format: int64 */
                obligations: number;
                /** Format: int64 */
                policy_violations: number;
                budget_usd_charged: number;
                budget_charged?: null | {
                    basis: string;
                    currency?: string;
                    amount?: string;
                    scale: number;
                    exact?: string;
                    price_id?: string;
                    backfilled_at?: null | string;
                    gross_amount?: string;
                    gross_exact?: string;
                    /** Format: int64 */
                    discount_basis_points?: number;
                    discount_id?: string;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                    /** @description gross_amount as an exact decimal at scale (derived). */
                    gross_amount_decimal?: string;
                };
                compacted: boolean;
                compacted_at?: null | string;
                retained_until?: null | string;
            }[];
            scanned: number;
            truncated: boolean;
            next_cursor?: string;
        };
        /** SandboxLease */
        SandboxLease: {
            attempt_id?: string;
            parent_id?: string;
            /** Format: uint64 */
            parent_generation?: number;
            provider?: string;
            image_digest?: string;
            egress_digest?: string;
            /** Format: int64 */
            cpu_millis?: number;
            /** Format: int64 */
            memory_mib?: number;
            /** Format: int64 */
            storage_mib?: number;
            /** Format: int64 */
            lifetime_seconds?: number;
            id?: string;
            /** Format: uint64 */
            generation?: number;
            runtime_id?: string;
            receipt?: null | {
                id: string;
                runtime_id?: string;
                outcome: string;
                /** Format: int64 */
                cpu_millis_seconds?: null | number;
                /** Format: int64 */
                storage_bytes_seconds?: null | number;
            };
            actor: string;
            state: string;
            /** Format: uint64 */
            policy_revision: number;
            reserved_at: string;
            expires_at: string;
            activated_at?: null | string;
            settled_at?: null | string;
            /** Format: int64 */
            wall_seconds?: null | number;
            unknown_receipt?: null | {
                id: string;
                runtime_id?: string;
                outcome: string;
                /** Format: int64 */
                cpu_millis_seconds?: null | number;
                /** Format: int64 */
                storage_bytes_seconds?: null | number;
            };
        };
        /** SandboxLeaseList */
        SandboxLeaseList: {
            leases: null | {
                attempt_id?: string;
                parent_id?: string;
                /** Format: uint64 */
                parent_generation?: number;
                provider?: string;
                image_digest?: string;
                egress_digest?: string;
                /** Format: int64 */
                cpu_millis?: number;
                /** Format: int64 */
                memory_mib?: number;
                /** Format: int64 */
                storage_mib?: number;
                /** Format: int64 */
                lifetime_seconds?: number;
                id?: string;
                /** Format: uint64 */
                generation?: number;
                runtime_id?: string;
                receipt?: null | {
                    id: string;
                    runtime_id?: string;
                    outcome: string;
                    /** Format: int64 */
                    cpu_millis_seconds?: null | number;
                    /** Format: int64 */
                    storage_bytes_seconds?: null | number;
                };
                actor: string;
                state: string;
                /** Format: uint64 */
                policy_revision: number;
                reserved_at: string;
                expires_at: string;
                activated_at?: null | string;
                settled_at?: null | string;
                /** Format: int64 */
                wall_seconds?: null | number;
                unknown_receipt?: null | {
                    id: string;
                    runtime_id?: string;
                    outcome: string;
                    /** Format: int64 */
                    cpu_millis_seconds?: null | number;
                    /** Format: int64 */
                    storage_bytes_seconds?: null | number;
                };
            }[];
        };
        /** SandboxPolicy */
        SandboxPolicy: {
            /** Format: uint64 */
            revision?: number;
            /** Format: int64 */
            max_concurrent: number;
            /** Format: int64 */
            max_per_actor?: number;
            /** Format: int64 */
            max_cpu_millis: number;
            /** Format: int64 */
            max_memory_mib: number;
            /** Format: int64 */
            max_storage_mib?: number;
            /** Format: int64 */
            max_lifetime_seconds: number;
            providers: null | string[];
            image_digests?: null | string[];
            egress_digests?: null | string[];
        };
        /** SandboxRequest */
        SandboxRequest: {
            attempt_id?: string;
            parent_id?: string;
            /** Format: uint64 */
            parent_generation?: number;
            provider?: string;
            image_digest?: string;
            egress_digest?: string;
            /** Format: int64 */
            cpu_millis?: number;
            /** Format: int64 */
            memory_mib?: number;
            /** Format: int64 */
            storage_mib?: number;
            /** Format: int64 */
            lifetime_seconds?: number;
            id?: string;
            /** Format: uint64 */
            generation?: number;
            runtime_id?: string;
            receipt?: null | {
                id: string;
                runtime_id?: string;
                outcome: string;
                /** Format: int64 */
                cpu_millis_seconds?: null | number;
                /** Format: int64 */
                storage_bytes_seconds?: null | number;
            };
        };
        /** SearchMemoryRequest */
        SearchMemoryRequest: {
            query?: string;
            query_embedding?: null | number[];
            prefix?: string;
            tag?: string;
            tags?: {
                [key: string]: string;
            };
            limit?: number;
        };
        /** SearchMemoryResponse */
        SearchMemoryResponse: {
            results: null | {
                score: number;
                entry: null | {
                    tenant_id?: string;
                    namespace: string;
                    key: string;
                    value?: unknown;
                    text?: string;
                    tags?: {
                        [key: string]: string;
                    };
                    embedding?: null | number[];
                    content_digest: string;
                    written_by_principal?: string;
                    written_by_actor?: string;
                    written_by_kind?: string;
                    source_request_id?: string;
                    created_at: string;
                    updated_at: string;
                    expires_at?: null | string;
                    /** Format: uint64 */
                    revision: number;
                };
            }[];
        };
        /** SharedAgent */
        SharedAgent: {
            id: string;
            tenant_id: string;
            name: string;
            description?: string;
            tags?: {
                [key: string]: string;
            };
            owner: {
                principal_id?: string;
                group?: string;
                agent_id?: string;
            };
            visibility: string;
            grants?: null | {
                id?: string;
                subject_kind: string;
                subject: string;
                verbs: null | string[];
                pinned_version?: string;
                pinned_digest?: string;
                min_trust_tier?: string;
                expires_at?: null | string;
                granted_by?: string;
                granted_at?: string;
            }[];
            provenance: {
                created_by_principal_id?: string;
                created_by_agent_id?: string;
                created_by_caller_kind?: string;
                created_at: string;
                forked_from?: null | {
                    resource_kind: string;
                    resource_id: string;
                    version?: string;
                    digest?: string;
                    owner_principal_id?: string;
                };
            };
            latest_version: string;
            latest_digest: string;
            versions?: null | {
                version: string;
                digest: string;
                published_by?: string;
                published_at: string;
                notes?: string;
            }[];
            /** Format: uint64 */
            revision: number;
            updated_at: string;
            version?: string;
            digest?: string;
            spec?: null | {
                name: string;
                description?: string;
                instructions?: string;
                model?: string;
                access_point_id?: string;
                delegate_connection_id?: string;
                delegation?: null | {
                    children: null | {
                        agent_id: string;
                        digest: string;
                    }[];
                    max_cost_usd?: string;
                };
                skill_refs?: null | {
                    skill_id: string;
                    version?: string;
                    digest?: string;
                    min_trust_tier?: string;
                }[];
                tool_refs?: null | string[];
                subagent_refs?: null | string[];
                max_tokens?: number;
                temperature?: null | number;
                input_schema?: {
                    [key: string]: unknown;
                };
                output_schema?: {
                    [key: string]: unknown;
                };
                tags?: {
                    [key: string]: string;
                };
            };
            trust: {
                tier: string;
                digest?: string;
                attested: boolean;
                attested_by?: string;
                quarantined: boolean;
                quarantine_reason?: string;
                /** Format: int64 */
                total_managed_uses: number;
                /** Format: int64 */
                deduplicated_uses: number;
                /** Format: int64 */
                self_uses: number;
                /** Format: int64 */
                distinct_principals: number;
                /** Format: int64 */
                distinct_non_owner_principals: number;
                /** Format: int64 */
                distinct_workforce_users: number;
                /** Format: int64 */
                distinct_groups?: null | number;
                /** Format: int64 */
                errors: number;
                /** Format: int64 */
                denied: number;
                /** Format: int64 */
                consecutive_errors: number;
                success_rate?: null | number;
                wilson_lower_bound?: null | number;
                trust_score?: null | number;
                /** Format: int64 */
                positive_feedback_principals: number;
                /** Format: int64 */
                negative_feedback_principals: number;
                /** Format: int64 */
                reported_uses_advisory: number;
                /** Format: int64 */
                prior_lineage_uses: number;
            };
        };
        /** SharedAgentInvokeInput */
        SharedAgentInvokeInput: {
            input?: string;
            messages?: null | {
                [key: string]: unknown;
            }[];
            operation?: string;
            payload?: unknown;
            session_id?: string;
            version?: string;
            digest?: string;
        };
        /** SharedAgentInvokeResult */
        SharedAgentInvokeResult: {
            root_request_id?: string;
            delegation_run_id?: string;
            children?: null | {
                agent_id: string;
                digest: string;
                request_id: string;
            }[];
            agent_id: string;
            version: string;
            digest: string;
            request_id: string;
            model?: string;
            delegate_connection_id?: string;
            skill_digests?: {
                [key: string]: string;
            };
            output: string;
            response?: unknown;
            trust: {
                tier: string;
                digest?: string;
                attested: boolean;
                attested_by?: string;
                quarantined: boolean;
                quarantine_reason?: string;
                /** Format: int64 */
                total_managed_uses: number;
                /** Format: int64 */
                deduplicated_uses: number;
                /** Format: int64 */
                self_uses: number;
                /** Format: int64 */
                distinct_principals: number;
                /** Format: int64 */
                distinct_non_owner_principals: number;
                /** Format: int64 */
                distinct_workforce_users: number;
                /** Format: int64 */
                distinct_groups?: null | number;
                /** Format: int64 */
                errors: number;
                /** Format: int64 */
                denied: number;
                /** Format: int64 */
                consecutive_errors: number;
                success_rate?: null | number;
                wilson_lower_bound?: null | number;
                trust_score?: null | number;
                /** Format: int64 */
                positive_feedback_principals: number;
                /** Format: int64 */
                negative_feedback_principals: number;
                /** Format: int64 */
                reported_uses_advisory: number;
                /** Format: int64 */
                prior_lineage_uses: number;
            };
        };
        SharedAgentList: {
            shared_agents: components["schemas"]["SharedAgent"][] | null;
        };
        /** SignalRunRequest */
        SignalRunRequest: {
            gate_name: string;
            resolution_json?: string;
        };
        /** Simulation */
        Simulation: {
            access_point_id: string;
            model: string;
            /** @enum {string} */
            strategy: "priority" | "weighted" | "lowest_cost";
            /** @enum {string} */
            outcome: "eligible" | "blocked" | "uncertain";
            candidates: {
                surface_ref: string;
                native_model: string;
                operation: string;
                reason: string;
                /** @enum {string} */
                breaker: "closed" | "open" | "half_open" | "disabled";
                /** @enum {string} */
                decision: "eligible" | "blocked" | "uncertain";
                explanation: string;
                code?: string;
                policy_id?: string;
                rule_id?: string;
                budget_ids: string[];
                budget_known: boolean;
                price_known: boolean;
                price_amount?: string;
                price_currency?: string;
                verified_baic_version?: string;
            }[];
            notes: string[];
        };
        /** SimulationRequest */
        SimulationRequest: {
            model: string;
            candidate?: null | {
                id?: string;
                description?: string;
                scope: {
                    kind: string;
                    id?: string;
                };
                planes?: null | string[];
                mode: string;
                default_effect?: string;
                subjects?: null | {
                    any?: boolean;
                    principals?: null | string[];
                    subjects?: null | string[];
                    groups?: null | {
                        source?: string;
                        id: string;
                    }[];
                    roles?: null | string[];
                    workloads?: null | string[];
                    scopes?: null | string[];
                };
                rules?: null | {
                    id: string;
                    description?: string;
                    planes?: null | string[];
                    effect: string;
                    approval?: null | {
                        ttl_seconds?: number;
                        max_uses?: number;
                        approver_roles?: null | string[];
                        approver_groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        require_justification?: boolean;
                    };
                    subjects?: {
                        any?: boolean;
                        principals?: null | string[];
                        subjects?: null | string[];
                        groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        roles?: null | string[];
                        workloads?: null | string[];
                        scopes?: null | string[];
                    };
                    except?: null | {
                        any?: boolean;
                        principals?: null | string[];
                        subjects?: null | string[];
                        groups?: null | {
                            source?: string;
                            id: string;
                        }[];
                        roles?: null | string[];
                        workloads?: null | string[];
                        scopes?: null | string[];
                    };
                    targets?: {
                        any?: boolean;
                        models?: null | string[];
                        native_models?: null | string[];
                        providers?: null | string[];
                        surfaces?: null | string[];
                        protocols?: null | string[];
                        operations?: null | string[];
                        model_labels?: {
                            [key: string]: null | string[];
                        };
                        connections?: null | string[];
                        tools?: null | string[];
                        tool_sets?: null | string[];
                        skills?: null | string[];
                        agents?: null | string[];
                        access_points?: null | string[];
                    };
                    when?: string;
                    message?: string;
                    expires_at?: null | string;
                }[];
                expires_at?: null | string;
            };
            expected_baic_version?: string;
        };
        /** SkillInvocation */
        SkillInvocation: {
            reported_by?: string;
            reported_at: string;
            id: string;
            agent_id: string;
            instance_id: string;
            skill_name: string;
            user_id?: string;
            status: string;
            started_at: string;
            /** Format: int64 */
            duration_ms?: number;
            error?: string;
            trace_id?: string;
            span_id?: string;
            parent_span_id?: string;
        };
        SkillInvocationList: components["schemas"]["SkillInvocation"][] | null;
        /** SubsystemProbe */
        SubsystemProbe: {
            name: string;
            healthy: boolean;
            status?: string;
            detail?: string;
        };
        /** TenantListResponse */
        TenantListResponse: {
            tenants: null | {
                id: string;
                /** Format: uint64 */
                revision: number;
                registered: boolean;
                is_home: boolean;
                spec: {
                    id: string;
                    display_name: string;
                    description?: string;
                    status: string;
                    isolation_tier: string;
                    allowed_domains?: null | string[];
                    default_budget_usd?: string;
                    contact_email?: string;
                    self_service_topup_url?: string;
                    tags?: {
                        [key: string]: string;
                    };
                    created_at?: string;
                    updated_at?: string;
                };
                counts: {
                    access_points: number;
                    access_policies: number;
                    budgets: number;
                    model_surfaces: number;
                    tool_connections: number;
                    agent_connections: number;
                    hook_policies: number;
                    alert_webhooks: number;
                };
                usage_24h?: null | {
                    /** Format: int64 */
                    requests: number;
                    /** Format: int64 */
                    denied: number;
                    /** Format: int64 */
                    errors: number;
                    /** Format: int64 */
                    unknown_cost_records: number;
                    cost_totals: null | {
                        currency: string;
                        basis: string;
                        amount: string;
                        scale: number;
                        /** Format: int64 */
                        records: number;
                        exact?: string;
                        gross_amount?: string;
                        gross_exact?: string;
                        /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                        amount_decimal?: string;
                        /** @description gross_amount as an exact decimal at scale (derived). */
                        gross_amount_decimal?: string;
                    }[];
                };
            }[];
            tenancy_mode: string;
            home_tenant?: string;
        };
        /** TenantSpec */
        TenantSpec: {
            id: string;
            display_name: string;
            description?: string;
            status: string;
            isolation_tier: string;
            allowed_domains?: null | string[];
            default_budget_usd?: string;
            contact_email?: string;
            self_service_topup_url?: string;
            tags?: {
                [key: string]: string;
            };
            created_at?: string;
            updated_at?: string;
        };
        /** TenantSummary */
        TenantSummary: {
            tenant: {
                id: string;
                /** Format: uint64 */
                revision: number;
                registered: boolean;
                is_home: boolean;
                spec: {
                    id: string;
                    display_name: string;
                    description?: string;
                    status: string;
                    isolation_tier: string;
                    allowed_domains?: null | string[];
                    default_budget_usd?: string;
                    contact_email?: string;
                    self_service_topup_url?: string;
                    tags?: {
                        [key: string]: string;
                    };
                    created_at?: string;
                    updated_at?: string;
                };
                counts: {
                    access_points: number;
                    access_policies: number;
                    budgets: number;
                    model_surfaces: number;
                    tool_connections: number;
                    agent_connections: number;
                    hook_policies: number;
                    alert_webhooks: number;
                };
                usage_24h?: null | {
                    /** Format: int64 */
                    requests: number;
                    /** Format: int64 */
                    denied: number;
                    /** Format: int64 */
                    errors: number;
                    /** Format: int64 */
                    unknown_cost_records: number;
                    cost_totals: null | {
                        currency: string;
                        basis: string;
                        amount: string;
                        scale: number;
                        /** Format: int64 */
                        records: number;
                        exact?: string;
                        gross_amount?: string;
                        gross_exact?: string;
                        /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                        amount_decimal?: string;
                        /** @description gross_amount as an exact decimal at scale (derived). */
                        gross_amount_decimal?: string;
                    }[];
                };
            };
            access_points: null | string[];
            budgets: null | string[];
            recent_audit?: null | {
                id: string;
                timestamp: string;
                tenant_id: string;
                principal_id: string;
                actor_id?: string;
                method: string;
                path: string;
                action: string;
                resource_kind: string;
                resource_id?: string;
                status_code: number;
                /** Format: int64 */
                duration_ms: number;
                request_id?: string;
                trace_id?: string;
                summary?: string;
                /** Format: uint64 */
                chain_seq?: number;
                prev_hash?: string;
                entry_hash?: string;
                canonical_uri?: string;
            }[];
        };
        /** TenantView */
        TenantView: {
            id: string;
            /** Format: uint64 */
            revision: number;
            registered: boolean;
            is_home: boolean;
            spec: {
                id: string;
                display_name: string;
                description?: string;
                status: string;
                isolation_tier: string;
                allowed_domains?: null | string[];
                default_budget_usd?: string;
                contact_email?: string;
                self_service_topup_url?: string;
                tags?: {
                    [key: string]: string;
                };
                created_at?: string;
                updated_at?: string;
            };
            counts: {
                access_points: number;
                budgets: number;
                model_surfaces: number;
                tool_connections: number;
                agent_connections: number;
                hook_policies: number;
                access_policies: number;
                alert_webhooks: number;
            };
            usage_24h?: null | {
                /** Format: int64 */
                requests: number;
                /** Format: int64 */
                denied: number;
                /** Format: int64 */
                errors: number;
                /** Format: int64 */
                unknown_cost_records: number;
                cost_totals: null | {
                    currency: string;
                    basis: string;
                    amount: string;
                    scale: number;
                    /** Format: int64 */
                    records: number;
                    exact?: string;
                    gross_amount?: string;
                    gross_exact?: string;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                    /** @description gross_amount as an exact decimal at scale (derived). */
                    gross_amount_decimal?: string;
                }[];
            };
        };
        /** ToolAuthorizationChallenge */
        ToolAuthorizationChallenge: {
            flow_id: string;
            authorization_url: string;
            expires_at: string;
        };
        /** ToolAuthorizationResponse */
        ToolAuthorizationResponse: {
            flow_id: string;
            state: string;
            code: string;
            iss?: string;
        };
        /** ToolAuthorizationSessionInfo */
        ToolAuthorizationSessionInfo: {
            binding: {
                owner: {
                    tenant_id: string;
                    principal_id: string;
                    actor_id?: string;
                };
                connection_id: string;
                /** Format: uint64 */
                connection_revision: number;
                resource: string;
                issuer: string;
                profile_id: string;
            };
            grant_id: string;
            status: string;
            scopes: null | string[];
            created_at: string;
            expires_at: string;
            access_expires_at: string;
        };
        /** ToolAuthorizationStartRequest */
        ToolAuthorizationStartRequest: {
            redirect_uri?: string;
        };
        /** ToolCallRequest */
        ToolCallRequest: {
            jsonrpc: string;
            id: unknown;
            method: string;
            params?: {
                [key: string]: unknown;
            };
        };
        /** ToolCallResult */
        ToolCallResult: {
            content: null | {
                type: string;
                text?: string;
                mimeType?: string;
            }[];
            isError?: boolean;
        };
        /** ToolConnection */
        ToolConnection: {
            id: string;
            resource_url?: string;
            issuer?: string;
            client_registration_ref?: string;
            client?: null | {
                id: string;
                name: string;
                redirect_uris: null | string[];
                application_type: string;
                metadata_url?: string;
                scopes?: null | string[];
                refresh_tokens?: boolean;
            };
            network_profile_ref?: string;
            execution?: null | {
                id?: string;
                endpoint?: string;
                identity_ref: string;
                credential_mode?: string;
                allowed_tools?: null | string[];
                protocol_version?: string;
                mode?: string;
                /** Format: int64 */
                max_response_bytes?: number;
                /** Format: int64 */
                max_duration_seconds?: number;
            };
            auth?: null | {
                type: string;
                in?: string;
                name?: string;
                prefix?: string;
                secret_ref?: string;
                username?: string;
                token_endpoint?: string;
                client_id?: string;
                client_secret_ref?: string;
                client_auth_method?: string;
                scopes?: null | string[];
                resource?: string;
                audience?: string;
                subject_token_type?: string;
                requested_token_type?: string;
                identity_ref?: string;
            };
            tools?: null | {
                allow?: null | string[];
                deny?: null | string[];
                read_only?: boolean;
                rules?: null | {
                    id: string;
                    description?: string;
                    when: string;
                    effect: string;
                    message?: string;
                }[];
            };
            schema_pin?: null | {
                mode?: string;
                pins?: {
                    [key: string]: string;
                };
            };
            provenance?: null | {
                registry: string;
                name: string;
                version: string;
                retrieved_at: string;
                sha256: string;
            };
        };
        /** ToolConnectionRecord */
        ToolConnectionRecord: {
            /** Format: uint64 */
            revision: number;
            id: string;
            resource_url?: string;
            issuer?: string;
            client_registration_ref?: string;
            client?: null | {
                id: string;
                name: string;
                redirect_uris: null | string[];
                application_type: string;
                metadata_url?: string;
                scopes?: null | string[];
                refresh_tokens?: boolean;
            };
            network_profile_ref?: string;
            execution?: null | {
                id?: string;
                endpoint?: string;
                identity_ref: string;
                credential_mode?: string;
                allowed_tools?: null | string[];
                protocol_version?: string;
                mode?: string;
                /** Format: int64 */
                max_response_bytes?: number;
                /** Format: int64 */
                max_duration_seconds?: number;
            };
            auth?: null | {
                type: string;
                in?: string;
                name?: string;
                prefix?: string;
                secret_ref?: string;
                username?: string;
                token_endpoint?: string;
                client_id?: string;
                client_secret_ref?: string;
                client_auth_method?: string;
                scopes?: null | string[];
                resource?: string;
                audience?: string;
                subject_token_type?: string;
                requested_token_type?: string;
                identity_ref?: string;
            };
            tools?: null | {
                allow?: null | string[];
                deny?: null | string[];
                read_only?: boolean;
                rules?: null | {
                    id: string;
                    description?: string;
                    when: string;
                    effect: string;
                    message?: string;
                }[];
            };
            schema_pin?: null | {
                mode?: string;
                pins?: {
                    [key: string]: string;
                };
            };
            provenance?: null | {
                registry: string;
                name: string;
                version: string;
                retrieved_at: string;
                sha256: string;
            };
        };
        /** ToolRulesTestRequest */
        ToolRulesTestRequest: {
            tool: string;
            args?: unknown;
            subject: {
                kind?: string;
                principal?: string;
                groups?: null | string[];
                groups_known?: null | boolean;
                agent?: string;
                client?: string;
            };
            access_point?: string;
            annotations?: null | {
                read_only?: null | boolean;
                destructive?: null | boolean;
                idempotent?: null | boolean;
                open_world?: null | boolean;
            };
            rules?: null | {
                id: string;
                description?: string;
                when: string;
                effect: string;
                message?: string;
            }[];
            time?: string;
        };
        /** ToolRulesTestResult */
        ToolRulesTestResult: {
            connection: string;
            tool: string;
            decision: string;
            error_class?: string;
            reason?: string;
            rule?: string;
            message?: string;
            trace: null | {
                set: string;
                id: string;
                effect: string;
                result: string;
                error?: string;
            }[];
            list_hidden: boolean;
            note: string;
        };
        /** TopUpRequest */
        TopUpRequest: {
            id: string;
            tenant_id: string;
            budget_id: string;
            override_group?: string;
            scope_key: string;
            principal_id: string;
            principal_display?: string;
            window_id?: string;
            window_start?: string;
            window_end?: string;
            unit: string;
            currency?: string;
            requested_amount: string;
            approved_amount?: string;
            justification: string;
            survey_responses?: {
                [key: string]: string;
            };
            approver_groups?: null | string[];
            approver_roles?: null | string[];
            status: string;
            pending_decision?: string;
            created_at: string;
            updated_at: string;
            expires_at: string;
            decided_by?: string;
            decided_at?: null | string;
            approver_note?: string;
            adjustment_id?: string;
            adjustment_entry_id?: string;
            receipt?: null | {
                key_id?: string;
                payload_sha256?: string;
                signature?: string;
                signed: boolean;
                recorded_at: string;
            };
            /** Format: uint64 */
            revision?: number;
        };
        TopUpRequestList: {
            top_up_requests: components["schemas"]["TopUpRequest"][] | null;
        };
        /** UpdateMemoryNamespaceRequest */
        UpdateMemoryNamespaceRequest: {
            display_name?: null | string;
            description?: null | string;
            max_entries?: null | number;
            max_value_bytes?: null | number;
            default_ttl_seconds?: null | number;
            max_ttl_seconds?: null | number;
            tags?: {
                [key: string]: string;
            };
            clear_tags?: boolean;
            enable_hooks?: null | boolean;
            /** Format: uint64 */
            expected_revision?: number;
        };
        /** UpdateMemorySharesRequest */
        UpdateMemorySharesRequest: {
            /** Format: uint64 */
            expected_revision?: number;
            visibility: string;
            grants?: null | {
                id?: string;
                subject_kind: string;
                subject: string;
                verbs: null | string[];
                pinned_version?: string;
                pinned_digest?: string;
                min_trust_tier?: string;
                expires_at?: null | string;
                granted_by?: string;
                granted_at?: string;
            }[];
            owner?: null | {
                principal_id?: string;
                group?: string;
                agent_id?: string;
            };
        };
        /** UsageCost */
        UsageCost: {
            basis: string;
            currency?: string;
            amount?: string;
            scale?: number;
            exact?: string;
            price_id?: string;
            backfilled_at?: null | string;
            gross_amount?: string;
            gross_exact?: string;
            /** Format: int64 */
            discount_basis_points?: number;
            discount_id?: string;
            /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
            amount_decimal?: string;
            /** @description gross_amount as an exact decimal at scale (derived). */
            gross_amount_decimal?: string;
        };
        /** UsageCounters */
        UsageCounters: {
            /** Format: int64 */
            input_tokens: null | number;
            /** Format: int64 */
            output_tokens: null | number;
            /** Format: int64 */
            cache_read_tokens: null | number;
            /** Format: int64 */
            cache_write_tokens: null | number;
            /** Format: int64 */
            reasoning_tokens: null | number;
            /** Format: int64 */
            total_tokens: null | number;
            /** Format: int64 */
            input_text_tokens?: null | number;
            /** Format: int64 */
            input_audio_tokens?: null | number;
            /** Format: int64 */
            input_image_tokens?: null | number;
            /** Format: int64 */
            input_video_tokens?: null | number;
            /** Format: int64 */
            output_text_tokens?: null | number;
            /** Format: int64 */
            output_audio_tokens?: null | number;
            /** Format: int64 */
            output_image_tokens?: null | number;
            /** Format: int64 */
            audio_input_milliseconds?: null | number;
            /** Format: int64 */
            voice_session_milliseconds?: null | number;
            /** Format: int64 */
            video_output_milliseconds?: null | number;
            /** Format: int64 */
            generated_images?: null | number;
            /** Format: int64 */
            tool_response_bytes?: null | number;
            /** Format: int64 */
            tool_duration_milliseconds?: null | number;
            /** Format: int64 */
            cache_write_5m_tokens?: null | number;
            /** Format: int64 */
            cache_write_1h_tokens?: null | number;
            /** Format: int64 */
            cache_write_30m_tokens?: null | number;
            /** Format: int64 */
            cache_write_12h_tokens?: null | number;
            /** Format: int64 */
            tool_use_prompt_tokens?: null | number;
        };
        /** @description CSV (text/csv) or JSONL (application/x-ndjson) stream depending on the format query parameter. */
        UsageExportOutput: string;
        UsageFilter: {
            access_point_id?: string;
            actor_id?: string;
            actor_origin?: string;
            batch?: boolean;
            billing_tier?: string;
            budget_id?: string;
            caller_kind?: string;
            client_id?: string;
            client_request_id?: string;
            cost_basis?: string;
            error_class?: string;
            harness?: string;
            hook_decision?: string;
            model_id?: string;
            operation?: string;
            parent_request_id?: string;
            plane?: string;
            policy_id?: string;
            policy_rule?: string;
            principal_id?: string;
            provider?: string;
            request_id?: string;
            resource_digest?: string;
            resource_id?: string;
            since?: string;
            skill?: string;
            source?: string;
            status?: string;
            /** @description Encode each pair as tag.<key>=<value>. */
            tags?: {
                [key: string]: string;
            };
            tool_name?: string;
            trace_id?: string;
            until?: string;
            usage_bound?: string;
            workflow_loop?: string;
        };
        /** UsagePage */
        UsagePage: {
            records: null | {
                id: string;
                tenant_id: string;
                started_at: string;
                finished_at: string;
                /** Format: int64 */
                latency_ms: number;
                latency_known?: boolean;
                plane: string;
                provider?: string;
                resource_id?: string;
                resource_version?: string;
                resource_digest?: string;
                operation?: string;
                model_id?: string;
                model_version?: string;
                tool_name?: string;
                skill_name?: string;
                principal_id?: string;
                principal_display?: string;
                actor_id?: string;
                actor_display?: string;
                client_id?: string;
                caller_groups: null | string[];
                access_point_id?: string;
                caller_kind?: string;
                budget_ids?: null | string[];
                request_id?: string;
                parent_request_id?: string;
                root_request_id?: string;
                delegation_run_id?: string;
                trace_id?: string;
                span_id?: string;
                provider_status?: number;
                not_sent?: boolean;
                quota_attempt_id?: string;
                streaming: boolean;
                session?: boolean;
                status: string;
                http_status?: number;
                error_class?: string;
                source: string;
                harness?: string;
                harness_version?: string;
                session_id?: string;
                client_request_id?: string;
                caller_span_id?: string;
                reported_attributes?: {
                    [key: string]: string;
                };
                tags?: {
                    [key: string]: string;
                };
                /** Format: int64 */
                requests: number;
                usage: null | {
                    /** Format: int64 */
                    input_tokens: null | number;
                    /** Format: int64 */
                    output_tokens: null | number;
                    /** Format: int64 */
                    cache_read_tokens: null | number;
                    /** Format: int64 */
                    cache_write_tokens: null | number;
                    /** Format: int64 */
                    reasoning_tokens: null | number;
                    /** Format: int64 */
                    total_tokens: null | number;
                    /** Format: int64 */
                    input_text_tokens?: null | number;
                    /** Format: int64 */
                    input_audio_tokens?: null | number;
                    /** Format: int64 */
                    input_image_tokens?: null | number;
                    /** Format: int64 */
                    input_video_tokens?: null | number;
                    /** Format: int64 */
                    output_text_tokens?: null | number;
                    /** Format: int64 */
                    output_audio_tokens?: null | number;
                    /** Format: int64 */
                    output_image_tokens?: null | number;
                    /** Format: int64 */
                    audio_input_milliseconds?: null | number;
                    /** Format: int64 */
                    voice_session_milliseconds?: null | number;
                    /** Format: int64 */
                    video_output_milliseconds?: null | number;
                    /** Format: int64 */
                    generated_images?: null | number;
                    /** Format: int64 */
                    tool_response_bytes?: null | number;
                    /** Format: int64 */
                    tool_duration_milliseconds?: null | number;
                    /** Format: int64 */
                    cache_write_5m_tokens?: null | number;
                    /** Format: int64 */
                    cache_write_1h_tokens?: null | number;
                    /** Format: int64 */
                    cache_write_30m_tokens?: null | number;
                    /** Format: int64 */
                    cache_write_12h_tokens?: null | number;
                    /** Format: int64 */
                    tool_use_prompt_tokens?: null | number;
                };
                usage_bound?: string;
                batch?: boolean;
                image_size?: string;
                image_quality?: string;
                service_tier?: string;
                server_tools?: {
                    [key: string]: number;
                };
                cost: {
                    basis: string;
                    currency?: string;
                    amount?: string;
                    scale?: number;
                    exact?: string;
                    price_id?: string;
                    backfilled_at?: null | string;
                    gross_amount?: string;
                    gross_exact?: string;
                    /** Format: int64 */
                    discount_basis_points?: number;
                    discount_id?: string;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                    /** @description gross_amount as an exact decimal at scale (derived). */
                    gross_amount_decimal?: string;
                };
                provider_limits?: null | {
                    provider: string;
                    observed_at: string;
                    http_status?: number;
                    classification?: string;
                    /** Format: int64 */
                    retry_after_ms?: null | number;
                    requests?: null | {
                        /** Format: int64 */
                        limit?: null | number;
                        /** Format: int64 */
                        remaining?: null | number;
                        reset_at?: null | string;
                    };
                    tokens?: null | {
                        /** Format: int64 */
                        limit?: null | number;
                        /** Format: int64 */
                        remaining?: null | number;
                        reset_at?: null | string;
                    };
                    input_tokens?: null | {
                        /** Format: int64 */
                        limit?: null | number;
                        /** Format: int64 */
                        remaining?: null | number;
                        reset_at?: null | string;
                    };
                    output_tokens?: null | {
                        /** Format: int64 */
                        limit?: null | number;
                        /** Format: int64 */
                        remaining?: null | number;
                        reset_at?: null | string;
                    };
                };
                hooks?: null | {
                    decision: string;
                    uninspected_parts: number;
                    omitted_results?: number;
                    response_withheld?: null | boolean;
                    fail_open_used?: boolean;
                    results: null | {
                        /** Format: uint64 */
                        policy_revision?: number;
                        id: string;
                        type: string;
                        phase: string;
                        decision: string;
                        rules?: null | {
                            id: string;
                            count: number;
                        }[];
                        /** Format: int64 */
                        duration_ms: number;
                        fail_open_used?: boolean;
                        shadow?: boolean;
                    }[];
                };
                tool_policy_rule?: string;
                policy_id?: string;
                policy_rule?: string;
                audit_policy_rules?: null | string[];
                approval_id?: string;
                attempts?: null | {
                    surface_ref?: string;
                    native_model?: string;
                    outcome: string;
                    upstream_status?: number;
                    /** Format: int64 */
                    retry_after_ms?: null | number;
                    /** Format: int64 */
                    duration_ms: number;
                    breaker_state?: string;
                    reason?: string;
                }[];
                backend?: null | {
                    surface_ref: string;
                    native_model: string;
                };
                routing_strategy?: string;
                cache?: null | {
                    status: string;
                    reason?: string;
                    scope?: string;
                };
                cached_response_usage?: null | {
                    /** Format: int64 */
                    input_tokens: null | number;
                    /** Format: int64 */
                    output_tokens: null | number;
                    /** Format: int64 */
                    cache_read_tokens: null | number;
                    /** Format: int64 */
                    cache_write_tokens: null | number;
                    /** Format: int64 */
                    reasoning_tokens: null | number;
                    /** Format: int64 */
                    total_tokens: null | number;
                    /** Format: int64 */
                    input_text_tokens?: null | number;
                    /** Format: int64 */
                    input_audio_tokens?: null | number;
                    /** Format: int64 */
                    input_image_tokens?: null | number;
                    /** Format: int64 */
                    input_video_tokens?: null | number;
                    /** Format: int64 */
                    output_text_tokens?: null | number;
                    /** Format: int64 */
                    output_audio_tokens?: null | number;
                    /** Format: int64 */
                    output_image_tokens?: null | number;
                    /** Format: int64 */
                    audio_input_milliseconds?: null | number;
                    /** Format: int64 */
                    voice_session_milliseconds?: null | number;
                    /** Format: int64 */
                    video_output_milliseconds?: null | number;
                    /** Format: int64 */
                    generated_images?: null | number;
                    /** Format: int64 */
                    tool_response_bytes?: null | number;
                    /** Format: int64 */
                    tool_duration_milliseconds?: null | number;
                    /** Format: int64 */
                    cache_write_5m_tokens?: null | number;
                    /** Format: int64 */
                    cache_write_1h_tokens?: null | number;
                    /** Format: int64 */
                    cache_write_30m_tokens?: null | number;
                    /** Format: int64 */
                    cache_write_12h_tokens?: null | number;
                    /** Format: int64 */
                    tool_use_prompt_tokens?: null | number;
                };
                billing_tier?: string;
                workflow_loop?: string;
                actor_origin?: string;
                gross_cost_usd?: string;
                net_cost_usd?: string;
                discount_id?: string;
                discount_pct?: string;
                productivity?: null | {
                    /** Format: int64 */
                    tool_calls_accepted?: null | number;
                    /** Format: int64 */
                    tool_calls_modified?: null | number;
                    /** Format: int64 */
                    tool_calls_rejected?: null | number;
                    pr_correlation_id?: string;
                    pr_state?: string;
                };
            }[];
            next_cursor?: string;
            scanned?: number;
        };
        /** UsageRecord */
        UsageRecord: {
            id: string;
            tenant_id: string;
            started_at: string;
            finished_at: string;
            /** Format: int64 */
            latency_ms: number;
            latency_known?: boolean;
            plane: string;
            provider?: string;
            resource_id?: string;
            resource_version?: string;
            resource_digest?: string;
            operation?: string;
            model_id?: string;
            model_version?: string;
            tool_name?: string;
            skill_name?: string;
            principal_id?: string;
            principal_display?: string;
            actor_id?: string;
            actor_display?: string;
            client_id?: string;
            caller_groups: null | string[];
            access_point_id?: string;
            caller_kind?: string;
            budget_ids?: null | string[];
            request_id?: string;
            parent_request_id?: string;
            root_request_id?: string;
            delegation_run_id?: string;
            trace_id?: string;
            span_id?: string;
            provider_status?: number;
            not_sent?: boolean;
            quota_attempt_id?: string;
            streaming: boolean;
            session?: boolean;
            status: string;
            http_status?: number;
            error_class?: string;
            source: string;
            harness?: string;
            harness_version?: string;
            session_id?: string;
            client_request_id?: string;
            caller_span_id?: string;
            reported_attributes?: {
                [key: string]: string;
            };
            tags?: {
                [key: string]: string;
            };
            /** Format: int64 */
            requests: number;
            usage: null | {
                /** Format: int64 */
                input_tokens: null | number;
                /** Format: int64 */
                output_tokens: null | number;
                /** Format: int64 */
                cache_read_tokens: null | number;
                /** Format: int64 */
                cache_write_tokens: null | number;
                /** Format: int64 */
                reasoning_tokens: null | number;
                /** Format: int64 */
                total_tokens: null | number;
                /** Format: int64 */
                input_text_tokens?: null | number;
                /** Format: int64 */
                input_audio_tokens?: null | number;
                /** Format: int64 */
                input_image_tokens?: null | number;
                /** Format: int64 */
                input_video_tokens?: null | number;
                /** Format: int64 */
                output_text_tokens?: null | number;
                /** Format: int64 */
                output_audio_tokens?: null | number;
                /** Format: int64 */
                output_image_tokens?: null | number;
                /** Format: int64 */
                audio_input_milliseconds?: null | number;
                /** Format: int64 */
                voice_session_milliseconds?: null | number;
                /** Format: int64 */
                video_output_milliseconds?: null | number;
                /** Format: int64 */
                generated_images?: null | number;
                /** Format: int64 */
                tool_response_bytes?: null | number;
                /** Format: int64 */
                tool_duration_milliseconds?: null | number;
                /** Format: int64 */
                cache_write_5m_tokens?: null | number;
                /** Format: int64 */
                cache_write_1h_tokens?: null | number;
                /** Format: int64 */
                cache_write_30m_tokens?: null | number;
                /** Format: int64 */
                cache_write_12h_tokens?: null | number;
                /** Format: int64 */
                tool_use_prompt_tokens?: null | number;
            };
            usage_bound?: string;
            batch?: boolean;
            image_size?: string;
            image_quality?: string;
            service_tier?: string;
            server_tools?: {
                [key: string]: number;
            };
            cost: {
                basis: string;
                currency?: string;
                amount?: string;
                scale?: number;
                exact?: string;
                price_id?: string;
                backfilled_at?: null | string;
                gross_amount?: string;
                gross_exact?: string;
                /** Format: int64 */
                discount_basis_points?: number;
                discount_id?: string;
                /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                amount_decimal?: string;
                /** @description gross_amount as an exact decimal at scale (derived). */
                gross_amount_decimal?: string;
            };
            provider_limits?: null | {
                provider: string;
                observed_at: string;
                http_status?: number;
                classification?: string;
                /** Format: int64 */
                retry_after_ms?: null | number;
                requests?: null | {
                    /** Format: int64 */
                    limit?: null | number;
                    /** Format: int64 */
                    remaining?: null | number;
                    reset_at?: null | string;
                };
                tokens?: null | {
                    /** Format: int64 */
                    limit?: null | number;
                    /** Format: int64 */
                    remaining?: null | number;
                    reset_at?: null | string;
                };
                input_tokens?: null | {
                    /** Format: int64 */
                    limit?: null | number;
                    /** Format: int64 */
                    remaining?: null | number;
                    reset_at?: null | string;
                };
                output_tokens?: null | {
                    /** Format: int64 */
                    limit?: null | number;
                    /** Format: int64 */
                    remaining?: null | number;
                    reset_at?: null | string;
                };
            };
            hooks?: null | {
                decision: string;
                uninspected_parts: number;
                omitted_results?: number;
                response_withheld?: null | boolean;
                fail_open_used?: boolean;
                results: null | {
                    /** Format: uint64 */
                    policy_revision?: number;
                    id: string;
                    type: string;
                    phase: string;
                    decision: string;
                    rules?: null | {
                        id: string;
                        count: number;
                    }[];
                    /** Format: int64 */
                    duration_ms: number;
                    fail_open_used?: boolean;
                    shadow?: boolean;
                }[];
            };
            tool_policy_rule?: string;
            policy_id?: string;
            policy_rule?: string;
            audit_policy_rules?: null | string[];
            approval_id?: string;
            attempts?: null | {
                surface_ref?: string;
                native_model?: string;
                outcome: string;
                upstream_status?: number;
                /** Format: int64 */
                retry_after_ms?: null | number;
                /** Format: int64 */
                duration_ms: number;
                breaker_state?: string;
                reason?: string;
            }[];
            backend?: null | {
                surface_ref: string;
                native_model: string;
            };
            routing_strategy?: string;
            cache?: null | {
                status: string;
                reason?: string;
                scope?: string;
            };
            cached_response_usage?: null | {
                /** Format: int64 */
                input_tokens: null | number;
                /** Format: int64 */
                output_tokens: null | number;
                /** Format: int64 */
                cache_read_tokens: null | number;
                /** Format: int64 */
                cache_write_tokens: null | number;
                /** Format: int64 */
                reasoning_tokens: null | number;
                /** Format: int64 */
                total_tokens: null | number;
                /** Format: int64 */
                input_text_tokens?: null | number;
                /** Format: int64 */
                input_audio_tokens?: null | number;
                /** Format: int64 */
                input_image_tokens?: null | number;
                /** Format: int64 */
                input_video_tokens?: null | number;
                /** Format: int64 */
                output_text_tokens?: null | number;
                /** Format: int64 */
                output_audio_tokens?: null | number;
                /** Format: int64 */
                output_image_tokens?: null | number;
                /** Format: int64 */
                audio_input_milliseconds?: null | number;
                /** Format: int64 */
                voice_session_milliseconds?: null | number;
                /** Format: int64 */
                video_output_milliseconds?: null | number;
                /** Format: int64 */
                generated_images?: null | number;
                /** Format: int64 */
                tool_response_bytes?: null | number;
                /** Format: int64 */
                tool_duration_milliseconds?: null | number;
                /** Format: int64 */
                cache_write_5m_tokens?: null | number;
                /** Format: int64 */
                cache_write_1h_tokens?: null | number;
                /** Format: int64 */
                cache_write_30m_tokens?: null | number;
                /** Format: int64 */
                cache_write_12h_tokens?: null | number;
                /** Format: int64 */
                tool_use_prompt_tokens?: null | number;
            };
            billing_tier?: string;
            workflow_loop?: string;
            actor_origin?: string;
            gross_cost_usd?: string;
            net_cost_usd?: string;
            discount_id?: string;
            discount_pct?: string;
            productivity?: null | {
                /** Format: int64 */
                tool_calls_accepted?: null | number;
                /** Format: int64 */
                tool_calls_modified?: null | number;
                /** Format: int64 */
                tool_calls_rejected?: null | number;
                pr_correlation_id?: string;
                pr_state?: string;
            };
        };
        /** UsageRecordDetail */
        UsageRecordDetail: {
            id: string;
            tenant_id: string;
            started_at: string;
            finished_at: string;
            /** Format: int64 */
            latency_ms: number;
            latency_known?: boolean;
            plane: string;
            provider?: string;
            resource_id?: string;
            resource_version?: string;
            resource_digest?: string;
            operation?: string;
            model_id?: string;
            model_version?: string;
            tool_name?: string;
            skill_name?: string;
            principal_id?: string;
            principal_display?: string;
            actor_id?: string;
            actor_display?: string;
            client_id?: string;
            caller_groups: null | string[];
            access_point_id?: string;
            caller_kind?: string;
            budget_ids?: null | string[];
            request_id?: string;
            parent_request_id?: string;
            root_request_id?: string;
            delegation_run_id?: string;
            trace_id?: string;
            span_id?: string;
            provider_status?: number;
            not_sent?: boolean;
            quota_attempt_id?: string;
            streaming: boolean;
            session?: boolean;
            status: string;
            http_status?: number;
            error_class?: string;
            source: string;
            harness?: string;
            harness_version?: string;
            session_id?: string;
            client_request_id?: string;
            caller_span_id?: string;
            reported_attributes?: {
                [key: string]: string;
            };
            tags?: {
                [key: string]: string;
            };
            /** Format: int64 */
            requests: number;
            usage: null | {
                /** Format: int64 */
                input_tokens: null | number;
                /** Format: int64 */
                output_tokens: null | number;
                /** Format: int64 */
                cache_read_tokens: null | number;
                /** Format: int64 */
                cache_write_tokens: null | number;
                /** Format: int64 */
                reasoning_tokens: null | number;
                /** Format: int64 */
                total_tokens: null | number;
                /** Format: int64 */
                input_text_tokens?: null | number;
                /** Format: int64 */
                input_audio_tokens?: null | number;
                /** Format: int64 */
                input_image_tokens?: null | number;
                /** Format: int64 */
                input_video_tokens?: null | number;
                /** Format: int64 */
                output_text_tokens?: null | number;
                /** Format: int64 */
                output_audio_tokens?: null | number;
                /** Format: int64 */
                output_image_tokens?: null | number;
                /** Format: int64 */
                audio_input_milliseconds?: null | number;
                /** Format: int64 */
                voice_session_milliseconds?: null | number;
                /** Format: int64 */
                video_output_milliseconds?: null | number;
                /** Format: int64 */
                generated_images?: null | number;
                /** Format: int64 */
                tool_response_bytes?: null | number;
                /** Format: int64 */
                tool_duration_milliseconds?: null | number;
                /** Format: int64 */
                cache_write_5m_tokens?: null | number;
                /** Format: int64 */
                cache_write_1h_tokens?: null | number;
                /** Format: int64 */
                cache_write_30m_tokens?: null | number;
                /** Format: int64 */
                cache_write_12h_tokens?: null | number;
                /** Format: int64 */
                tool_use_prompt_tokens?: null | number;
            };
            usage_bound?: string;
            batch?: boolean;
            image_size?: string;
            image_quality?: string;
            service_tier?: string;
            server_tools?: {
                [key: string]: number;
            };
            cost: {
                basis: string;
                currency?: string;
                amount?: string;
                scale?: number;
                exact?: string;
                price_id?: string;
                backfilled_at?: null | string;
                gross_amount?: string;
                gross_exact?: string;
                /** Format: int64 */
                discount_basis_points?: number;
                discount_id?: string;
                /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                amount_decimal?: string;
                /** @description gross_amount as an exact decimal at scale (derived). */
                gross_amount_decimal?: string;
            };
            provider_limits?: null | {
                provider: string;
                observed_at: string;
                http_status?: number;
                classification?: string;
                /** Format: int64 */
                retry_after_ms?: null | number;
                requests?: null | {
                    /** Format: int64 */
                    limit?: null | number;
                    /** Format: int64 */
                    remaining?: null | number;
                    reset_at?: null | string;
                };
                tokens?: null | {
                    /** Format: int64 */
                    limit?: null | number;
                    /** Format: int64 */
                    remaining?: null | number;
                    reset_at?: null | string;
                };
                input_tokens?: null | {
                    /** Format: int64 */
                    limit?: null | number;
                    /** Format: int64 */
                    remaining?: null | number;
                    reset_at?: null | string;
                };
                output_tokens?: null | {
                    /** Format: int64 */
                    limit?: null | number;
                    /** Format: int64 */
                    remaining?: null | number;
                    reset_at?: null | string;
                };
            };
            hooks?: null | {
                decision: string;
                uninspected_parts: number;
                omitted_results?: number;
                response_withheld?: null | boolean;
                fail_open_used?: boolean;
                results: null | {
                    /** Format: uint64 */
                    policy_revision?: number;
                    id: string;
                    type: string;
                    phase: string;
                    decision: string;
                    rules?: null | {
                        id: string;
                        count: number;
                    }[];
                    /** Format: int64 */
                    duration_ms: number;
                    fail_open_used?: boolean;
                    shadow?: boolean;
                }[];
            };
            tool_policy_rule?: string;
            policy_id?: string;
            policy_rule?: string;
            audit_policy_rules?: null | string[];
            approval_id?: string;
            attempts?: null | {
                surface_ref?: string;
                native_model?: string;
                outcome: string;
                upstream_status?: number;
                /** Format: int64 */
                retry_after_ms?: null | number;
                /** Format: int64 */
                duration_ms: number;
                breaker_state?: string;
                reason?: string;
            }[];
            backend?: null | {
                surface_ref: string;
                native_model: string;
            };
            routing_strategy?: string;
            cache?: null | {
                status: string;
                reason?: string;
                scope?: string;
            };
            cached_response_usage?: null | {
                /** Format: int64 */
                input_tokens: null | number;
                /** Format: int64 */
                output_tokens: null | number;
                /** Format: int64 */
                cache_read_tokens: null | number;
                /** Format: int64 */
                cache_write_tokens: null | number;
                /** Format: int64 */
                reasoning_tokens: null | number;
                /** Format: int64 */
                total_tokens: null | number;
                /** Format: int64 */
                input_text_tokens?: null | number;
                /** Format: int64 */
                input_audio_tokens?: null | number;
                /** Format: int64 */
                input_image_tokens?: null | number;
                /** Format: int64 */
                input_video_tokens?: null | number;
                /** Format: int64 */
                output_text_tokens?: null | number;
                /** Format: int64 */
                output_audio_tokens?: null | number;
                /** Format: int64 */
                output_image_tokens?: null | number;
                /** Format: int64 */
                audio_input_milliseconds?: null | number;
                /** Format: int64 */
                voice_session_milliseconds?: null | number;
                /** Format: int64 */
                video_output_milliseconds?: null | number;
                /** Format: int64 */
                generated_images?: null | number;
                /** Format: int64 */
                tool_response_bytes?: null | number;
                /** Format: int64 */
                tool_duration_milliseconds?: null | number;
                /** Format: int64 */
                cache_write_5m_tokens?: null | number;
                /** Format: int64 */
                cache_write_1h_tokens?: null | number;
                /** Format: int64 */
                cache_write_30m_tokens?: null | number;
                /** Format: int64 */
                cache_write_12h_tokens?: null | number;
                /** Format: int64 */
                tool_use_prompt_tokens?: null | number;
            };
            billing_tier?: string;
            workflow_loop?: string;
            actor_origin?: string;
            gross_cost_usd?: string;
            net_cost_usd?: string;
            discount_id?: string;
            discount_pct?: string;
            productivity?: null | {
                /** Format: int64 */
                tool_calls_accepted?: null | number;
                /** Format: int64 */
                tool_calls_modified?: null | number;
                /** Format: int64 */
                tool_calls_rejected?: null | number;
                pr_correlation_id?: string;
                pr_state?: string;
            };
            feedback?: null | {
                id: string;
                tenant_id: string;
                record_id: string;
                by: string;
                created_at: string;
                score: number;
                label?: string;
                comment?: string;
            };
        };
        /** UsageSummary */
        UsageSummary: {
            records_examined?: number;
            pages_read?: number;
            scan_limit_reason?: string;
            group_by: null | string[];
            bucket?: string;
            groups: null | {
                key: {
                    [key: string]: string;
                };
                labels?: {
                    [key: string]: string;
                };
                bucket_start?: null | string;
                /** Format: int64 */
                records: number;
                /** Format: int64 */
                requests: number;
                /** Format: int64 */
                errors: number;
                /** Format: int64 */
                denied: number;
                /** Format: int64 */
                unknown_status: number;
                distinct_principals: number;
                distinct_workforce_users: number;
                distinct_actors: number;
                distinct_groups?: null | number;
                success_rate?: null | number;
                /** Format: int64 */
                p50_latency_ms?: null | number;
                /** Format: int64 */
                p95_latency_ms?: null | number;
                tokens: {
                    [key: string]: number;
                };
                tokens_unknown: {
                    [key: string]: number;
                };
                /** Format: int64 */
                unknown_usage_records: number;
                /** Format: int64 */
                bounded_usage_records?: number;
                /** Format: int64 */
                lower_bound_records?: number;
                /** Format: int64 */
                ambiguous_usage_records?: number;
                /** Format: int64 */
                partial_usage_records?: number;
                cost: null | {
                    currency: string;
                    basis: string;
                    amount: string;
                    scale: number;
                    /** Format: int64 */
                    records: number;
                    exact?: string;
                    gross_amount?: string;
                    gross_exact?: string;
                    /** @description amount as an exact decimal at scale (derived; amount and scale are authoritative). */
                    amount_decimal?: string;
                    /** @description gross_amount as an exact decimal at scale (derived). */
                    gross_amount_decimal?: string;
                }[];
                /** Format: int64 */
                unknown_cost_records: number;
                modality_tokens?: {
                    [key: string]: number;
                };
                units?: {
                    [key: string]: number;
                };
                unit_records?: {
                    [key: string]: number;
                };
                /** Format: int64 */
                batch_records?: number;
                /** Format: int64 */
                cached_response_records?: number;
                cache_hit_ratio?: null | number;
                /** Format: int64 */
                uncached_input_tokens?: null | number;
                feedback?: null | {
                    /** Format: int64 */
                    records: number;
                    /** Format: int64 */
                    without_feedback: number;
                    /** Format: int64 */
                    positive: number;
                    /** Format: int64 */
                    negative: number;
                    /** Format: int64 */
                    neutral: number;
                    average_score: null | number;
                };
                gross_cost_usd?: string;
                net_cost_usd?: string;
                /** Format: int64 */
                unknown_gross_cost_records?: number;
                /** Format: int64 */
                unknown_net_cost_records?: number;
                productivity?: null | {
                    /** Format: int64 */
                    tool_calls_accepted: number;
                    /** Format: int64 */
                    tool_calls_modified: number;
                    /** Format: int64 */
                    tool_calls_rejected: number;
                    /** Format: int64 */
                    pr_correlated_events: number;
                    tool_acceptance_rate?: null | number;
                };
            }[];
            /** Format: int64 */
            records_scanned: number;
            truncated: boolean;
            completeness?: null | {
                complete: boolean;
                /** Format: int64 */
                known_write_failures: number;
            };
            source_split?: boolean;
            /** Format: int64 */
            excluded_correlated_reported?: number;
            notes?: null | string[];
            licensed_roster_id?: string;
            licensed_seats_total?: null | number;
            zero_usage_seats_count?: null | number;
        };
        /** UserIdentityPlan */
        UserIdentityPlan: {
            provider: {
                id: string;
                preset: string;
            };
            vendor: string;
            issuer: string;
            audience: string;
            subject_claim: string;
            groups_from: string;
            group_claim?: string;
            directory?: null | {
                kind: string;
                mode: string;
                source: string;
            };
            client_claim?: string;
            client_ids?: null | string[];
            principal_pool: string;
            steps: null | {
                title: string;
                description: string;
                language?: string;
                content?: string;
            }[];
            token_snippet: {
                title: string;
                description: string;
                language?: string;
                content?: string;
            };
            aiplex_steps: null | {
                title: string;
                description: string;
                language?: string;
                content?: string;
            }[];
            notes?: null | string[];
        };
        /** UserIdentityPresetCatalog */
        UserIdentityPresetCatalog: {
            presets: null | {
                id: string;
                display_name: string;
                vendor: string;
                description: string;
                inputs: null | {
                    name: string;
                    label: string;
                    description: string;
                    required: boolean;
                    example?: string;
                    enum?: null | string[];
                    default?: string;
                }[];
                issuer_shape: string;
                subject_shape: string;
                tenant_pinning?: string;
                group_sources: null | string[];
                allows_required_claims: boolean;
                algorithms: null | string[];
                notes?: null | string[];
                operator_supplied?: null | string[];
                client_claim_default?: string;
                directory_kinds?: null | string[];
            }[];
            live_authentication: boolean;
        };
        /** UserProviderRequest */
        UserProviderRequest: {
            preset: string;
            inputs: {
                [key: string]: string;
            };
            required_claims?: {
                [key: string]: string;
            };
            display_name?: string;
            disabled?: boolean;
            pool_id?: string;
            login?: null | {
                enabled: boolean;
                authorization_endpoint?: string;
                token_endpoint?: string;
                device_authorization_endpoint?: string;
                client_id?: string;
                scopes?: null | string[];
                token_use?: string;
                pkce_required: boolean;
            };
            directory?: null | {
                kind: string;
                mode?: string;
                credential: {
                    client_id?: string;
                    client_secret_ref?: string;
                    identity_ref?: string;
                    api_token_ref?: string;
                    private_key_ref?: string;
                    key_id?: string;
                };
                org_url?: string;
                group_id?: string;
                group_labels?: null | string[];
                login_endpoint?: string;
                api_endpoint?: string;
            };
            client_claim?: string;
            client_ids?: null | string[];
            acknowledge_overlap?: boolean;
        };
        /** UserProviderView */
        UserProviderView: {
            id: string;
            preset: string;
            inputs: {
                [key: string]: string;
            };
            display_name?: string;
            disabled: boolean;
            pool_id?: string;
            login?: null | {
                enabled: boolean;
                authorization_endpoint?: string;
                token_endpoint?: string;
                device_authorization_endpoint?: string;
                client_id?: string;
                scopes?: null | string[];
                token_use?: string;
                pkce_required: boolean;
            };
            issuer: string;
            jwks_url: string;
            audience: string;
            subject_claim: string;
            required_claims?: {
                [key: string]: string;
            };
            groups_from: string;
            group_claim?: string;
            client_claim?: string;
            client_ids?: null | string[];
            directory?: null | {
                kind: string;
                mode?: string;
                credential: {
                    client_id?: string;
                    client_secret_ref?: string;
                    identity_ref?: string;
                    api_token_ref?: string;
                    private_key_ref?: string;
                    key_id?: string;
                };
                org_url?: string;
                group_id?: string;
                group_labels?: null | string[];
                login_endpoint?: string;
                api_endpoint?: string;
            };
            extra_claims?: {
                [key: string]: string;
            };
            /** Format: uint64 */
            revision: number;
            principal_pool: string;
            shadowed_by?: null | {
                issuer: string;
                audience?: string;
                pool_id: string;
            };
            warnings?: null | string[];
        };
        UserProviderViewList: components["schemas"]["UserProviderView"][] | null;
        /** UserVerifyRequest */
        UserVerifyRequest: {
            token: string;
            provider_id?: string;
        };
        /** UserVerifyResponse */
        UserVerifyResponse: {
            valid: boolean;
            checks: null | {
                name: string;
                status: string;
                reason: string;
            }[];
            issuer?: string;
            subject?: string;
            audience?: null | string[];
            provider?: null | {
                id: string;
                preset: string;
            };
            groups_available: boolean;
            groups?: null | string[];
            groups_note?: string;
            groups_source?: string;
            client_id?: string;
            email?: string;
            display_name?: string;
            hosted_domain?: string;
            principal_id?: string;
            principal_pool?: string;
            is_workforce: boolean;
            live_authentication: boolean;
            shadowed_by?: null | {
                issuer: string;
                audience?: string;
                pool_id: string;
            };
        };
        /** WhoAmI */
        WhoAmI: {
            /** Format: int64 */
            configuration_revision?: number;
            identity: {
                groups_known?: null | boolean;
                actor_id?: string;
                actor_subject?: string;
                authorized_party?: string;
                principal_id: string;
                subject: string;
                email: string;
                display_name: string;
                groups: null | string[];
                domain: string;
                provider: string;
                pool_id: string;
                is_workforce: boolean;
                trusted_tags?: {
                    [key: string]: string;
                };
                access_levels?: null | string[];
            };
            roles: null | string[];
            scopes: null | string[];
            group_scopes?: null | string[];
            manual_scopes?: null | string[];
            matched_bindings?: null | string[];
            tenant_id?: string;
            tenant_unresolved_reason?: string;
            home_tenant?: string;
            token_expires_at?: null | string;
            deployment_scoped: boolean;
            tenancy_mode?: string;
            platform?: null | {
                storage_backend: string;
                iap_enabled: boolean;
                otel_traces_exported: boolean;
                otel_metrics_exported: boolean;
                otel_logs_exported: boolean;
                development_mode: boolean;
                role_binding_pins_required: boolean;
            };
        };
        /** WorkspaceAttestation */
        WorkspaceAttestation: {
            id: string;
            tenant_id: string;
            run_id?: string;
            request_id?: string;
            access_point_id?: string;
            canonical_uri?: string;
            principal_id?: string;
            actor_id?: string;
            workspace: {
                before_tree_hash?: string;
                after_tree_hash?: string;
                diff_digest?: string;
                snapshot_id?: string;
                parent_snapshot_id?: string;
                changed_files?: null | number;
                added_files?: null | number;
                modified_files?: null | number;
                deleted_files?: null | number;
            };
            sandbox: {
                runtime: string;
                isolation_level: string;
                network_policy: string;
                seccomp_enforced?: null | boolean;
                read_only_base?: null | boolean;
            };
            runner_key_id?: string;
            runner_public_key_pem?: string;
            runner_signature?: string;
            signature_status: string;
            attestation_hash: string;
            created_at: string;
            /** Format: uint64 */
            revision: number;
        };
    };
    responses: never;
    parameters: never;
    requestBodies: never;
    headers: never;
    pathItems: never;
}
export type $defs = Record<string, never>;
export interface operations {
    discoverLogin: {
        parameters: {
            query?: {
                tenant?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["LoginDiscovery"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getAccessPointAgentCard: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                apid: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["GatewayAgentCard"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    callA2AGateway: {
        parameters: {
            query?: never;
            header?: {
                /** @description Caller-supplied request correlation identifier (UUID generated by SDK when omitted). */
                "X-Request-Id"?: string;
                /** @description Caller-supplied request correlation identifier (UUID generated by SDK when omitted). */
                "X-Client-Request-Id"?: string;
                /** @description Comma-separated key=value workflow attribution tags. */
                "X-AIPlex-Tags"?: string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                apid: string;
                /** @description One path segment; encode once and refuse traversal. */
                agent: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["A2AGatewayRPCRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["A2AGatewayRPCResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listDelegations: {
        parameters: {
            query?: {
                agent_id?: string;
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["DelegationsPage"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getDelegation: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Delegation"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getDelegationChain: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["DelegationChain"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listSharedAgents: {
        parameters: {
            query?: {
                q?: string;
                tag?: string;
                min_trust_tier?: string;
                visibility?: string;
                include_unadmitted?: boolean;
                limit?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SharedAgentList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getSharedAgent: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SharedAgent"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    invokeSharedAgent: {
        parameters: {
            query?: {
                version?: string;
                digest?: string;
            };
            header?: {
                /** @description Caller-supplied request correlation identifier (UUID generated by SDK when omitted). */
                "X-Request-Id"?: string;
                /** @description Caller-supplied request correlation identifier (UUID generated by SDK when omitted). */
                "X-Client-Request-Id"?: string;
                /** @description Comma-separated key=value workflow attribution tags. */
                "X-AIPlex-Tags"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SharedAgentInvokeInput"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SharedAgentInvokeResult"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listAccessPoints: {
        parameters: {
            query?: {
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AccessPointList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getAccessPoint: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AccessPointDetail"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putAccessPoint: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["AccessPoint"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AccessPointRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteAccessPoint: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    simulateAccessPoint: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SimulationRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Simulation"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    verifyAgentIdentityToken: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["AgentVerifyRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AgentVerifyResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listAgentIdentityPresets: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AgentIdentityPresetCatalog"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listAgentIdentities: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                clientId: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BindingViewList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getAgentIdentity: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                clientId: string;
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BindingView"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putAgentIdentity: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                clientId: string;
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["AgentBindingRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BindingView"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteAgentIdentity: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                clientId: string;
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    planAgentIdentity: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                clientId: string;
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AgentIdentityPlan"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listAlertEventTypes: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AlertEventCatalog"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listAlertWebhooks: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AlertWebhookList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getAlertWebhook: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AlertWebhookRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putAlertWebhook: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["AlertWebhookSpec"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AlertWebhookRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteAlertWebhook: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    testAlertWebhook: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AlertDeliveryResult"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listApprovals: {
        parameters: {
            query?: {
                status?: string;
                principal_id?: string;
                plane?: string;
                limit?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ApprovalListResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getApproval: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ApprovalRequest"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    approveRequest: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ApprovalDecisionRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ApprovalRequest"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    denyRequest: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ApprovalDecisionRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ApprovalRequest"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    revokeApproval: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ApprovalDecisionRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ApprovalRequest"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listAttestations: {
        parameters: {
            query?: {
                run_id?: string;
                request_id?: string;
                actor_id?: string;
                principal_id?: string;
                limit?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AttestationListResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    createAttestation: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["CreateAttestationRequest"];
            };
        };
        responses: {
            /** @description Success */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceAttestation"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getAttestation: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceAttestation"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listAuditEvents: {
        parameters: {
            query?: {
                resource_kind?: string;
                resource_id?: string;
                action?: string;
                principal_id?: string;
                q?: string;
                status_code?: number;
                since?: string;
                until?: string;
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AuditPage"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getAuditCheckpoint: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AuditCheckpoint"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    exportAuditEvents: {
        parameters: {
            query?: {
                resource_kind?: string;
                resource_id?: string;
                action?: string;
                principal_id?: string;
                q?: string;
                status_code?: number;
                since?: string;
                until?: string;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/x-ndjson": components["schemas"]["AuditExportLine"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listBudgets: {
        parameters: {
            query?: {
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listOverrideGroupAdjustments: {
        parameters: {
            query?: {
                scope_key?: string;
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                group: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetAdjustmentList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putOverrideGroupAdjustment: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                group: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["BudgetAdjustment"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetAdjustmentRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteOverrideGroupAdjustment: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                group: string;
                /** @description One path segment; encode once and refuse traversal. */
                adj_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    bulkOverrideGroupAdjustments: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                group: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["BulkBudgetAdjustmentsRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BulkBudgetAdjustmentsReceipt"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    createOverrideGroupTopUp: {
        parameters: {
            query?: never;
            header?: {
                /** @description Optional uint64 revision (optionally quoted) of the current adjustment record for optimistic concurrency checks; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                group: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["BudgetTopUpRequest"];
            };
        };
        responses: {
            /** @description Top-up saved or already present. */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    /** @description An identical replay returns unchanged. */
                    "X-Aiplex-Top-Up-Status"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetAdjustmentRecord"];
                };
            };
            /** @description Success */
            201: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetAdjustmentRecord"];
                };
            };
            /** @description A conflicting entry ID (TOP_UP_CONFLICT), a removed grant (TOP_UP_RETIRED), or a revision conflict. Read the current adjustment before retrying. */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    previewBudget: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["BudgetPreviewRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetPreview"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getBudget: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putBudget: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["Budget"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteBudget: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listBudgetAdjustments: {
        parameters: {
            query?: {
                scope_key?: string;
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetAdjustmentList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putBudgetAdjustment: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["BudgetAdjustment"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetAdjustmentRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteBudgetAdjustment: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
                /** @description One path segment; encode once and refuse traversal. */
                adj_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    bulkBudgetAdjustments: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["BulkAdjustmentRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BulkAdjustmentResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getBudgetStatus: {
        parameters: {
            query?: {
                scope_key?: string;
                model?: string;
                include_top_spenders?: boolean;
                include_zero_usage_seats?: boolean;
                roster_id?: string;
            };
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetStatus"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    createBudgetTopUp: {
        parameters: {
            query?: never;
            header?: {
                /** @description Optional uint64 revision (optionally quoted) of the current adjustment record for optimistic concurrency checks; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["BudgetTopUpRequest"];
            };
        };
        responses: {
            /** @description Top-up saved or already present. */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    /** @description An identical replay returns unchanged. */
                    "X-Aiplex-Top-Up-Status"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetAdjustmentRecord"];
                };
            };
            /** @description Success */
            201: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BudgetAdjustmentRecord"];
                };
            };
            /** @description A conflicting entry ID (TOP_UP_CONFLICT), a removed grant (TOP_UP_RETIRED), or a revision conflict. Read the current adjustment before retrying. */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listPolicyDenials: {
        parameters: {
            query?: {
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["PolicyDenialsPage"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    recordPolicyDenial: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["PolicyDenial"];
            };
        };
        responses: {
            /** @description Success */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["PolicyDenial"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getDashboardStats: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["DashboardStats"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    evaluateEgress: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["EgressEvaluateRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["EgressEvaluateResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    settleEgress: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["EgressSettleRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["EgressSettleResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listFleetDevices: {
        parameters: {
            query?: {
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetDeviceList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    enrollFleetDevice: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["FleetEnrollRequest"];
            };
        };
        responses: {
            /** @description Success */
            201: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetDeviceRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getFleetDevice: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetDeviceDetail"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    updateFleetDevice: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted) of the current record. Required and positive: a missing or 0 value is 428 REVISION_REQUIRED, and a stale value is 409 REVISION_CONFLICT. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["FleetDeviceUpdate"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetDeviceRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteFleetDevice: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    submitFleetReceipt: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["FleetReceipt"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetReceiptResult"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listFleetRings: {
        parameters: {
            query?: {
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetRingList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getFleetRing: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetRingRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putFleetRing: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["FleetRing"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetRingRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteFleetRing: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listFleetRollouts: {
        parameters: {
            query?: {
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetRolloutList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getFleetRollout: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetRolloutRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putFleetRollout: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["FleetRollout"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetRolloutRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteFleetRollout: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    decideFleetRollout: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted) of the current record. Required and positive: a missing or 0 value is 428 REVISION_REQUIRED, and a stale value is 409 REVISION_CONFLICT. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["FleetDecisionRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetDecisionResult"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getFleetRolloutStatus: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["FleetRolloutReport"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getIdentity: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WhoAmI"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    discoverOIDC: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["OIDCDiscoveryRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OIDCDiscoveryResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listOAuthProfiles: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OAuthProfileList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getOAuthProfile: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OAuthProfileRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putOAuthProfile: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["OAuthProfile"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OAuthProfileRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteOAuthProfile: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    startOAuthAuthorization: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["OAuthAuthorizationStartRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OAuthAuthorizationStart"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    completeOAuthAuthorization: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["OAuthAuthorizationCallbackRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OAuthSessionStatus"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    revokeOAuthSession: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getOAuthStatus: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OAuthSessionStatus"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listUserIdentityPresets: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UserIdentityPresetCatalog"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listUserIdentityProviders: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UserProviderViewList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    verifyUserIdentityToken: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["UserVerifyRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UserVerifyResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getUserIdentityProvider: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UserProviderView"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putUserIdentityProvider: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["UserProviderRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UserProviderView"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteUserIdentityProvider: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    invalidateUserMembership: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["InvalidateRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["InvalidateResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    planUserIdentityProvider: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UserIdentityPlan"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    inspectionCoverage: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["InspectionCoverage"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    previewInspection: {
        parameters: {
            query?: {
                surface?: string;
                connection?: string;
                access_point?: string;
                model?: string;
            };
            header?: {
                /** @description Omit shadow hooks and their results from this response only. By default the response includes shadow evidence. */
                "X-AIPlex-Inspection-View"?: "enforcing";
            };
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["InspectionPreview"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    renderEnvoyLite: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["EnvoyLiteRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["EnvoyLiteBundle"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getMDMCatalog: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MDMCatalog"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    renderMDM: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["MDMRenderRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MDMBundle"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listMarketplace: {
        parameters: {
            query?: {
                plane?: string;
                q?: string;
                tag?: string;
                min_trust_tier?: string;
                visibility?: string;
                include_unadmitted?: boolean;
                limit?: number;
                offset?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MarketplaceCatalogPage"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getMarketplaceAnalytics: {
        parameters: {
            query?: {
                plane?: string;
                resource_id?: string;
                since?: string;
                until?: string;
                include_reported?: boolean;
                limit?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MarketplaceAnalyticsReport"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getToolConnection: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ToolConnectionRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getToolAuthorization: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ToolAuthorizationSessionInfo"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    startToolAuthorization: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ToolAuthorizationStartRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ToolAuthorizationChallenge"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    revokeToolAuthorization: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    completeToolAuthorization: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ToolAuthorizationResponse"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ToolAuthorizationSessionInfo"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    callConnectionTool: {
        parameters: {
            query?: never;
            header?: {
                /** @description Caller-supplied request correlation identifier (UUID generated by SDK when omitted). */
                "X-Request-Id"?: string;
                /** @description Caller-supplied request correlation identifier (UUID generated by SDK when omitted). */
                "X-Client-Request-Id"?: string;
                /** @description Comma-separated key=value workflow attribution tags. */
                "X-AIPlex-Tags"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ToolCallRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ToolCallResult"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    testToolRules: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ToolRulesTestRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ToolRulesTestResult"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getMyBudgets: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MeBudgetsResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listMyTopUpRequests: {
        parameters: {
            query?: {
                principal_id?: string;
                status?: string;
                budget_id?: string;
                limit?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["TopUpRequestList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    createMyTopUpRequest: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["CreateTopUpRequestBody"];
            };
        };
        responses: {
            /** @description Success */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["TopUpRequest"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getMyUsage: {
        parameters: {
            query?: {
                principal_id?: string;
                since?: string;
                until?: string;
                bucket?: string;
                model_id?: string;
                provider?: string;
                billing_tier?: string;
                workflow_loop?: string;
                source?: string;
                merge_sources?: boolean;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MeUsageResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listMemoryNamespaces: {
        parameters: {
            query?: {
                owner_principal_id?: string;
                owner_group?: string;
                visibility?: string;
                tags?: string;
                q?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MemoryNamespaceListResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    createMemoryNamespace: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["CreateMemoryNamespaceRequest"];
            };
        };
        responses: {
            /** @description Success */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MemoryNamespace"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getMemoryNamespace: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MemoryNamespace"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    updateMemoryNamespace: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["UpdateMemoryNamespaceRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MemoryNamespace"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteMemoryNamespace: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted) of the current record. Required and positive: a missing or 0 value is 428 REVISION_REQUIRED, and a stale value is 409 REVISION_CONFLICT. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listMemoryEntries: {
        parameters: {
            query?: {
                prefix?: string;
                tag?: string;
                tags?: string;
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MemoryEntriesPage"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getMemoryEntry: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
                /** @description One path segment; encode once and refuse traversal. */
                key: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MemoryEntry"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putMemoryEntry: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
                /** @description One path segment; encode once and refuse traversal. */
                key: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["PutMemoryEntryRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MemoryEntry"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteMemoryEntry: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted) of the current record. Required and positive: a missing or 0 value is 428 REVISION_REQUIRED, and a stale value is 409 REVISION_CONFLICT. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
                /** @description One path segment; encode once and refuse traversal. */
                key: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    searchMemory: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SearchMemoryRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SearchMemoryResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    updateMemoryNamespaceShares: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["UpdateMemorySharesRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MemoryNamespace"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listCapabilities: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["CapabilityList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listOverviewAccessPoints: {
        parameters: {
            query?: {
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OverviewAccessPointList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getOverviewAccessPoint: {
        parameters: {
            query?: {
                since?: string;
            };
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OverviewAccessPoint"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    connectAccessPoint: {
        parameters: {
            query?: {
                client?: string;
                group?: string;
                group_source?: string;
            };
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OverviewConnect"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getOverviewDiagnostics: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OverviewDiagnostics"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listOverviewSubjects: {
        parameters: {
            query?: {
                kind?: "agent" | "user" | "client";
                since?: string;
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OverviewSubjectPage"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getOverviewSubject: {
        parameters: {
            query?: {
                since?: string;
            };
            header?: never;
            path: {
                /** @description Overview subject kind. */
                kind: "agent" | "user" | "client";
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OverviewSubjectDetail"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getPlatformPosture: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["PlatformPostureReport"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listAccessPolicies: {
        parameters: {
            query?: {
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AccessPolicyList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    explainAccessPolicy: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["AccessPolicyExplainRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AccessPolicyStackDecision"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    projectAccessPolicies: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["AccessPolicyProjectRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AccessPolicyGroupProjection"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getAccessPolicy: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AccessPolicyRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putAccessPolicy: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["AccessPolicy"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AccessPolicyRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteAccessPolicy: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    testAccessPolicy: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["AccessPolicyTestRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AccessPolicyDecision"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listRuns: {
        parameters: {
            query?: {
                tenant_id?: string;
                agent_id?: string;
                has_unknown_effects?: boolean;
                has_obligations?: boolean;
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["RunsPage"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getRunsHealth: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["RunsHealth"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getRun: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ExecutionRun"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listRunBudgets: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ExecutionEventList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    cancelRun: {
        parameters: {
            query?: never;
            header?: {
                /** @description Caller idempotency key so retries do not duplicate run mutations. */
                "Idempotency-Key"?: string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["CancelRunRequest"];
            };
        };
        responses: {
            /** @description Success */
            202: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    compactRun: {
        parameters: {
            query?: never;
            header?: {
                /** @description Caller idempotency key so retries do not duplicate run mutations. */
                "Idempotency-Key"?: string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            202: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    compensateRun: {
        parameters: {
            query?: never;
            header?: {
                /** @description Caller idempotency key so retries do not duplicate run mutations. */
                "Idempotency-Key"?: string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            202: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listRunEffects: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ExecutionEventList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listRunEvents: {
        parameters: {
            query?: {
                from_seq?: number;
                limit?: number;
            };
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ExecutionEventList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listRunObligations: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ExecutionEventList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listRunOperatorAudit: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OperatorAuditList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    reconcileRun: {
        parameters: {
            query?: never;
            header?: {
                /** @description Caller idempotency key so retries do not duplicate run mutations. */
                "Idempotency-Key"?: string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            202: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    redriveRun: {
        parameters: {
            query?: never;
            header?: {
                /** @description Caller idempotency key so retries do not duplicate run mutations. */
                "Idempotency-Key"?: string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            202: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    signalRun: {
        parameters: {
            query?: never;
            header?: {
                /** @description Caller idempotency key so retries do not duplicate run mutations. */
                "Idempotency-Key"?: string;
            };
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                run_id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SignalRunRequest"];
            };
        };
        responses: {
            /** @description Success */
            202: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    activateSandbox: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SandboxRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SandboxLease"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    admitSandbox: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SandboxRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SandboxLease"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    cancelSandbox: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SandboxRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SandboxLease"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listSandboxLeases: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SandboxLeaseList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getSandboxLease: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SandboxLease"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getSandboxPolicy: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SandboxPolicy"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putSandboxPolicy: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SandboxPolicy"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SandboxPolicy"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    reconcileSandboxLease: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SandboxRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SandboxLease"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    renewSandbox: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SandboxRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SandboxLease"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    reserveSandbox: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SandboxRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SandboxLease"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    settleSandbox: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["SandboxRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SandboxLease"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listSkillInvocations: {
        parameters: {
            query?: {
                agent_id?: string;
                skill?: string;
                limit?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SkillInvocationList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    recordSkillInvocation: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["RecordSkillInvocationRequest"];
            };
        };
        responses: {
            /** @description Success */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SkillInvocation"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getCurrentTenant: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["CurrentTenantResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listTenants: {
        parameters: {
            query?: {
                q?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["TenantListResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getTenant: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["TenantView"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putTenant: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["TenantSpec"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["TenantView"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteTenant: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getTenantSummary: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["TenantSummary"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listTopUpRequests: {
        parameters: {
            query?: {
                status?: string;
                principal_id?: string;
                budget_id?: string;
                limit?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["TopUpRequestList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getTopUpRequest: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["TopUpRequest"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    decideTopUpRequest: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["DecideTopUpRequestBody"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["TopUpRequest"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listContractDiscounts: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ContractDiscountList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getContractDiscount: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ContractDiscountRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putContractDiscount: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ContractDiscount"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ContractDiscountRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteContractDiscount: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    exportUsage: {
        parameters: {
            query?: {
                access_point_id?: string;
                actor_id?: string;
                actor_origin?: string;
                batch?: boolean;
                billing_tier?: string;
                budget_id?: string;
                caller_kind?: string;
                client_id?: string;
                client_request_id?: string;
                cost_basis?: string;
                error_class?: string;
                harness?: string;
                hook_decision?: string;
                model_id?: string;
                operation?: string;
                parent_request_id?: string;
                plane?: string;
                policy_id?: string;
                policy_rule?: string;
                principal_id?: string;
                provider?: string;
                request_id?: string;
                resource_digest?: string;
                resource_id?: string;
                since?: string;
                skill?: string;
                source?: string;
                status?: string;
                tool_name?: string;
                trace_id?: string;
                until?: string;
                usage_bound?: string;
                workflow_loop?: string;
                format?: "csv" | "jsonl";
                group?: string;
                group_by?: string;
                by?: string;
                bucket?: string;
                merge_sources?: boolean;
                include_zero_usage_seats?: boolean;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "text/csv": components["schemas"]["UsageExportOutput"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listLicensedRoster: {
        parameters: {
            query?: {
                roster_id?: string;
                limit?: number;
                cursor?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["LicensedRosterList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteLicensedRoster: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One path segment; encode once and refuse traversal. */
                roster_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["LicensedRosterDeleteReceipt"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    syncLicensedRoster: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["LicensedRosterSyncRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["LicensedRosterSyncReceipt"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    listLicensedSeats: {
        parameters: {
            query?: {
                active?: boolean;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["LicensedSeatList"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    bulkPutLicensedSeats: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["BulkLicensedSeatsRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BulkLicensedSeatsResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getLicensedSeat: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["LicensedSeatRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    putLicensedSeat: {
        parameters: {
            query?: never;
            header?: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match"?: string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["LicensedSeat"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    /** @description Quoted resource revision. */
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["LicensedSeatRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    deleteLicensedSeat: {
        parameters: {
            query?: never;
            header: {
                /** @description Exact uint64 revision (optionally quoted). PUT 0 creates; replacement and DELETE require the current revision. DELETE must be positive; stale values return 409. */
                "If-Match": string;
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    searchPriceCatalog: {
        parameters: {
            query?: {
                q?: string;
                provider?: string;
                source?: string;
                limit?: number;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["PriceCatalogSearchResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    importPriceCatalog: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["PriceCatalogImportRequest"];
            };
        };
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["PriceCatalogImportResponse"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    recordUsageProductivity: {
        parameters: {
            query?: never;
            header?: {
                /** @description Omit shadow hooks and their results from this response only. By default the response includes shadow evidence. */
                "X-AIPlex-Inspection-View"?: "enforcing";
            };
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ProductivityReportRequest"];
            };
        };
        responses: {
            /** @description Success */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UsageRecord"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    queryUsageRecords: {
        parameters: {
            query?: {
                access_point_id?: string;
                actor_id?: string;
                actor_origin?: string;
                batch?: boolean;
                billing_tier?: string;
                budget_id?: string;
                caller_kind?: string;
                client_id?: string;
                client_request_id?: string;
                cost_basis?: string;
                error_class?: string;
                harness?: string;
                hook_decision?: string;
                model_id?: string;
                operation?: string;
                parent_request_id?: string;
                plane?: string;
                policy_id?: string;
                policy_rule?: string;
                principal_id?: string;
                provider?: string;
                request_id?: string;
                resource_digest?: string;
                resource_id?: string;
                since?: string;
                skill?: string;
                source?: string;
                status?: string;
                tool_name?: string;
                trace_id?: string;
                until?: string;
                usage_bound?: string;
                workflow_loop?: string;
                limit?: number;
                cursor?: string;
            };
            header?: {
                /** @description Omit shadow hooks and their results from this response only. By default the response includes shadow evidence. */
                "X-AIPlex-Inspection-View"?: "enforcing";
            };
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UsagePage"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getUsageRecord: {
        parameters: {
            query?: never;
            header?: {
                /** @description Omit shadow hooks and their results from this response only. By default the response includes shadow evidence. */
                "X-AIPlex-Inspection-View"?: "enforcing";
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UsageRecordDetail"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    explainRequest: {
        parameters: {
            query?: never;
            header?: {
                /** @description Omit shadow hooks and their results from this response only. By default the response includes shadow evidence. */
                "X-AIPlex-Inspection-View"?: "enforcing";
            };
            path: {
                /** @description One resource path segment; encode once, refuse traversal and nested path separators. */
                id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["RequestExplanation"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    summarizeUsage: {
        parameters: {
            query?: {
                access_point_id?: string;
                actor_id?: string;
                actor_origin?: string;
                batch?: boolean;
                billing_tier?: string;
                budget_id?: string;
                caller_kind?: string;
                client_id?: string;
                client_request_id?: string;
                cost_basis?: string;
                error_class?: string;
                harness?: string;
                hook_decision?: string;
                model_id?: string;
                operation?: string;
                parent_request_id?: string;
                plane?: string;
                policy_id?: string;
                policy_rule?: string;
                principal_id?: string;
                provider?: string;
                request_id?: string;
                resource_digest?: string;
                resource_id?: string;
                since?: string;
                skill?: string;
                source?: string;
                status?: string;
                tool_name?: string;
                trace_id?: string;
                until?: string;
                usage_bound?: string;
                workflow_loop?: string;
                group_by?: string;
                by?: string;
                bucket?: string;
                merge_sources?: boolean;
                feedback?: boolean;
                include_zero_usage_seats?: boolean;
                roster_id?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UsageSummary"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
    getReadiness: {
        parameters: {
            query?: {
                verbose?: boolean;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Success */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ReadinessReport"];
                };
            };
            /** @description Structured refusal; no success should be inferred from an unavailable dependency. */
            default: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["APIError"];
                };
            };
        };
    };
}
