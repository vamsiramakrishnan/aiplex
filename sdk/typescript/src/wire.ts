/** Browser-safe wire contracts generated from the server DTOs and operation manifest. */
export type { paths, operations, components } from "./generated/control-plane.js";
import type { components } from "./generated/control-plane.js";
export type RequestExplanation = components["schemas"]["RequestExplanation"];
export type InspectionCoverage = components["schemas"]["InspectionCoverage"];
export type InspectionPreview = components["schemas"]["InspectionPreview"];
export interface InspectionTarget { surface?: string; connection?: string; access_point?: string; model?: string }
export type AccessPointWire = components["schemas"]["AccessPoint"];
export type BudgetWire = components["schemas"]["Budget"];
export type UsageFilterWire = components["schemas"]["UsageFilter"];
export type CapabilityAvailability = components["schemas"]["CapabilityAvailability"];
export type CapabilityList = Omit<components["schemas"]["CapabilityList"], "capabilities"> & { capabilities: CapabilityAvailability[] };
export type APIErrorWire = components["schemas"]["APIError"];
export type AccessPolicyWire = components["schemas"]["AccessPolicy"];
export type AccessPolicyRecordWire = components["schemas"]["AccessPolicyRecord"];
export type AccessPolicyPageWire = components["schemas"]["AccessPolicyPage"];
export type AccessPolicyExplainRequestWire = components["schemas"]["AccessPolicyExplainRequest"];
export type AccessPolicyProjectRequestWire = components["schemas"]["AccessPolicyProjectRequest"];
export type AccessPolicyTestRequestWire = components["schemas"]["AccessPolicyTestRequest"];
export type AccessPolicyDecisionWire = components["schemas"]["AccessPolicyDecision"];
export type AccessPolicyStackDecisionWire = components["schemas"]["AccessPolicyStackDecision"];
export type AccessPolicyGroupProjectionWire = components["schemas"]["AccessPolicyGroupProjection"];
