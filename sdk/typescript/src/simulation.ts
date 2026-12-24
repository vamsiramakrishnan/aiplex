import type { AccessPolicy } from "./admin.js";
import { asObject, decodeError, reqString, stringList } from "./models.js";
import type { components } from "./wire.js";

export type Simulation = components["schemas"]["Simulation"];
export type SimulationCandidate = Simulation["candidates"][number];
export interface SimulationRequest { model: string; candidate?: AccessPolicy }

/** A verdict is useful for a deployment check only if it covers the exact request. */
export function parseSimulation(raw: unknown, id: string, model: string): Simulation {
  const value = asObject(raw, "Simulation");
  const notes = stringList(value, "notes", "Simulation");
  if (!id || !model || value.access_point_id !== id || value.model !== model ||
      !["priority", "weighted", "lowest_cost"].includes(reqString(value, "strategy", "Simulation")) ||
      !Array.isArray(value.candidates) || value.candidates.length > 8 ||
      !notes.length || notes.includes("")) {
    throw decodeError("Incomplete simulation or mismatched access point or model");
  }

  let outcome: Simulation["outcome"] = "blocked";
  for (const entry of value.candidates) {
    const c = asObject(entry, "Simulation candidate");
    for (const key of ["surface_ref", "native_model", "reason", "explanation"]) {
      if (!reqString(c, key, "Simulation candidate").trim()) throw decodeError("Incomplete simulation candidate");
    }
    for (const key of ["code", "policy_id", "rule_id"]) {
      if (key in c) reqString(c, key, "Simulation candidate");
    }
    const budgets = stringList(c, "budget_ids", "Simulation candidate");
    if (!["closed", "open", "half_open", "disabled"].includes(reqString(c, "breaker", "Simulation candidate")) ||
        typeof c.budget_known !== "boolean" || typeof c.price_known !== "boolean" ||
        !Array.isArray(c.budget_ids) || budgets.includes("") || (budgets.length && !c.budget_known)) {
      throw decodeError("Invalid simulation breaker, price or budget evidence");
    }
    if (c.price_known) {
      if (!/^(0|[1-9][0-9]*)(\.[0-9]{1,18})?$/.test(reqString(c, "price_amount", "Simulation candidate")) ||
          !/^[A-Z]{3}$/.test(reqString(c, "price_currency", "Simulation candidate"))) {
        throw decodeError("Invalid simulation comparison price");
      }
    } else if ("price_amount" in c || "price_currency" in c) {
      throw decodeError("Unexpected price for an unpriced simulation candidate");
    }
    const operation = reqString(c, "operation", "Simulation candidate");
    switch (c.decision) {
      case "eligible":
        if (!operation || !c.budget_known || c.breaker === "open" || c.breaker === "half_open" ||
            c.reason === "excluded_price_unknown") throw decodeError("Inconsistent eligible simulation candidate");
        if (outcome !== "uncertain") outcome = "eligible";
        break;
      case "uncertain": outcome = "uncertain"; break;
      case "blocked": break;
      default: throw decodeError("Invalid simulation decision");
    }
  }
  if (value.outcome !== outcome) throw decodeError("Inconsistent simulation outcome");
  return value as Simulation;
}
