/**
 * What the Console knows about each module without importing its page: the name, route, labels, the dot
 * colour class and the one-sentence description every screen that mentions the module should use.
 * `modules.tsx` adds the page component; screens that only need to name a module import this file,
 * so they do not pull in every page.
 */
export interface ModuleMeta {
  name: string
  path: string
  label: string
  /** The short purpose shown beside the label in the navigation. */
  purpose: string
  /** The one sentence the module's own page shows under its title. */
  description: string
  /** Tailwind class of the module's identifying dot. */
  dot: string
  navOrder: number
}

export const moduleMeta: readonly ModuleMeta[] = [
  { name: 'a2aplex', path: '/a2aplex', label: 'A2APlex', purpose: 'A2A agents', navOrder: 1, dot: 'bg-module-a2aplex', description: 'Deploy agents that other agents can call, and review their reported delegations.' },
  { name: 'llmplex', path: '/llmplex', label: 'LLMPlex', purpose: 'Models', navOrder: 2, dot: 'bg-module-llmplex', description: 'Model providers behind AIPlex: which models are available, how requests are routed to them, and what they cost.' },
  { name: 'mcplex', path: '/mcplex', label: 'MCPlex', purpose: 'MCP tools', navOrder: 3, dot: 'bg-module-mcplex', description: 'MCP servers that agents call as tools: deployed instances, the catalog they come from, and the tool connections to servers you host elsewhere.' },
  { name: 'clientplex', path: '/clientplex', label: 'ClientPlex', purpose: 'Harnesses', navOrder: 4, dot: 'bg-module-clientplex', description: 'Register coding harnesses and other clients, and review the configuration and network access each one needs.' },
  { name: 'skillsplex', path: '/skillsplex', label: 'SkillsPlex', purpose: 'Deployed skills', navOrder: 5, dot: 'bg-module-skillsplex', description: 'Deploy skill servers that serve skill bundles to agents, and review the invocations agents report.' },
  { name: 'inspectionplex', path: '/inspectionplex', label: 'InspectionPlex', purpose: 'Content inspection', navOrder: 7, dot: 'bg-fg', description: 'Inspect wire coverage and resolve the policy configured for a model or tool route.' },
  { name: 'quotaplex', path: '/quotaplex', label: 'QuotaPlex', purpose: 'Budgets and quota', navOrder: 6, dot: 'bg-module-quotaplex', description: 'Allocations, held exposure and reviewed reconciliation for your tenant.' },
]

/** The metadata of one module by name; throws for a name that is not registered, so a typo fails at once. */
export function metaOf(name: string): ModuleMeta {
  const meta = moduleMeta.find((m) => m.name === name)
  if (!meta) throw new Error(`unknown module ${JSON.stringify(name)}`)
  return meta
}
