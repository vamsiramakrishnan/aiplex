import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { parseAccessPointSpec, toWireAccessPointSpec } from "../src/index.js";

const fixture = () => JSON.parse(readFileSync(new URL("../../../schemas/control-plane/testdata/access-point.json", import.meta.url), "utf8"));

describe("shared access point contract", () => {
  it("retains every policy and attribution field when editing a name", () => {
    const wire = fixture();
    const spec = parseAccessPointSpec(wire);
    spec.displayName = "Renamed research team";
    wire.display_name = spec.displayName;
    expect(toWireAccessPointSpec(spec)).toEqual(wire);
  });

  it("retains nested extensions without restoring cleared canonical fields", () => {
    const wire = fixture();
    wire.future_policy = { generation: 9007199254740993n, nullable: null, empty: [] };
    wire.models[0].future_route = { enabled: false };
    wire.models[0].backends[0].future_weight = 9007199254740993n;
    wire.models[0].cache.future_scope = [];
    wire.tools[0].future_tool = null;
    wire.skills[0].future_skill = {};
    wire.agents[0].future_agent = "retained";
    const spec = parseAccessPointSpec(wire);
    expect(toWireAccessPointSpec(spec)).toEqual(wire);
    Object.assign(spec, { project: null, labels: {}, agentRules: [], telemetryAckVerbs: [] });
    const result = toWireAccessPointSpec(spec);
    expect(result).not.toHaveProperty("project");
    expect(result).toMatchObject({ labels: {}, agent_rules: [], telemetry_ack_verbs: [], future_policy: wire.future_policy });
    (result["future_policy"] as { empty: string[] }).empty.push("mutated");
    expect((spec.raw?.["future_policy"] as { empty: string[] }).empty).toEqual([]);
  });

  it.each([null, []])("preserves null and empty telemetry lists: %s", (verbs) => {
    const wire = { id: "ap", caller_kinds: ["user"], subjects: {}, models: [], telemetry_ack_verbs: verbs };
    expect(toWireAccessPointSpec(parseAccessPointSpec(wire))).toEqual(wire);
  });

  it("refuses case variants of canonical fields", () => {
    expect(() => parseAccessPointSpec({ ...fixture(), PROJECT: "ambiguous" })).toThrow();
    const spec = parseAccessPointSpec(fixture());
    spec.raw!["PROJECT"] = "cannot-override-clear";
    Object.assign(spec, { project: null });
    expect(toWireAccessPointSpec(spec)).not.toHaveProperty("PROJECT");
  });
});
