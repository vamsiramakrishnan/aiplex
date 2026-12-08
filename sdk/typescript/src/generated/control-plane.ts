// Generated from schemas/control-plane/openapi.json. Do not edit.
// Regenerate with npm --prefix sdk/typescript run generate:contract.

export interface paths {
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
    "/api/v1/budgets/{id}/status": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get: operations["getBudgetStatus"];
        put?: never;
        post?: never;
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
}
export type webhooks = Record<string, never>;
export interface components {
    schemas: {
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
                        read_only_hint: boolean;
                        destructive_hint: boolean;
                        idempotent_hint: boolean;
                        open_world_hint: boolean;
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
                        read_only_hint: boolean;
                        destructive_hint: boolean;
                        idempotent_hint: boolean;
                        open_world_hint: boolean;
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
        /** Budget */
        Budget: {
            id: string;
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
                models?: null | string[];
            };
            partition?: string;
            override_group?: string;
            counter_scope?: string;
            precedence?: number;
            on_unknown_cost?: string;
            include_tool_calls?: boolean;
            include_agent_calls?: boolean;
            include_skill_calls?: boolean;
            thresholds?: null | number[];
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
                        day_of_month?: number;
                        weekday?: string;
                        reset_hour?: null | number;
                    };
                }[];
                partition?: string;
                override_group?: string;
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
            model?: string;
            draft?: null | {
                id: string;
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
                    models?: null | string[];
                };
                partition?: string;
                override_group?: string;
                counter_scope?: string;
                precedence?: number;
                on_unknown_cost?: string;
                include_tool_calls?: boolean;
                include_agent_calls?: boolean;
                include_skill_calls?: boolean;
                thresholds?: null | number[];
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
                    models?: null | string[];
                };
                partition?: string;
                override_group?: string;
                counter_scope?: string;
                precedence?: number;
                on_unknown_cost?: string;
                include_tool_calls?: boolean;
                include_agent_calls?: boolean;
                include_skill_calls?: boolean;
                thresholds?: null | number[];
            };
        };
        /** BudgetStatus */
        BudgetStatus: {
            id: string;
            display_name?: string;
            parent?: string;
            unit: string;
            currency?: string;
            limit: string;
            spent: string;
            reserved: string;
            remaining: string;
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
                }[];
                /** Format: int64 */
                unknown_cost_records: number;
            }[];
            notes?: null | string[];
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
            }[];
            truncated: boolean;
            notices?: null | string[];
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
        };
        /** PolicyRule */
        PolicyRule: {
            id: string;
            description?: string;
            when: string;
            effect: string;
            message?: string;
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
        /** UsageCost */
        UsageCost: {
            basis: string;
            currency?: string;
            amount?: string;
            scale: number;
            exact?: string;
            price_id?: string;
            backfilled_at?: null | string;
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
        UsageFilter: {
            access_point_id?: string;
            actor_id?: string;
            batch?: boolean;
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
                    scale: number;
                    exact?: string;
                    price_id?: string;
                    backfilled_at?: null | string;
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
                    }[];
                };
                tool_policy_rule?: string;
                policy_id?: string;
                policy_rule?: string;
                audit_policy_rules?: null | string[];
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
                scale: number;
                exact?: string;
                price_id?: string;
                backfilled_at?: null | string;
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
                }[];
            };
            tool_policy_rule?: string;
            policy_id?: string;
            policy_rule?: string;
            audit_policy_rules?: null | string[];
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
                scale: number;
                exact?: string;
                price_id?: string;
                backfilled_at?: null | string;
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
                }[];
            };
            tool_policy_rule?: string;
            policy_id?: string;
            policy_rule?: string;
            audit_policy_rules?: null | string[];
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
    getBudgetStatus: {
        parameters: {
            query?: {
                scope_key?: string;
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
    queryUsageRecords: {
        parameters: {
            query?: {
                access_point_id?: string;
                actor_id?: string;
                batch?: boolean;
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
                batch?: boolean;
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
                group_by?: string;
                by?: string;
                bucket?: string;
                merge_sources?: boolean;
                feedback?: boolean;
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
}
