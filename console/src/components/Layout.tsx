import { Suspense, useEffect, useId, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { accessPointView, getAccessPoint } from '../api/accessPoints'
import { Link, NavLink, Outlet, useLocation, useNavigate } from 'react-router-dom'
import { Button, Notice, Code, Badge, Loading, ModuleDot } from './ui'
import ErrorBoundary from './ErrorBoundary'
import { useAuth } from '../hooks/useAuth'
import { useModules } from '../hooks/useModules'
import { consoleModules } from '../modules'
import { moduleMeta } from '../moduleMeta'
import { ADMIN_REASON, DEPLOYMENT_ADMIN_REASON } from '../hooks/useAccess'
import { openableBy, useNavigation } from './navigation'
import { useFocusTrap } from '../hooks/useFocusTrap'
import { useDarkMode } from '../theme'
import logoReversed from '../brand/aiplex-lockup-horizontal-reversed.svg'

// A navigation entry is a module when the registry has its path; its dot comes from there.
const MODULE_OF: Record<string, string> = Object.fromEntries(moduleMeta.map((m) => [m.path, m.name]))

/** `accessPoint` marks the crumb that names an access point, which is labelled by its display name once known. */
interface Crumb { label: string; to?: string; accessPoint?: boolean }

/**
 * Breadcrumbs name only object routes, where the tabs and the title do not say where you are.
 * Anything else (top-level screens, tab routes) has none. A crumb with no `to` has no screen of its own.
 */
function crumbsFor(pathname: string): Crumb[] | null {
  const segments = pathname.split('/').filter(Boolean).map((seg) => { try { return decodeURIComponent(seg) } catch { return seg } })
  if (segments[0] === 'access-points' && segments.length === 2 && segments[1] !== 'new') {
    return [{ label: 'Access points', to: '/access-points' }, { label: segments[1], accessPoint: true }]
  }
  if (segments[0] === 'access-points' && segments.length === 3 && segments[2] === 'edit') {
    return [{ label: 'Access points', to: '/access-points' }, { label: segments[1], to: `/access-points/${encodeURIComponent(segments[1])}`, accessPoint: true }, { label: 'Edit' }]
  }
  // An instance page has no breadcrumb: its header links back to its module's page, the only place instances are listed.
  return null
}

function Breadcrumbs() {
  const location = useLocation()
  const crumbs = crumbsFor(location.pathname)
  if (!crumbs) return null
  const named = crumbs.find((c) => c.accessPoint)
  return named ? <AccessPointCrumbs id={named.label} crumbs={crumbs} /> : <CrumbList crumbs={crumbs} />
}

/** Labels the access point crumb by its display name, as the page title does; the ID stays until the record loads or when it has no name. */
function AccessPointCrumbs({ id, crumbs }: { id: string; crumbs: Crumb[] }) {
  const record = useQuery({ queryKey: ['access-point', id], queryFn: () => getAccessPoint(id), retry: false })
  const name = record.data ? accessPointView(record.data).display_name : undefined
  return <CrumbList crumbs={name ? crumbs.map((c) => (c.accessPoint ? { ...c, label: name } : c)) : crumbs} />
}

function CrumbList({ crumbs }: { crumbs: Crumb[] }) {
  return (
    <nav aria-label="Breadcrumb" className="hidden min-w-0 flex-nowrap items-center text-sm text-muted lg:flex">
      {crumbs.map((crumb, i) => {
        const isLast = i === crumbs.length - 1
        return (
          <span key={i} className={`flex items-center ${isLast ? 'min-w-0' : 'shrink-0'}`}>
            {i > 0 && <span className="mx-1.5" aria-hidden="true">/</span>}
            {isLast ? (
              <span aria-current="page" title={crumb.label} className="truncate font-medium text-fg">{crumb.label}</span>
            ) : crumb.to ? (
              <NavLink to={crumb.to} className="max-w-40 truncate underline-offset-2 hover:text-fg hover:underline">{crumb.label}</NavLink>
            ) : (
              <span>{crumb.label}</span>
            )}
          </span>
        )
      })}
    </nav>
  )
}

const navItem = 'nav-item flex h-10 md:h-8 items-center justify-between gap-2 rounded-md px-2 text-sm whitespace-nowrap focus-visible:outline-ink-fg'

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
  // Do not leave a keyboard trap on the desktop after rotating a tablet.
  useEffect(() => {
    if (!open || !window.matchMedia) return
    const desktop = window.matchMedia('(min-width: 768px)')
    const closeOnDesktop = () => { if (desktop.matches) setOpen(false) }
    desktop.addEventListener('change', closeOnDesktop)
    return () => desktop.removeEventListener('change', closeOnDesktop)
  }, [open])
  const drawerRef = useFocusTrap<HTMLElement>(open, () => setOpen(false))

  function handleLogout() {
    logout()
    navigate('/login', { replace: true })
  }

  function triggerCommandPalette() {
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, bubbles: true }))
  }

  const who = user?.display_name || user?.email || user?.subject || user?.principal_id || user?.sub || 'Unknown'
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
        role={open ? 'dialog' : undefined}
        aria-modal={open || undefined}
        className={`${open ? 'fixed inset-y-0 left-0 z-40 flex w-72 max-w-full overflow-y-auto' : 'hidden'} shrink-0 flex-col border-r border-ink-line bg-ink text-ink-fg md:sticky md:top-0 md:z-auto md:flex md:h-screen md:w-64`}
      >
        <div className="flex h-12 shrink-0 items-center justify-between gap-2 px-4">
          {/* The sidebar is always dark, so it uses the reversed lockup in both themes. */}
          <Link to="/overview" aria-label="AIPlex overview" onClick={() => setOpen(false)} className="rounded-md focus-visible:outline-ink-fg">
            <img src={logoReversed} alt="" className="h-6 w-auto" />
          </Link>
          <Button variant="ink" size="sm" aria-label="Close menu" onClick={() => setOpen(false)} className="md:hidden">Close</Button>
        </div>

        <nav aria-label="Main" className="flex-1 overflow-y-auto px-2 pb-1">
          {groups.map(({ label, items }) => (
            <div key={label} role="group" aria-label={label}>
              <p aria-hidden="true" className="flex h-6 items-end px-2 pb-0.5 text-xs font-semibold text-ink-fg">{label}</p>
              <ul>
                {items.map((item) => {
                  const canOpen = openableBy(item, access)
                  const blockedByScope = item.deploymentOnly && access.isAdmin && !access.isDeploymentScoped
                  const blockLabel = item.to === '/runs' ? 'Read grant required' : blockedByScope ? 'Platform admin only' : 'Admin only'
                  const blockTitle = item.to === '/runs' ? 'You need the aiplex:runs:read scope.' : blockedByScope ? DEPLOYMENT_ADMIN_REASON : ADMIN_REASON
                  // Only module entries carry a purpose in the navigation; the palette shows the rest.
                  const module = MODULE_OF[item.to]
                  const purposeId = module && item.purpose ? `${navId}-${item.to}-purpose` : undefined
                  return (
                    <li key={item.to}>
                      {!canOpen ? (
                        <span role="link" aria-disabled="true" title={blockTitle} className={`${navItem} cursor-not-allowed text-ink-muted`}>
                          {item.label}<span className="text-xs">{blockLabel}</span>
                        </span>
                      ) : (
                        <NavLink
                          to={item.to}
                          aria-describedby={purposeId}
                          onClick={() => setOpen(false)}
                          className={({ isActive }) => `${navItem} transition-colors ${isActive ? 'bg-ink-raised font-medium text-ink-fg' : 'text-ink-muted hover:bg-ink-raised hover:text-ink-fg'}`}
                        >
                          <span className="flex items-center gap-2">
                            {module && <ModuleDot module={module} />}
                            {item.label}
                          </span>
                          {/* The purpose is the link's description, not part of its name, so the name is the label alone. */}
                          {purposeId && <span id={purposeId} aria-hidden="true" className="text-xs font-normal text-ink-muted">{item.purpose}</span>}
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
              <p className="truncate text-xs font-medium leading-4 text-ink-fg" title={user?.email || user?.subject || user?.principal_id || user?.sub}>{who}</p>
              <p className="truncate text-xs leading-4 text-ink-muted">{access.roles.length ? access.roles.join(', ') : 'no role'}</p>
            </div>
          </div>
          <div className="flex items-center gap-1">
            <Button variant="ink" size="sm" onClick={toggleDark}>{dark ? 'Use light theme' : 'Use dark theme'}</Button>
            {ambient
              ? <span className="px-2 text-xs text-ink-muted">Signed in by this server.</span>
              : <Button variant="ink" size="sm" onClick={handleLogout}>Sign out</Button>}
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
          <div className="flex min-w-0 items-center gap-3 text-xs">
            {activeTenant && (() => {
              const scope = (
                <>
                  <span className="sr-only text-muted lg:not-sr-only">Tenant</span>
                  <span className="min-w-0 truncate" title={activeTenant}><Code>{activeTenant}</Code></span>
                  {access.isAdmin && access.isDeploymentScoped && <span className="hidden lg:inline"><Badge>{access.tenancyMode === 'unknown' ? 'Tenant mode unknown' : access.tenancyMode === 'multi' ? 'Multi-tenant' : 'Single-tenant'}</Badge></span>}
                </>
              )
              return access.isAdmin && access.isDeploymentScoped
                ? <Link to="/tenants" title={tenantTitle} className="inline-flex min-w-0 items-center gap-1.5 hover:underline">{scope}</Link>
                : <span title={tenantTitle} className="inline-flex min-w-0 items-center gap-1.5">{scope}</span>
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
          <ErrorBoundary key={location.pathname} inline>
            <Suspense fallback={<Loading label="Loading screen" />}>
              <Outlet />
            </Suspense>
          </ErrorBoundary>
        </main>
      </div>
    </div>
  )
}
