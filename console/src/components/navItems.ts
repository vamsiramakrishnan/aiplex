// The one list of screens the side navigation and the command palette both show. A purpose is shown in the palette,
// and in the navigation only for module entries (the module list in modules.ts supplies theirs).
// To add a screen, add it here (and its route in App.tsx): nothing else lists screens.
export type Need = 'operator' | 'admin' | undefined
export const NAV_GROUPS = ['Workspace', 'Modules', 'Governance', 'Operations'] as const
export type NavGroup = typeof NAV_GROUPS[number]
export interface NavItem {
  to: string
  label: string
  group: NavGroup
  need?: Need
  purpose?: string
  /** True for deployment-wide screens refused to callers bound to a foreign tenant. */
  deploymentOnly?: boolean
  /** True for a screen offered in the command palette but not listed in the side navigation, which must fit
   *  the screen without scrolling. Link to it from the screen it belongs to. */
  paletteOnly?: boolean
}
/** `modules: true` marks where the enabled module screens (MCPlex, LLMPlex, ...) go. */
export type NavSpec = NavItem | { modules: true }

export const NAV_SPEC: readonly NavSpec[] = [
  { to: '/overview', label: 'Overview', purpose: 'Client setup and activity', group: 'Workspace' },
  { to: '/access-points', label: 'Access points', purpose: 'Connect a client or configure routes', group: 'Workspace' },
  { to: '/usage', label: 'Usage', purpose: 'Requests, costs and exports', group: 'Workspace' },
  { to: '/me', label: 'My quotas', purpose: 'Personal budgets, usage & top-ups', group: 'Workspace' },
  { to: '/marketplace', label: 'Marketplace', purpose: 'Shared catalog & analytics', group: 'Workspace' },
  { to: '/memory', label: 'Memory', purpose: 'Governed MemPlex namespaces', group: 'Workspace' },
  { to: '/integrations', label: 'Integrations', purpose: 'IAP · WIF · Envoy · MDM · OTel', group: 'Workspace', need: 'operator' },
  { modules: true },
  { to: '/audit', label: 'Audit log', purpose: 'Mutations & SIEM', group: 'Governance', need: 'operator' },
  { to: '/approvals', label: 'Approvals', purpose: 'Step-up elevation inbox', group: 'Governance' },
  { to: '/alerts', label: 'Alerts', purpose: 'Governance & budget webhooks', group: 'Governance', need: 'operator' },
  { to: '/policies', label: 'Access policies', purpose: 'Group & plane rules', group: 'Governance', need: 'operator' },
  { to: '/hooks', label: 'Hooks', group: 'Governance', need: 'operator' },
  { to: '/runs', label: 'Runs', group: 'Governance', need: 'operator' },
  { to: '/networking', label: 'Networking', purpose: 'Profiles & plans', group: 'Governance', need: 'operator' },
  { to: '/tenants', label: 'Tenants', purpose: 'Multi-tenant fleet', group: 'Operations', need: 'admin', deploymentOnly: true },
  { to: '/agents', label: 'Agents', purpose: 'Caller identities', group: 'Operations', need: 'operator' },
  { to: '/fleet', label: 'Fleet', purpose: 'Rollouts & device evidence', group: 'Operations', need: 'operator' },
  { to: '/identity/users', label: 'User identity', group: 'Operations', need: 'operator' },
  { to: '/platform', label: 'Platform', purpose: 'Storage & health', group: 'Operations', need: 'operator' },
  { to: '/setup', label: 'Setup', purpose: 'Setup checks and the quota file', group: 'Operations', need: 'admin', deploymentOnly: true, paletteOnly: true },
  { to: '/billing/reconcile', label: 'Billing reconciliation', purpose: 'Recorded cost against the Cloud Billing export', group: 'Operations', need: 'admin', paletteOnly: true },
  { to: '/dashboard', label: 'Dashboard', group: 'Operations', need: 'admin', deploymentOnly: true },
  { to: '/permissions', label: 'Permissions', group: 'Operations', need: 'admin', deploymentOnly: true },
]
