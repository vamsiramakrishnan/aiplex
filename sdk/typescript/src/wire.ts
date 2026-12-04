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
