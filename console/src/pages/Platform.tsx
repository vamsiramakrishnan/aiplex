import { useQuery } from '@tanstack/react-query'
import { getPlatformPosture, type SubsystemProbe } from '../api/integrations'
import { ErrorNotice, isForbidden } from '../components/Forbidden'
import { useAccess } from '../hooks/useAccess'
import { CodeBlock, EmptyState, LinkButton, LoadError, Loading, Page, PageHeader, Section, StatusBadge, Table, Td, Th, Code, ReloadButton } from '../components/ui'
import type { Tone } from '../components/ui'

const STORAGE_OPTIONS = [
  {
    id: 'memory',
    name: 'In-memory',
    fit: 'Tests and aiplex dev',
    managed: 'None; data resets on restart',
    env: 'AIPLEX_STORAGE_BACKEND=memory',
  },
  {
    id: 'sqlite',
    name: 'SQLite (WAL)',
    fit: 'Single node, laptops, CI',
    managed: 'No external database; one file',
    env: 'AIPLEX_STORAGE_BACKEND=sqlite\nAIPLEX_SQLITE_PATH=/var/lib/aiplex/aiplex.db',
  },
  {
    id: 'postgres',
    name: 'PostgreSQL 16+',
    fit: 'Several replicas, multi-tenant',
    managed: 'Cloud SQL, AlloyDB, AWS RDS and Aurora, Azure Flexible Server, Neon: not yet validated against live instances',
    env: 'AIPLEX_STORAGE_BACKEND=postgres\nAIPLEX_DATABASE_URL=<DSN read from a secret>',
  },
  {
    id: 'firestore',
    name: 'Google Cloud Firestore',
    fit: 'Serverless or GKE on Google Cloud',
    managed: 'Firestore in native mode; durable hash-chained audit log',
    env: 'AIPLEX_STORAGE_BACKEND=firestore\nGCP_PROJECT=my-project',
  },
]

const COMMANDS = [
  ['Export tenant snapshot', 'aiplex export --out ./tenant-snapshot.json'],
  ['Persistent local stack', 'aiplex dev --persist --quota-tariff'],
  ['Offline Jamf bundle', 'aiplex mdm export --target jamf --os macos --out-dir ./mdm'],
  ['Offline EnvoyLite with IAP', 'aiplex envoylite render --mode docker-compose --iap --iap-audience /projects/...'],
]

/**
 * What a probe really says. The API reports `healthy: false` only for storage, modules and audit failures; IAP and
 * OpenTelemetry are always healthy and say in their detail whether they are on, so a switched-off subsystem must not read as ready.
 */
function readiness(p: SubsystemProbe): { word: string; tone: Tone } {
  if (p.status === 'not_checked') {
    const detail = p.detail ?? ''
    if (p.name === 'iap' && detail.startsWith('disabled')) return { word: 'off', tone: 'unknown' }
    if (p.name === 'otel' && detail.startsWith('otlp receiver only')) return { word: 'receiver only', tone: 'unknown' }
    return { word: 'not checked', tone: 'unknown' }
  }
  if (!p.healthy || p.status === 'unhealthy') return { word: 'degraded', tone: 'denied' }
  if (p.name === 'iap' && p.detail === 'disabled') return { word: 'off', tone: 'unknown' }
  if (p.name === 'audit' && p.detail === 'memory') return { word: 'in memory', tone: 'warning' }
  if (p.name === 'otel' && p.detail === 'otlp receiver only') return { word: 'receiver only', tone: 'unknown' }
  return { word: 'ready', tone: 'ok' }
}
const SUBSYSTEM: Record<string, string> = { storage: 'Storage', modules: 'Modules', otel: 'OpenTelemetry', iap: 'Google Cloud IAP', audit: 'Audit log' }

export default function Platform() {
  const query = useQuery({ queryKey: ['platform-posture'], queryFn: getPlatformPosture, retry: false })
  const data = query.data
  const activeBackend = data?.posture.storage_backend ?? 'unknown'
  const probes = data?.probes ?? []
  const access = useAccess()
  const setupOpen = access.isAdmin && access.isDeploymentScoped !== false

  return (
    <Page>
      <PageHeader
        title="Platform"
        description="Subsystem readiness, the active storage backend and the CLI commands that export this deployment's configuration."
        actions={<>
          {setupOpen && <LinkButton to="/setup">Setup checks</LinkButton>}
          <ReloadButton onClick={() => void query.refetch()} fetching={query.isFetching} />
        </>}
      />

      {query.isError && (isForbidden(query.error)
        ? <ErrorNotice error={query.error} need="operator" what="platform posture" />
        : <LoadError what="platform posture" error={query.error} onRetry={() => void query.refetch()} />)}
      {query.isPending && <Loading label="Loading platform posture" />}

      {!query.isPending && !query.isError && (
        <Section title="Subsystem readiness">
          {probes.length === 0 ? <EmptyState>The API reported no subsystem probes.</EmptyState> : (
            <Table caption="Subsystem readiness">
              <thead><tr><Th>Subsystem</Th><Th>State</Th><Th>Detail</Th></tr></thead>
              <tbody>
                {probes.map((p) => {
                  const r = readiness(p)
                  return (
                    <tr key={p.name}>
                      <Td>{SUBSYSTEM[p.name] ?? p.name}</Td>
                      <Td><StatusBadge status={r.word} tone={r.tone} /></Td>
                      <Td mono wrap muted>{p.detail || 'unknown'}</Td>
                    </tr>
                  )
                })}
              </tbody>
            </Table>
          )}
        </Section>
      )}

      <Section title="Storage backends" description={<>Active backend: <Code>{activeBackend}</Code>. Set the backend with environment variables at start.</>}>
        <Table caption="Storage backends">
          <thead><tr><Th>Backend</Th><Th>Best for</Th><Th>Compatible services</Th><Th>Configuration</Th></tr></thead>
          <tbody>
            {STORAGE_OPTIONS.map((opt) => (
              <tr key={opt.id}>
                <Td className="whitespace-nowrap">
                  {opt.name}
                  {activeBackend === opt.id && <> <StatusBadge status="active" /></>}
                </Td>
                <Td muted>{opt.fit}</Td>
                <Td muted>{opt.managed}</Td>
                <Td className="min-w-72">
                  <CodeBlock copyText={opt.env} copyLabel={`${opt.name} env`}>{opt.env}</CodeBlock>
                </Td>
              </tr>
            ))}
          </tbody>
        </Table>
      </Section>

      <Section
        title="Export and CLI commands"
        description="Export the tenant configuration for review in Git, render offline MDM bundles, or run a persistent local stack."
        actions={<>
          <LinkButton to="/integrations" variant="link">Open integrations</LinkButton>
          <LinkButton to="/audit" variant="link">Open audit log</LinkButton>
        </>}
      >
        <div className="space-y-4">
          {COMMANDS.map(([label, cmd]) => (
            <div key={label} className="space-y-1">
              <p className="text-xs text-muted">{label}</p>
              <CodeBlock copyText={cmd} copyLabel={label}>{cmd}</CodeBlock>
            </div>
          ))}
        </div>
      </Section>
    </Page>
  )
}
