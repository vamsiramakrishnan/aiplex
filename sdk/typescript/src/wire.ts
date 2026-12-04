/** Browser-safe wire contracts generated from the server DTOs and operation manifest. */
export type { paths, operations, components } from "./generated/control-plane.js";
import type { components } from "./generated/control-plane.js";
export type AccessPointWire = components["schemas"]["AccessPoint"];
export type BudgetWire = components["schemas"]["Budget"];
export type UsageFilterWire = components["schemas"]["UsageFilter"];
export type CapabilityAvailability = components["schemas"]["CapabilityAvailability"];
export type CapabilityList = Omit<components["schemas"]["CapabilityList"], "capabilities"> & { capabilities: CapabilityAvailability[] };
export type APIErrorWire = components["schemas"]["APIError"];
