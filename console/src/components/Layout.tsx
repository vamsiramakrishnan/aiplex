import { useEffect, useId, useState } from 'react'
import { Link, NavLink, Outlet, useLocation, useNavigate } from 'react-router-dom'
import { Button, Notice, Code, Badge } from './ui'
import { useAuth } from '../hooks/useAuth'
import { useModules } from '../hooks/useModules'
import { consoleModules } from '../modules'
import { ADMIN_REASON, DEPLOYMENT_ADMIN_REASON } from '../hooks/useAccess'
import { openableBy, useNavigation } from './navigation'
import { useFocusTrap } from '../hooks/useFocusTrap'
import { useDarkMode } from '../theme'
import logoReversed from '../brand/aiplex-lockup-horizontal-reversed.svg'

const routeLabels: Record<string, string> = {
  overview: 'Overview',
  dashboard: 'Dashboard',
  mcplex: 'MCPlex',
  a2aplex: 'A2APlex',
  llmplex: 'LLMPlex',
  skillsplex: 'SkillsPlex',
  clientplex: 'ClientPlex',
  quotaplex: 'QuotaPlex',
  usage: 'Usage',
  agents: 'Agents',
  'access-points': 'Access points',
  identity: 'Identity',
  users: 'User identity',
  runs: 'Runs',
  permissions: 'Permissions',
  deploy: 'Deploy',
  instances: 'Instances',
  new: 'New',
  edit: 'Edit',
  budgets: 'Budgets',
  hooks: 'Hooks',
  tenants: 'Tenants',
  integrations: 'Integrations',
  audit: 'Audit log',
  alerts: 'Alerts',
  networking: 'Networking',
  platform: 'Platform',
}

const MODULE_DOT: Record<string, string> = {
  '/mcplex': 'bg-module-mcplex',
  '/a2aplex': 'bg-module-a2aplex',
  '/llmplex': 'bg-module-llmplex',
  '/quotaplex': 'bg-module-quotaplex',
  '/clientplex': 'bg-module-clientplex',
  '/skillsplex': 'bg-module-skillsplex',
}

/** Prefixes that are not a route: /instances and /identity have no screen of their own. */
const NO_SCREEN = new Set(['instances', 'identity'])

function Breadcrumbs() {
  const location = useLocation()
  const segments = location.pathname.split('/').filter(Boolean)
  // A top-level screen is named by its own title; breadcrumbs only help on nested routes.
  if (segments.length < 2 || location.pathname === '/identity/users') return null
  const crumbs = segments.map((seg, i) => ({
    path: '/' + segments.slice(0, i + 1).join('/'),
    label: routeLabels[seg] ?? decodeURIComponent(seg),
    isLast: i === segments.length - 1,
    linked: !NO_SCREEN.has(seg),
  }))
  return (
    <nav aria-label="Breadcrumb" className="hidden min-w-0 flex-nowrap items-center text-sm text-muted lg:flex">
      {crumbs.map((crumb, i) => (
        <span key={crumb.path} className={`flex items-center ${crumb.isLast ? 'min-w-0' : 'shrink-0'}`}>
          {i > 0 && <span className="mx-1.5" aria-hidden="true">/</span>}
          {crumb.isLast ? (
            <span aria-current="page" title={crumb.label} className="truncate font-medium text-fg">{crumb.label}</span>
          ) : crumb.linked ? (
            <NavLink to={crumb.path} className="max-w-40 truncate underline-offset-2 hover:text-fg hover:underline">{crumb.label}</NavLink>
          ) : (
            <span>{crumb.label}</span>
          )}
        </span>
      ))}
    </nav>
  )
}

/** Ghost buttons on the always-dark navigation use the ink roles instead of the page roles. */
const inkButton = '!text-ink-muted hover:!bg-ink-raised hover:!text-ink-fg focus-visible:outline-ink-fg'
const navItem = 'flex h-8 items-center justify-between gap-2 rounded-md px-2 text-sm whitespace-nowrap focus-visible:outline-ink-fg'

const isMac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)

export default function Layout() {
  const { user, logout, ambient } = useAuth()
  const { error } = useModules()
  const location = useLocation()
  // A module route reports the failure itself (RequireModule), so the banner is for the other screens.
  const onModuleRoute = consoleModules.some((m) => location.pathname === m.path || location.pathname.startsWith(m.path + '/'))
  const { groups, hiddenForRole, access } = useNavigation()
  const [dark, toggleDark] = useDarkMode()
  const [open, setOpen] = useState(false)
  const navId = useId()
  const navigate = useNavigate()
  // A phone shows the navigation as a drawer: modal while open, closed after navigating.
  useEffect(() => { setOpen(false) }, [location.pathname])
  const drawerRef = useFocusTrap<HTMLElement>(open, () => setOpen(false))

  function handleLogout() {
    logout()
    navigate('/login', { replace: true })
  }

  function triggerCommandPalette() {
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, bubbles: true }))
  }

  const who = user?.display_name || user?.email || 'Unknown'
  const initials = who.substring(0, 2).toUpperCase()
  const posture = access.platform
  const activeTenant = access.tenantId || access.homeTenant
  const tenantTitle = 'Verified tenant scope (bound by identity token)'

  return (
    <div className="min-h-screen bg-canvas text-sm text-fg md:flex">
      <a href="#main" className="sr-only focus:not-sr-only focus:fixed focus:left-2 focus:top-2 focus:z-50 focus:rounded-md focus:bg-brand-600 focus:px-3 focus:py-2 focus:text-brand-contrast">Skip to content</a>
      {open && <div className="scrim fixed inset-0 z-30 md:hidden" aria-hidden="true" onClick={() => setOpen(false)} />}

      <aside
        id="primary-nav"
        ref={drawerRef}
        tabIndex={-1}
        aria-label="Primary"
        className={`${open ? 'fixed inset-y-0 left-0 z-40 flex w-64 overflow-y-auto' : 'hidden'} shrink-0 flex-col border-r border-ink-line bg-ink text-ink-fg md:sticky md:top-0 md:z-auto md:flex md:h-screen md:w-60`}
      >
        <div className="flex h-12 shrink-0 items-center justify-between gap-2 px-4">
          {/* The sidebar is always dark, so it uses the reversed lockup in both themes. */}
          <Link to="/overview" aria-label="AIPlex overview" onClick={() => setOpen(false)} className="rounded-md focus-visible:outline-ink-fg">
            <img src={logoReversed} alt="" className="h-6 w-auto" />
          </Link>
          <Button variant="ghost" size="sm" aria-label="Close menu" onClick={() => setOpen(false)} className={`${inkButton} md:hidden`}>Close</Button>
        </div>

        <nav aria-label="Main" className="flex-1 overflow-y-auto px-2 pb-1">
          {groups.map(({ label, items }) => (
            <div key={label} role="group" aria-label={label}>
              <p aria-hidden="true" className="flex h-6 items-end px-2 pb-0.5 text-xs font-medium text-ink-muted">{label}</p>
              <ul>
                {items.map((item) => {
                  const canOpen = openableBy(item, access)
                  const blockedByScope = item.deploymentOnly && access.isAdmin && !access.isDeploymentScoped
                  const blockLabel = blockedByScope ? 'Platform admin only' : 'Admin only'
                  const blockTitle = blockedByScope ? DEPLOYMENT_ADMIN_REASON : ADMIN_REASON
                  // Only module entries carry a purpose in the navigation; the palette shows the rest.
                  const dot = MODULE_DOT[item.to]
                  const purposeId = dot && item.purpose ? `${navId}-${item.to}-purpose` : undefined
                  return (
                    <li key={item.to}>
                      {!canOpen ? (
                        <span role="link" aria-disabled="true" title={blockTitle} className={`${navItem} cursor-not-allowed text-ink-muted`}>
                          {item.label}<span className="text-xs">{blockLabel}</span>
                        </span>
                      ) : (
                        <NavLink
                          to={item.to}
                          aria-label={item.label}
                          aria-describedby={purposeId}
                          onClick={() => setOpen(false)}
                          className={({ isActive }) => `${navItem} transition-colors ${isActive ? 'bg-ink-raised font-medium text-ink-fg' : 'text-ink-muted hover:bg-ink-raised hover:text-ink-fg'}`}
                        >
                          <span className="flex items-center gap-2">
                            {dot && <span aria-hidden="true" className={`h-1.5 w-1.5 shrink-0 rounded-full ${dot}`} />}
                            {item.label}
                          </span>
                          {purposeId && <span id={purposeId} className="text-xs font-normal text-ink-muted">{item.purpose}</span>}
                        </NavLink>
                      )}
                    </li>
                  )
                })}
              </ul>
            </div>
          ))}
          {hiddenForRole > 0 && <p className="px-2 pt-3 text-xs text-ink-muted">Configuration screens need the admin or deployer role.</p>}
        </nav>

        <div className="shrink-0 space-y-1 border-t border-ink-line px-2 py-1.5">
          <div className="flex items-center gap-2 px-2">
            <div aria-hidden="true" className="flex h-6 w-6 shrink-0 items-center justify-center rounded-full bg-ink-raised text-xs font-medium text-ink-fg">{initials}</div>
            <div className="min-w-0">
              <p className="truncate text-xs font-medium leading-4 text-ink-fg" title={user?.email}>{who}</p>
              <p className="truncate text-xs leading-4 text-ink-muted">{access.roles.length ? access.roles.join(', ') : 'no role'}</p>
            </div>
          </div>
          <div className="flex items-center gap-1">
            <Button variant="ghost" size="sm" onClick={toggleDark} className={inkButton}>{dark ? 'Use light theme' : 'Use dark theme'}</Button>
            {ambient
              ? <span className="px-2 text-xs text-ink-muted">Signed in by this server.</span>
              : <Button variant="ghost" size="sm" onClick={handleLogout} className={inkButton}>Sign out</Button>}
          </div>
        </div>
      </aside>

      <div className="flex min-w-0 flex-1 flex-col">
        <header
          aria-label="Workspace context"
          className="sticky top-0 z-20 flex h-12 shrink-0 items-center justify-between gap-3 border-b border-line bg-canvas px-4 md:px-8"
        >
          <div className="flex min-w-0 items-center gap-3">
            <Button size="sm" className="md:hidden" aria-expanded={open} aria-controls="primary-nav" onClick={() => setOpen((v) => !v)}>Menu</Button>
            <Breadcrumbs />
          </div>
          <div className="flex shrink-0 items-center gap-3 text-xs">
            {activeTenant && (() => {
              const scope = (
                <>
                  <span className="sr-only text-muted lg:not-sr-only">Tenant</span>
                  <Code>{activeTenant}</Code>
                  {access.isAdmin && access.isDeploymentScoped && <span className="hidden lg:inline"><Badge>{access.tenancyMode === 'multi' ? 'Multi-tenant' : 'Single-tenant'}</Badge></span>}
                </>
              )
              return access.isAdmin && access.isDeploymentScoped
                ? <Link to="/tenants" title={tenantTitle} className="inline-flex items-center gap-1.5 hover:underline">{scope}</Link>
                : <span title={tenantTitle} className="inline-flex items-center gap-1.5">{scope}</span>
            })()}
            {posture?.storage_backend && access.isOperator && (
              <Link to="/platform" title="Active control-plane storage backend" className="hidden items-center text-muted hover:text-fg lg:inline-flex">
                Store&nbsp;<span className="font-mono text-fg">{posture.storage_backend}</span>
              </Link>
            )}
            <Button size="sm" aria-keyshortcuts="Control+K Meta+K" onClick={triggerCommandPalette}>
              Search
              <kbd aria-hidden="true" className="hidden font-mono text-xs text-muted sm:inline">{isMac ? '⌘K' : 'Ctrl K'}</kbd>
            </Button>
          </div>
        </header>

        <main id="main" tabIndex={-1} className="min-w-0 flex-1 bg-canvas px-4 py-4 text-sm md:px-8 md:py-6 focus:outline-none">
          {error && !onModuleRoute && <Notice tone="denied" role="alert" className="mb-4">Could not load modules: {error}. Module navigation is hidden.</Notice>}
          <Outlet />
        </main>
      </div>
    </div>
  )
}
