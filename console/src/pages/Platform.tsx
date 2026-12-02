import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { getPlatformPosture } from '../api/integrations'
import CopyButton from '../components/CopyButton'
import { ErrorNotice } from '../components/Forbidden'

const STORAGE_OPTIONS = [
  {
    id: 'memory',
    name: 'In-Memory',
    fit: 'Ephemeral tests & aiplex dev',
    managed: 'None (resets on restart)',
    env: 'AIPLEX_STORAGE_BACKEND=memory',
  },
  {
    id: 'sqlite',
    name: 'SQLite WAL (Pure Go)',
    fit: 'Single-node OSS, laptops, SMB, CI',
    managed: 'Zero external DB (single file + Litestream optional)',
    env: 'AIPLEX_STORAGE_BACKEND=sqlite AIPLEX_SQLITE_PATH=/var/lib/aiplex/aiplex.db',
  },
  {
    id: 'postgres',
    name: 'PostgreSQL 16+ (pgx)',
    fit: 'HA multi-replica & multi-tenant enterprise',
    managed: 'Cloud SQL, AlloyDB, AWS RDS/Aurora, Azure Flexible, Neon',
    env: 'AIPLEX_STORAGE_BACKEND=postgres AIPLEX_DATABASE_URL=postgres://…',
  },
  {
    id: 'firestore',
    name: 'Google Cloud Firestore',
    fit: 'GCP-native serverless / GKE deployments',
    managed: 'Google Cloud Firestore (native mode)',
    env: 'AIPLEX_STORAGE_BACKEND=firestore GCP_PROJECT=my-project',
  },
]

const APACHE2_CAPABILITIES = [
  ['Single & Multi-Tenant Directory + Verified Isolation', 'Included · Apache 2.0'],
  ['OIDC / SAML / Google IAP / Multi-Cloud WIF (AWS, GCP, Azure, GitHub)', 'Included · Apache 2.0'],
  ['Persistent Control-Plane Audit Log + SIEM NDJSON Export', 'Included · Apache 2.0'],
  ['QuotaPlex Budgets, Cost Accounting & Proactive Slack/PagerDuty Alerts', 'Included · Apache 2.0'],
  ['Standalone EnvoyLite & Rust ext_authz Sidecar (RS256/ES256/ES384)', 'Included · Apache 2.0'],
  ['Enterprise MDM Fleet Export (Jamf, Kandji, Intune, FleetDM, OS files)', 'Included · Apache 2.0'],
  ['Pluggable Storage (SQLite WAL, PostgreSQL, Firestore) + OTel GenAI Pack', 'Included · Apache 2.0'],
]

export default function Platform() {
  const query = useQuery({ queryKey: ['platform-posture'], queryFn: getPlatformPosture, retry: false })
  const data = query.data
  const activeBackend = data?.posture.storage_backend ?? 'unknown'

  return (
    <div className="space-y-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="space-y-1">
          <div className="flex items-center gap-2.5">
            <h1 className="text-2xl font-bold tracking-tight">Platform &amp; Storage</h1>
            <span className="rounded-md bg-status-ok-bg text-status-ok-fg px-2 py-0.5 text-xs font-medium">
              {data?.license || 'Apache-2.0'} Forever
            </span>
          </div>
          <p className="text-sm text-gray-600 dark:text-gray-400">
            Live deployment posture, subsystem readiness probes, pluggable database options, and GitOps export controls.
          </p>
        </div>
        <button
          type="button"
          onClick={() => query.refetch()}
          className="rounded-lg border border-gray-300 dark:border-gray-700 px-3 py-1.5 text-sm hover:bg-gray-50 dark:hover:bg-gray-800"
        >
          Refresh probes
        </button>
      </header>

      {query.isError && <ErrorNotice error={query.error} need="operator" what="platform posture" onRetry={() => query.refetch()} />}

      {/* Live Subsystem Probes */}
      <section aria-label="Subsystem readiness probes" className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-5 gap-3">
        {(data?.probes ?? []).map((p) => (
          <div key={p.name} className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-4 space-y-1">
            <div className="flex items-center justify-between">
              <span className="text-xs font-semibold uppercase tracking-wider text-gray-500">{p.name}</span>
              <span className={`inline-block w-2 h-2 rounded-full ${p.healthy ? 'bg-status-ok-fg' : 'bg-status-denied-fg'}`} aria-label={p.healthy ? 'healthy' : 'unhealthy'} />
            </div>
            <p className="text-sm font-medium text-gray-900 dark:text-white">{p.healthy ? 'Healthy' : 'Degraded'}</p>
            <p className="text-xs font-mono text-gray-500 truncate" title={p.detail}>{p.detail || '—'}</p>
          </div>
        ))}
      </section>

      {/* Pluggable Storage Matrix */}
      <section className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 overflow-hidden">
        <div className="border-b border-gray-200 dark:border-gray-800 px-5 py-3.5 flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-sm font-semibold">Pluggable Storage &amp; Managed Database Options</h2>
            <p className="text-xs text-gray-500">Zero vendor lock-in: start on zero-config SQLite WAL and scale seamlessly to managed PostgreSQL or Firestore.</p>
          </div>
          <span className="rounded-md bg-brand-50 dark:bg-brand-950/60 px-2.5 py-1 text-xs font-mono font-medium text-brand-700 dark:text-brand-300">
            Active: {activeBackend}
          </span>
        </div>
        <div className="overflow-x-auto">
          <table className="w-full text-left text-sm">
            <thead className="border-b border-gray-200 dark:border-gray-800 bg-gray-50 dark:bg-gray-950/50 text-xs font-medium text-gray-500">
              <tr>
                <th className="px-4 py-2.5">Backend</th>
                <th className="px-4 py-2.5">Best for</th>
                <th className="px-4 py-2.5">Managed options</th>
                <th className="px-4 py-2.5">Configuration</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-gray-200 dark:divide-gray-800">
              {STORAGE_OPTIONS.map((opt) => {
                const isActive = activeBackend === opt.id
                return (
                  <tr key={opt.id} className={isActive ? 'bg-brand-50/40 dark:bg-brand-950/20' : ''}>
                    <td className="px-4 py-3 font-medium whitespace-nowrap">
                      {opt.name}
                      {isActive && <span className="ml-2 rounded-full bg-status-ok-bg text-status-ok-fg px-2 py-0.5 text-[11px]">Active</span>}
                    </td>
                    <td className="px-4 py-3 text-xs text-gray-600 dark:text-gray-400">{opt.fit}</td>
                    <td className="px-4 py-3 text-xs text-gray-600 dark:text-gray-400">{opt.managed}</td>
                    <td className="px-4 py-3 font-mono text-xs text-gray-700 dark:text-gray-300">
                      <div className="flex items-center gap-2">
                        <span className="truncate max-w-[260px]" title={opt.env}>{opt.env}</span>
                        <CopyButton text={opt.env} label={`${opt.name} env`} />
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      </section>

      {/* Apache 2.0 Forever Capabilities & GitOps */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-6">
        <section className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5 space-y-3">
          <h2 className="text-sm font-semibold">Zero-Paywall Enterprise Core (Apache 2.0 Forever)</h2>
          <ul className="divide-y divide-gray-200 dark:divide-gray-800 text-xs">
            {APACHE2_CAPABILITIES.map(([feat, badge]) => (
              <li key={feat} className="py-2 flex items-center justify-between gap-3">
                <span className="text-gray-700 dark:text-gray-300">{feat}</span>
                <span className="shrink-0 rounded bg-status-ok-bg text-status-ok-fg px-2 py-0.5 font-medium">{badge}</span>
              </li>
            ))}
          </ul>
        </section>

        <section className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 p-5 space-y-4">
          <h2 className="text-sm font-semibold">Declarative GitOps &amp; CLI Primitives</h2>
          <p className="text-xs text-gray-600 dark:text-gray-400">
            Export your entire tenant configuration for GitOps reviews, render offline MDM bundles, or run a persistent local stack with SQLite WAL.
          </p>
          <div className="space-y-2.5 text-xs font-mono">
            {[
              ['Export tenant snapshot', 'aiplex export --out ./tenant-snapshot.json'],
              ['Persistent local dev stack', 'aiplex dev --persist --quota-tariff'],
              ['Offline Jamf MDM bundle', 'aiplex mdm export --target jamf --os macos --out-dir ./mdm'],
              ['Offline EnvoyLite + IAP', 'aiplex envoylite render --mode docker-compose --iap --iap-audience /projects/...'],
            ].map(([label, cmd]) => (
              <div key={label} className="rounded-lg border border-gray-200 dark:border-gray-800 bg-gray-50 dark:bg-gray-950 p-2.5 flex items-center justify-between gap-2">
                <div className="min-w-0">
                  <span className="block font-sans text-[11px] text-gray-500">{label}</span>
                  <span className="block truncate">{cmd}</span>
                </div>
                <CopyButton text={cmd} label={label} />
              </div>
            ))}
          </div>
          <div className="flex flex-wrap gap-3 text-xs">
            <Link to="/integrations" className="text-brand-600 hover:underline font-medium">Open Integrations Studio →</Link>
            <Link to="/audit" className="text-brand-600 hover:underline font-medium">Inspect Audit Log →</Link>
          </div>
        </section>
      </div>
    </div>
  )
}
