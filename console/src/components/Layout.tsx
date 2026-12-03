import { useEffect, useId, useState } from 'react'
import { Link, NavLink, Outlet, useLocation, useNavigate } from 'react-router-dom'
import { useAuth } from '../hooks/useAuth'
import { useModules } from '../hooks/useModules'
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

function Breadcrumbs() {
  const location = useLocation()
  const segments = location.pathname.split('/').filter(Boolean)
  if (segments.length === 0) return null
  const crumbs = segments.map((seg, i) => ({
    path: '/' + segments.slice(0, i + 1).join('/'),
    label: routeLabels[seg] ?? decodeURIComponent(seg),
    isLast: i === segments.length - 1,
  }))
  return (
    <nav aria-label="Breadcrumb" className="flex flex-wrap items-center text-sm text-gray-600 dark:text-gray-400">
      {crumbs.map((crumb, i) => (
        <span key={crumb.path} className="flex items-center">
          {i > 0 && <span className="mx-1.5 text-gray-400" aria-hidden="true">/</span>}
          {crumb.isLast ? (
            <span aria-current="page" className="text-gray-900 dark:text-white font-medium">{crumb.label}</span>
          ) : (
            <NavLink to={crumb.path} className="hover:text-gray-900 dark:hover:text-gray-200 underline-offset-2 hover:underline">{crumb.label}</NavLink>
          )}
        </span>
      ))}
    </nav>
  )
}

const linkBase = 'rounded-lg px-3 py-1.5 text-sm focus-visible:outline-current focus-visible:outline-offset-[-2px]'

export default function Layout() {
  const { user, logout, ambient } = useAuth()
  const { error } = useModules()
  const { groups, hiddenForRole, access } = useNavigation()
  const [dark, toggleDark] = useDarkMode()
  const [open, setOpen] = useState(false)
  const navId = useId()
  const navigate = useNavigate()
  const location = useLocation()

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
  const otelActive = Boolean(posture?.otel_traces_exported || posture?.otel_metrics_exported || posture?.otel_logs_exported)

  return (
    <div className="min-h-screen md:flex bg-gray-50 dark:bg-gray-950 text-gray-900 dark:text-gray-100">
      <a href="#main" className="sr-only focus:not-sr-only focus:fixed focus:left-2 focus:top-2 focus:z-50 focus:rounded focus:bg-brand-600 focus:px-3 focus:py-2 focus:text-brand-contrast">Skip to content</a>
      {/* Phone top bar */}
      <header className="md:hidden flex items-center justify-between bg-gray-900 text-white px-4 py-2 sticky top-0 z-30 border-b border-gray-800">
        <Link to="/overview" aria-label="AIPlex overview" className="rounded focus-visible:outline-current">
          <img src={logoReversed} alt="" className="h-7 w-auto" />
        </Link>
        <div className="flex items-center gap-2">
          <button type="button" onClick={triggerCommandPalette} className="rounded border border-gray-700 px-2.5 py-1.5 text-xs text-gray-200">
            Search
          </button>
          <button type="button" aria-expanded={open} aria-controls="primary-nav" onClick={() => setOpen((v) => !v)} className="rounded border border-gray-600 px-3 py-1.5 text-sm focus-visible:outline-current">
            Menu
          </button>
        </div>
      </header>
      {open && <div className="md:hidden fixed inset-0 z-30 bg-black/50" aria-hidden="true" onClick={() => setOpen(false)} />}

      <aside
        id="primary-nav"
        ref={drawerRef}
        tabIndex={-1}
        aria-label="Primary"
        className={`${open ? 'flex fixed inset-y-0 left-0 z-40 w-64 overflow-y-auto' : 'hidden'} md:flex md:sticky md:top-0 md:h-screen md:w-60 md:z-auto bg-gray-900 text-white flex-col shrink-0 border-r border-gray-800`}
      >
        <div className="flex items-center justify-between gap-2 border-b border-gray-800 px-4 py-3.5">
          {/* The sidebar is always dark, so it uses the reversed lockup in both themes. */}
          <Link to="/overview" aria-label="AIPlex overview" onClick={() => setOpen(false)} className="rounded focus-visible:outline-current">
            <img src={logoReversed} alt="" className="h-7 w-auto" />
          </Link>
          <button type="button" aria-label="Close menu" onClick={() => setOpen(false)} className="rounded border border-gray-600 px-3 py-1.5 text-sm focus-visible:outline-current md:hidden">Close</button>
        </div>

        <nav aria-label="Main" className="flex-1 space-y-4 overflow-y-auto px-2.5 py-3.5">
          {groups.map(({ label, items }) => (
            <div key={label} role="group" aria-label={label}>
              <p aria-hidden="true" className="px-3 pb-1 text-[11px] font-semibold uppercase tracking-wider text-gray-400">{label}</p>
              <ul className="space-y-0.5">
                {items.map((item) => {
                  const canOpen = openableBy(item, access)
                  const blockedByScope = item.deploymentOnly && access.isAdmin && !access.isDeploymentScoped
                  const blockLabel = blockedByScope ? 'Platform admin only' : 'Admin only'
                  const blockTitle = blockedByScope ? DEPLOYMENT_ADMIN_REASON : ADMIN_REASON
                  const purposeId = item.purpose ? `${navId}-${item.to}-purpose` : undefined
                  const dot = MODULE_DOT[item.to]
                  return (
                    <li key={item.to}>
                      {!canOpen ? (
                        <span role="link" aria-disabled="true" title={blockTitle} className={`${linkBase} block cursor-not-allowed text-gray-400`}>
                          {item.label}<span className="block text-[11px] text-gray-500">{blockLabel}</span>
                        </span>
                      ) : (
                        <NavLink
                          to={item.to}
                          aria-label={item.label}
                          aria-describedby={purposeId}
                          onClick={() => setOpen(false)}
                          className={({ isActive }) => `${linkBase} group flex items-center justify-between gap-2 transition-colors ${isActive ? 'bg-brand-600 font-medium text-brand-contrast' : 'text-gray-200 hover:bg-gray-800/90'}`}
                        >
                          <span className="flex items-center gap-2 min-w-0 truncate">
                            {dot && <span aria-hidden="true" className={`w-1.5 h-1.5 rounded-full shrink-0 ${dot}`} />}
                            <span className="truncate">{item.label}</span>
                          </span>
                          {item.purpose && (
                            <span id={purposeId} className="text-right text-[11px] font-normal text-gray-400 group-aria-[current=page]:text-brand-contrast/80 truncate max-w-[105px]">
                              {item.purpose}
                            </span>
                          )}
                        </NavLink>
                      )}
                    </li>
                  )
                })}
              </ul>
            </div>
          ))}
          {hiddenForRole > 0 && <p className="px-3 text-xs text-gray-400">Configuration screens need the admin or deployer role.</p>}
        </nav>

        <div className="border-t border-gray-800 p-3.5 space-y-2.5 bg-gray-900/90">
          <button type="button" onClick={toggleDark} className="flex items-center gap-2 text-xs text-gray-300 hover:text-white transition-colors w-full">
            <span aria-hidden="true">{dark ? '☀' : '☾'}</span>
            <span>{dark ? 'Light mode' : 'Dark mode'}</span>
          </button>
          <div className="flex items-center gap-2.5">
            <div aria-hidden="true" className="w-8 h-8 rounded-full bg-brand-600 flex items-center justify-center text-xs font-bold text-brand-contrast shrink-0">{initials}</div>
            <div className="flex-1 min-w-0">
              <p className="text-xs font-medium text-white truncate" title={user?.email}>{who}</p>
              <p className="text-[11px] text-gray-400 truncate">{access.roles.length ? access.roles.join(', ') : 'no role'}</p>
            </div>
          </div>
          {ambient
            ? <p className="text-[11px] text-gray-400">Signed in by this server.</p>
            : <button type="button" onClick={handleLogout} className="w-full text-left text-xs text-gray-300 hover:text-white underline-offset-2 hover:underline">Sign out</button>}
        </div>
      </aside>

      <div className="flex-1 min-w-0 flex flex-col">
        {/* Global Single-Pane Workspace Bar */}
        <header
          aria-label="Workspace context"
          className="sticky top-0 z-20 flex flex-wrap items-center justify-between gap-3 border-b border-gray-200 dark:border-gray-800 bg-white/95 dark:bg-gray-900/95 backdrop-blur px-4 md:px-6 py-2.5"
        >
          <div className="flex flex-wrap items-center gap-3 min-w-0">
            <Breadcrumbs />
          </div>
          <div className="flex flex-wrap items-center gap-2 text-xs">
            {activeTenant && (
              access.isAdmin && access.isDeploymentScoped ? (
                <Link
                  to="/tenants"
                  title="Verified tenant scope (bound by identity token)"
                  className="inline-flex items-center gap-1.5 rounded-md border border-gray-200 dark:border-gray-700 bg-gray-50 dark:bg-gray-800 px-2.5 py-1 hover:border-brand-500 transition-colors"
                >
                  <span className="text-gray-500 dark:text-gray-400">Tenant</span>
                  <code className="font-mono font-medium text-gray-900 dark:text-gray-100">{activeTenant}</code>
                  <span className="rounded bg-brand-50 dark:bg-brand-950/70 px-1.5 py-0.5 text-[10px] font-medium text-brand-700 dark:text-brand-300">
                    {access.tenancyMode === 'multi' ? 'Multi' : 'Single'}
                  </span>
                </Link>
              ) : (
                <span
                  title="Verified tenant scope (bound by identity token)"
                  className="inline-flex items-center gap-1.5 rounded-md border border-gray-200 dark:border-gray-700 bg-gray-50 dark:bg-gray-800 px-2.5 py-1"
                >
                  <span className="text-gray-500 dark:text-gray-400">Tenant</span>
                  <code className="font-mono font-medium text-gray-900 dark:text-gray-100">{activeTenant}</code>
                </span>
              )
            )}
            {posture?.storage_backend && access.isOperator && (
              <Link
                to="/platform"
                title="Active control-plane storage backend"
                className="hidden sm:inline-flex items-center gap-1.5 rounded-md border border-gray-200 dark:border-gray-700 px-2 py-1 text-gray-600 dark:text-gray-300 hover:border-gray-300 dark:hover:border-gray-600"
              >
                <span className="w-1.5 h-1.5 rounded-full bg-status-ok-fg" aria-hidden="true" />
                <span className="font-mono">{posture.storage_backend}</span>
              </Link>
            )}
            {posture?.iap_enabled && (
              <span className="hidden lg:inline-flex rounded-md bg-status-ok-bg text-status-ok-fg px-2 py-1 font-medium">IAP</span>
            )}
            {otelActive && (
              <span className="hidden lg:inline-flex rounded-md bg-brand-50 dark:bg-brand-950/60 text-brand-700 dark:text-brand-300 px-2 py-1 font-medium">OTel</span>
            )}
            <button
              type="button"
              onClick={triggerCommandPalette}
              aria-label="Open command palette"
              className="hidden md:inline-flex items-center gap-2 rounded-md border border-gray-200 dark:border-gray-700 bg-gray-50 dark:bg-gray-800 px-2.5 py-1 text-gray-600 dark:text-gray-300 hover:border-gray-300 dark:hover:border-gray-600"
            >
              <span>Jump…</span>
              <kbd className="rounded bg-white dark:bg-gray-900 border border-gray-200 dark:border-gray-700 px-1 py-0.5 font-mono text-[10px]">⌘K</kbd>
            </button>
          </div>
        </header>

        <main id="main" tabIndex={-1} className="flex-1 min-w-0 p-4 md:p-6 focus:outline-none">
          {error && <p role="alert" className="mb-4 text-status-denied-fg">Module discovery unavailable. Module navigation is hidden.</p>}
          <Outlet />
        </main>
      </div>
    </div>
  )
}
