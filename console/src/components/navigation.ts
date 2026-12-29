import { useModules } from '../hooks/useModules'
import { canReadRuns, useAccess, type Access } from '../hooks/useAccess'
import type { ConsoleModule } from '../modules'
import { NAV_GROUPS, NAV_SPEC, type NavItem } from './navItems'

/** The full list: the static entries with the enabled modules in their slot. */
export function resolveNav(modules: readonly Pick<ConsoleModule, 'path' | 'label' | 'purpose' | 'navOrder'>[]): NavItem[] {
  const ordered = [...modules].sort((a, b) => a.navOrder - b.navOrder)
  return NAV_SPEC.flatMap((spec): NavItem[] =>
    'modules' in spec
      ? ordered.map((m) => ({ to: m.path, label: m.label, purpose: m.purpose, group: 'Modules', need: 'operator' }))
      : [spec])
}

/** An operator-only entry is hidden from everyone else. */
export const visibleTo = (item: NavItem, access: Pick<Access, 'isOperator'>) => item.need !== 'operator' || access.isOperator

/** An admin-only or deployment-wide entry is shown as unavailable unless the caller holds the right role and deployment scope. */
export const openableBy = (item: NavItem, access: Pick<Access, 'isOperator' | 'isAdmin' | 'isDeploymentScoped' | 'scopes'>) => {
  if (item.to === '/runs' && !canReadRuns(access.scopes)) return false
  if (!visibleTo(item, access)) return false
  if (item.need === 'admin' && !access.isAdmin) return false
  if (item.deploymentOnly && access.isDeploymentScoped === false) return false
  return true
}

/** Shared by the side navigation and the command palette so the two cannot drift. */
export function useNavigation() {
  const { enabled } = useModules()
  const access = useAccess()
  const items = resolveNav(enabled)
  const shown = items.filter((item) => visibleTo(item, access))
  const hiddenForRole = items.length - shown.length
  if (!access.isOperator && access.adjustmentBudgetIds.length && enabled.some(m => m.name === 'quotaplex')) {
    shown.push({ to: '/quotaplex/budgets', label: 'Budget adjustments', group: 'Modules', purpose: 'QuotaPlex top-ups and limit overrides' })
  }
  const byGroup = NAV_GROUPS.map((label) => ({ label, items: shown.filter((item) => item.group === label) }))
  // The palette offers palette-only screens too; the side navigation leaves them out.
  const openable = byGroup.flatMap((group) => group.items.filter((item) => openableBy(item, access)))
  const groups = byGroup.map((group) => ({ ...group, items: group.items.filter((item) => !item.paletteOnly) }))
    .filter((group) => group.items.length > 0)
  return { groups, openable, hiddenForRole, access }
}
