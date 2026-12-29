import { lazy } from 'react'
import { Routes, Route, Navigate, useLocation } from 'react-router-dom'
import { canReadRuns, useAccess } from './hooks/useAccess'
import { AuthProvider, useAuth } from './hooks/useAuth'
import { ToastProvider } from './components/Toast'
import Layout from './components/Layout'
import { consoleModules } from './modules'
import { ModuleProvider, RequireModule } from './hooks/useModules'
import Overview from './pages/Overview'
import Login from './pages/Login'
import { RequireRole } from './components/Forbidden'
import CommandPalette from './components/CommandPalette'
import { Loading, LinkButton, Page, PageHeader, Code } from './components/ui'

const Dashboard = lazy(() => import('./pages/Dashboard'))
const Agents = lazy(() => import('./pages/Agents'))
const FleetDevices = lazy(() => import('./pages/Fleet').then((m) => ({ default: m.FleetDevices })))
const FleetRings = lazy(() => import('./pages/Fleet').then((m) => ({ default: m.FleetRings })))
const FleetRollouts = lazy(() => import('./pages/Fleet').then((m) => ({ default: m.FleetRollouts })))
const AccessPoints = lazy(() => import('./pages/AccessPoints'))
const Hooks = lazy(() => import('./pages/Hooks'))
const Policies = lazy(() => import('./pages/Policies'))
const UserIdentity = lazy(() => import('./pages/UserIdentity'))
const Deploy = lazy(() => import('./pages/Deploy'))
const Permissions = lazy(() => import('./pages/Permissions'))
const InstanceDetail = lazy(() => import('./pages/InstanceDetail'))
const Runs = lazy(() => import('./pages/Runs'))
const QuotaBudgets = lazy(() => import('./pages/QuotaTabs').then((m) => ({ default: m.QuotaBudgets })))
const QuotaOrganization = lazy(() => import('./pages/QuotaTabs').then((m) => ({ default: m.QuotaOrganization })))
const Usage = lazy(() => import('./pages/Usage'))
const Tenants = lazy(() => import('./pages/Tenants'))
const IntegrationsHub = lazy(() => import('./pages/IntegrationsHub'))
const AuditLog = lazy(() => import('./pages/AuditLog'))
const Alerts = lazy(() => import('./pages/Alerts'))
const Networking = lazy(() => import('./pages/Networking'))
const Platform = lazy(() => import('./pages/Platform'))
const Marketplace = lazy(() => import('./pages/Marketplace'))
const Approvals = lazy(() => import('./pages/Approvals'))
const Memory = lazy(() => import('./pages/Memory'))
const Me = lazy(() => import('./pages/Me'))
const Setup = lazy(() => import('./pages/Setup'))
const BillingReconcile = lazy(() => import('./pages/BillingReconcile'))

function RequireAuth({ children }: { children: React.ReactNode }) {
  const { isAuthenticated, verifying } = useAuth()
  const location = useLocation()

  if (verifying) return <div className="p-6"><Loading label="Verifying identity" /></div>
  if (!isAuthenticated) {
    return <Navigate to="/login" state={{ from: location }} replace />
  }

  return <>{children}</>
}

function RunsRoute() {
  const { scopes } = useAccess()
  if (canReadRuns(scopes)) return <Runs />
  return <Page>
    <PageHeader
      title="You need permission to read runs"
      description={<>Ask an administrator for the <Code>aiplex:runs:read</Code> scope, then sign in again.</>}
      back={{ to: '/overview', label: 'Back to overview' }}
    />
  </Page>
}

function NotFound() {
  const { pathname } = useLocation()
  return (
    <div role="alert">
      <Page>
        <PageHeader
          title="Page not found"
          description={<>There is no screen at <Code>{pathname}</Code>.</>}
          actions={<LinkButton to="/overview">Go to overview</LinkButton>}
        />
      </Page>
    </div>
  )
}

function AppRoutes() {
  const { isAuthenticated } = useAuth()
  return (
    <>
      {isAuthenticated && <CommandPalette />}
      <Routes>
        <Route path="/login" element={<Login />} />
        <Route
          element={
            <RequireAuth>
              <Layout />
            </RequireAuth>
          }
        >
          <Route path="/" element={<Navigate to="/overview" replace />} />
          <Route path="/overview" element={<Overview />} />
          <Route path="/dashboard" element={<RequireRole need="admin" what="The dashboard"><Dashboard /></RequireRole>} />
          {consoleModules.map(({ name, path, component: Component }) => (
            <Route key={name} path={path} element={<RequireRole need="operator" what="This screen"><RequireModule name={name}><Component /></RequireModule></RequireRole>} />
          ))}
          <Route path="/quotaplex/budgets" element={<RequireRole need="budgets" what="Budget management"><RequireModule name="quotaplex"><QuotaBudgets /></RequireModule></RequireRole>} />
          <Route path="/quotaplex/organization" element={<RequireRole need="operator" what="QuotaPlex"><RequireModule name="quotaplex"><QuotaOrganization /></RequireModule></RequireRole>} />
          <Route path="/quotaplex/usage" element={<Navigate to="/usage" replace />} />
          <Route path="/usage" element={<Usage />} />
          <Route path="/me" element={<Me />} />
          <Route path="/me/budgets" element={<Me />} />
          <Route path="/marketplace" element={<Marketplace />} />
          <Route path="/memory" element={<Memory />} />
          <Route path="/approvals" element={<Approvals />} />
          <Route path="/agents" element={<RequireRole need="operator" what="Agents"><Agents /></RequireRole>} />
          <Route path="/fleet" element={<RequireRole need="operator" what="Fleet"><FleetRollouts /></RequireRole>} />
          <Route path="/fleet/rings" element={<RequireRole need="operator" what="Fleet"><FleetRings /></RequireRole>} />
          <Route path="/fleet/devices" element={<RequireRole need="operator" what="Fleet"><FleetDevices /></RequireRole>} />
          <Route path="/access-points/*" element={<AccessPoints />} />
          <Route path="/hooks" element={<RequireRole need="operator" what="Hooks"><Hooks /></RequireRole>} />
          <Route path="/policies" element={<RequireRole need="operator" what="Access policies"><Policies /></RequireRole>} />
          <Route path="/identity" element={<Navigate to="/identity/users" replace />} />
          <Route path="/identity/users" element={<RequireRole need="operator" what="User identity"><UserIdentity initialTab="providers" /></RequireRole>} />
          <Route path="/identity/oauth-profiles" element={<RequireRole need="operator" what="OAuth profiles"><UserIdentity initialTab="oauth-profiles" /></RequireRole>} />
          <Route path="/identity/agents" element={<RequireRole need="operator" what="Agent federation"><UserIdentity initialTab="agent-federation" /></RequireRole>} />
          <Route path="/runs" element={<RequireRole need="operator" what="Runs"><RunsRoute /></RequireRole>} />
          <Route path="/deploy" element={<RequireRole need="operator" what="Deploy"><Deploy /></RequireRole>} />
          <Route path="/permissions" element={<RequireRole need="admin" what="Permissions"><Permissions /></RequireRole>} />
          <Route path="/instances/:id" element={<RequireRole need="operator" what="Instances"><InstanceDetail /></RequireRole>} />
          <Route path="/tenants" element={<RequireRole need="admin" what="Tenant management"><Tenants /></RequireRole>} />
          <Route path="/integrations" element={<RequireRole need="operator" what="Integrations"><IntegrationsHub /></RequireRole>} />
          <Route path="/audit" element={<RequireRole need="operator" what="Audit log"><AuditLog /></RequireRole>} />
          <Route path="/alerts" element={<RequireRole need="operator" what="Alerts"><Alerts /></RequireRole>} />
          <Route path="/networking" element={<RequireRole need="operator" what="Networking"><Networking /></RequireRole>} />
          <Route path="/platform" element={<RequireRole need="operator" what="Platform"><Platform /></RequireRole>} />
          <Route path="/setup" element={<RequireRole need="admin" what="Setup checks"><Setup /></RequireRole>} />
          <Route path="/billing/reconcile" element={<RequireRole need="admin" what="Billing reconciliation"><BillingReconcile /></RequireRole>} />
          <Route path="*" element={<NotFound />} />
        </Route>
      </Routes>
    </>
  )
}

export default function App() {
  return (
    <AuthProvider>
      <ModuleProvider>
        <ToastProvider>
          <AppRoutes />
        </ToastProvider>
      </ModuleProvider>
    </AuthProvider>
  )
}
