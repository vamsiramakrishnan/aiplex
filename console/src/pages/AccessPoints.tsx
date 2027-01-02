import { useState } from 'react'
import { Route, Routes, useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import {
  accessPointView, qosScopeLabel, deleteAccessPoint, errorStatus, fieldIssue, type FieldIssue, getAccessPoint, isCanonicalPrincipalId, isRevisionConflict, legacyAgentSelectors, listAccessPoints, putAccessPoint,
  type AccessPointRecord, type AccessPointSpec,
} from '../api/accessPoints'
import { describeApiError, isRevisionRequired } from '../api/errors'
import { RevisionConflictNotice } from '../components/RevisionConflictNotice'
import { connectErrorMessage, getConnect, joinLink, listAllOverviewAccessPoints } from '../api/overview'
import { CoverageCell } from '../components/AccessPointStrip'
import ConnectWizard from '../components/ConnectWizard'
import AccessPointForm from '../components/AccessPointForm'
import AccessPointUsagePanel from '../components/AccessPointUsagePanel'
import EndpointList from '../components/EndpointList'
import QuotaPlanPanel from '../components/QuotaPlanPanel'
import ModelSimulation from '../components/ModelSimulation'
import AccessPointRoutingPanel from '../components/AccessPointRoutingPanel'
import { useAccess, ADMIN_REASON } from '../hooks/useAccess'
import { ForbiddenNotice } from '../components/Forbidden'
import { YourAccessPoints, endpointLabel } from '../components/YourAccess'
import SubjectTable, { type SubjectRow } from '../components/SubjectTable'
import { Button, Code, ConfirmAction, DescriptionList, EmptyState, Loading, LoadError as GenericLoadError, LinkButton, Notice, Page, PageHeader, ReloadButton, SearchField, Section, Table, TextLink, Td, Th } from '../components/ui'

/** A failed load: a refused or missing access point is said as such; anything else is the shared load error. */
function LoadError({ error, what, onRetry }: { error: unknown; what: string; onRetry?: () => void }) {
  const status = errorStatus(error)
  if (status === 403) return <Notice tone="denied" role="alert">You do not have access to {what}.</Notice>
  if (status === 404) return <Notice tone="denied" role="alert">{what[0].toUpperCase() + what.slice(1)} not found. It may have been deleted.{onRetry && <>{' '}<Button variant="link" onClick={onRetry}>Retry</Button></>}</Notice>
  return <GenericLoadError what={what} error={error} onRetry={onRetry} />
}

// ---- list ------------------------------------------------------------------

function AccessPointList() {
  const access = useAccess()
  if (!access.isOperator) return <ReducedList />
  return <OperatorList />
}

function ReducedList() {
  return (
    <Page>
      <PageHeader title="Access points" description="The access points that admit you, with their endpoint URLs." />
      <YourAccessPoints hideHeading />
    </Page>
  )
}

function matchesAccessPoint({ id, spec }: AccessPointRecord, term: string) {
  if (!term) return true
  const matches = (value?: string) => value?.toLowerCase().includes(term)
  return matches(id) || matches(spec.display_name)
    || spec.models?.some(m => matches(m.name) || matches(m.surface_ref) || matches(m.native_model)
      || m.backends?.some(b => matches(b.surface_ref) || matches(b.native_model)))
    || spec.tools?.some(t => matches(t.connection_ref) || t.expose?.some(matches))
    || spec.skills?.some(s => matches(s.instance_ref))
    || spec.agents?.some(a => matches(a.name) || matches(a.connection_ref))
}

function OperatorList() {
  const access = useAccess()
  const list = useQuery({ queryKey: ['access-points'], queryFn: listAccessPoints })
  const [search, setSearch] = useState('')
  const [connecting, setConnecting] = useState<string | null>(null)
  const term = search.trim().toLowerCase()
  const rows = list.data?.filter(row => matchesAccessPoint(row, term)) ?? []
  // The same one-call coverage list the Overview uses.
  const coverage = useQuery({ queryKey: ['overview-access-point-list'], queryFn: listAllOverviewAccessPoints, retry: false })
  const coverageById = new Map((coverage.isError ? [] : coverage.data ?? []).map(row => [row.id, row.quota_coverage]))
  const create = access.isAdmin
    ? <LinkButton to="/access-points/new" variant="primary">Create access point</LinkButton>
    : <Button variant="primary" disabledReason={ADMIN_REASON}>Create access point</Button>
  return (
    <Page>
      <PageHeader
        title="Access points"
        description="One stable URL per team, tool or client that enforces who can reach which models, tools and skills."
        actions={<>
          <ReloadButton fetching={list.isFetching || coverage.isFetching} onClick={() => { void list.refetch(); void coverage.refetch() }} />
          {create}
        </>}
      />
      {list.isLoading && <Loading label="Loading access points" />}
      {list.isError && <LoadError error={list.error} what="access points" onRetry={() => void list.refetch()} />}
      {!list.isError && list.data?.length === 0 && (
        <EmptyState>No access points yet. Create one to give IDEs, agents and users a single URL for models and tools.</EmptyState>
      )}
      {!!list.data?.length && !list.isError && (
        <div className="space-y-3">
          <div className="flex items-end gap-3">
            <SearchField label="Search access points" value={search} onChange={setSearch} className="min-w-0 flex-1"
              placeholder="Name, ID, model, tool or skill" />
            <span role="status" className="py-2 text-sm tabular-nums text-muted">{rows.length} of {list.data.length}</span>
          </div>
          {coverage.isError && <Notice tone="warning" role="note">Quota coverage is unknown. Reload to check it again.</Notice>}
          {rows.length === 0
            ? <EmptyState action={<Button onClick={() => setSearch('')}>Clear search</Button>}>No access point matches your search.</EmptyState>
            : <Table caption="Access points">
              <thead>
                <tr>
                  <Th>Access point</Th>
                  <Th>Callers</Th>
                  <Th align="right">Models</Th>
                  <Th align="right">Tools</Th>
                  <Th align="right">Skills</Th>
                  <Th>QoS class</Th>
                  <Th>Quota coverage</Th>
                  <Th align="right">Revision</Th>
                  <Th className="sticky right-0 border-l border-line lg:static lg:border-l-0"><span className="sr-only">Actions</span></Th>
                </tr>
              </thead>
              <tbody>
                {rows.map(r => (
                  <tr key={r.id}>
                    <Td>
                      <TextLink to={`/access-points/${encodeURIComponent(r.id)}`} className="font-medium">{r.spec.display_name || r.id}</TextLink>
                      {r.spec.display_name && <div><Code nowrap>{r.id}</Code></div>}
                    </Td>
                    <Td>{r.spec.caller_kinds.join(', ') || '—'}</Td>
                    <Td numeric>{r.spec.models?.length ?? 0}</Td>
                    <Td numeric>{r.spec.tools?.length ?? 0}</Td>
                    <Td numeric>{r.spec.skills?.length ?? 0}</Td>
                    <Td muted={!r.spec.qos}>
                      {r.spec.qos ? r.spec.qos.class : 'none'}
                      {r.spec.qos && <div className="text-xs text-muted">{qosScopeLabel(r.spec.qos.scope)}</div>}
                    </Td>
                    <Td>
                      {coverageById.get(r.id)
                        ? <CoverageCell coverage={coverageById.get(r.id)!} />
                        : <span className="text-muted">{coverage.isLoading ? 'checking…' : 'unknown'}</span>}
                    </Td>
                    <Td numeric>{r.revision}</Td>
                    <Td className="sticky right-0 border-l border-line bg-canvas lg:static lg:border-l-0"><Button variant="link" aria-label={`Connect a client to ${r.id}`} aria-haspopup="dialog" onClick={() => setConnecting(r.id)}>Connect</Button></Td>
                  </tr>
                ))}
              </tbody>
            </Table>}
        </div>
      )}
      {connecting && <ConnectWizard accessPointId={connecting} onClose={() => setConnecting(null)} />}
    </Page>
  )
}

// ---- create / edit ---------------------------------------------------------

function refreshAccessPointLists(client: QueryClient, id: string) {
  for (const key of ['access-points', 'access-point-views', 'overview-access-point-list']) {
    void client.invalidateQueries({ queryKey: [key] })
  }
  // Never offer a cached configuration or route from the previous revision.
  for (const key of ['ap-connect', 'ap-routing']) client.removeQueries({ queryKey: [key, id] })
}

function AccessPointEditor() {
  const { id } = useParams()
  const access = useAccess()
  if (!access.isAdmin) return <ForbiddenNotice need="admin" what="Creating and editing access points" />
  return <AccessPointEditorForm key={id} />
}

function AccessPointEditorForm() {
  const { id } = useParams()
  const editing = !!id
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [conflict, setConflict] = useState<string | null>(null)
  const [conflictError, setConflictError] = useState<unknown>(null)
  const [error, setError] = useState<FieldIssue | null>(null)
  const [formKey, setFormKey] = useState(0)

  // The breadcrumb refreshes ['access-point', id]. Keep the editable
  // snapshot and its If-Match revision together until an explicit reload.
  const record = useQuery({ queryKey: ['access-point-edit', id], queryFn: () => getAccessPoint(id!), enabled: editing, staleTime: Infinity, gcTime: 0, refetchOnWindowFocus: false })
  const hasRevision = Number.isSafeInteger(record.data?.revision) && (record.data?.revision ?? 0) > 0
  const revisionError = editing && record.data && !hasRevision ? 'The saved revision is missing or cannot be represented safely. Reload before editing, or use the CLI or API with the exact current revision.' : null

  const save = useMutation({
    mutationFn: (spec: AccessPointSpec) => {
      if (editing && !hasRevision) throw new Error(revisionError ?? 'Reload the current revision before editing.')
      return putAccessPoint(spec, editing ? record.data!.revision : 0)
    },
    onSuccess: (saved) => {
      queryClient.setQueryData(['access-point', saved.id], saved)
      refreshAccessPointLists(queryClient, saved.id)
      navigate(`/access-points/${encodeURIComponent(saved.id)}`)
    },
    onError: (e) => {
      if (isRevisionConflict(e) || isRevisionRequired(e)) {
        setError(null)
        setConflict(editing
          ? 'Nothing was saved; load latest'
          : 'An access point with this ID already exists. Choose a different ID, or open the existing one to edit it.')
        setConflictError(e)
      } else {
        setConflict(null)
        setConflictError(null)
        setError(fieldIssue(e) ?? describeApiError(e).summary)
      }
    },
  })

  const reload = async () => {
    try {
      const latest = await getAccessPoint(id!)
      queryClient.setQueryData(['access-point-edit', id], latest)
      queryClient.setQueryData(['access-point', id], latest)
      setConflict(null); setConflictError(null); setError(null); save.reset(); setFormKey(k => k + 1)
    } catch (e) {
      setConflictError(null)
      setConflict(errorStatus(e) === 404 ? 'This access point no longer exists; it was deleted by someone else.' : `Could not reload: ${describeApiError(e).summary}`)
    }
  }

  const title = editing ? `Edit ${id}` : 'Create access point'
  return (
    <Page>
      <PageHeader
        title={title}
        back={editing ? { to: `/access-points/${encodeURIComponent(id!)}`, label: 'Back to access point', breadcrumbs: true } : { to: '/access-points', label: 'All access points' }}
        description={editing ? 'Change who may call it and which models, tools and skills it exposes. The ID cannot change.' : 'Choose who may call it and which models, tools and skills it exposes.'}
      />
      {editing && record.isLoading && <Loading label="Loading access point" />}
      {editing && record.isError && <LoadError error={record.error} what="this access point" onRetry={() => void record.refetch()} />}
      {revisionError && <Notice tone="warning" role="alert" className="mb-4">{revisionError}</Notice>}
      {conflict && (
        editing && conflictError ? (
          <RevisionConflictNotice error={conflictError} onReload={() => void reload()} resource={`access point ${id}`} />
        ) : (
          <Notice tone="warning" role="alert">
            <p>{conflict}</p>
            {editing && <Button className="mt-2" onClick={() => void reload()}>Reload latest version</Button>}
          </Notice>
        )
      )}
      {(!editing || record.data) && (
        <AccessPointForm
          key={formKey}
          initial={editing ? record.data!.spec : undefined}
          saving={save.isPending}
          serverError={error ?? undefined}
          locked={editing && (!!conflict || !hasRevision)}
          onSubmit={(spec) => { setConflict(null); setError(null); save.mutate(spec) }}
          onCancel={() => navigate(editing ? `/access-points/${encodeURIComponent(id!)}` : '/access-points')}
        />
      )}
    </Page>
  )
}

// ---- detail ----------------------------------------------------------------

function subjectRows(spec: AccessPointSpec): SubjectRow[] {
  const s = spec.subjects
  return [
    ...(s.principals ?? []).map((id): SubjectRow => ({ kind: 'principal', id })),
    ...(s.groups ?? []).map((g): SubjectRow => ({ kind: 'group', id: g.id, detail: `source ${g.source}` })),
    ...(s.agents ?? []).map((id): SubjectRow => ({ kind: 'agent', id })),
    ...(s.client_registrations ?? []).map((id): SubjectRow => ({ kind: 'registration', id, detail: 'AND-ed with the identity constraint' })),
  ]
}

function AccessPointDetail() {
  const access = useAccess()
  const { id } = useParams()
  return access.isOperator ? <OperatorDetail key={id} /> : <ReducedDetail key={id} />
}

/** What a caller who is not an operator sees of one access point: server-built endpoints, how to connect, their own usage. */
function ReducedDetail() {
  const { id = '' } = useParams()
  const [connecting, setConnecting] = useState(false)
  const record = useQuery({ queryKey: ['access-point', id], queryFn: () => getAccessPoint(id) })
  if (record.isLoading) return <Loading label="Loading access point" />
  if (record.isError) return <Page><PageHeader title="Access point" back={{ to: '/access-points', label: 'All access points', breadcrumbs: true }} /><LoadError error={record.error} what="this access point" onRetry={() => void record.refetch()} /></Page>
  const view = accessPointView(record.data as never)
  return (
    <Page>
      <PageHeader
        title={view.display_name || view.id}
        back={{ to: '/access-points', label: 'All access points', breadcrumbs: true }}
        meta={view.display_name ? <Code>{view.id}</Code> : undefined}
        actions={<Button variant="primary" onClick={() => setConnecting(true)}>Connect a client</Button>}
      />
      <Section title="Endpoints" description={<>Send your AIPlex token on every request as <Code>Authorization: Bearer $AIPLEX_TOKEN</Code>. The access point decides what your token may reach.</>}>
        <ul className="space-y-1">
          {view.endpoints.map((e) => (
            <li key={`${e.kind}-${e.url}`} className="flex flex-wrap items-center gap-2 text-sm">
              <span className="min-w-40 text-xs text-muted">{endpointLabel(e)}</span>
              <Code copyText={e.url} copyLabel={`${endpointLabel(e)} URL of ${view.id}`}>{e.url}</Code>
            </li>
          ))}
        </ul>
        {view.endpoints.length === 0 && <p className="text-sm text-muted">This access point has no endpoints for you yet.</p>}
      </Section>
      {connecting && <ConnectWizard accessPointId={view.id} onClose={() => setConnecting(false)} />}
      <AccessPointUsagePanel accessPointId={view.id} />
    </Page>
  )
}

function OperatorDetail() {
  const access = useAccess()
  const { id = '' } = useParams()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const record = useQuery({ queryKey: ['access-point', id], queryFn: () => getAccessPoint(id) })
  const [deleting, setDeleting] = useState<AccessPointRecord | null>(null)
  const [connecting, setConnecting] = useState(false)
  const connect = useQuery({ queryKey: ['ap-connect', id, 'generic'], queryFn: () => getConnect(id, 'generic'), retry: false })
  const invite = joinLink(connect.data)

  const remove = useMutation({
    mutationFn: (r: AccessPointRecord) => deleteAccessPoint(r.id, r.revision),
    onSuccess: () => {
      queryClient.removeQueries({ queryKey: ['access-point', id] })
      refreshAccessPointLists(queryClient, id)
      navigate('/access-points')
    },
  })
  const conflict = remove.isError && (isRevisionConflict(remove.error) || isRevisionRequired(remove.error))

  if (record.isLoading) return <Loading label="Loading access point" />
  if (record.isError) return <Page><PageHeader title="Access point" back={{ to: '/access-points', label: 'All access points', breadcrumbs: true }} /><LoadError error={record.error} what="this access point" onRetry={() => void record.refetch()} /></Page>
  const r = record.data!
  const unsafeRevision = !Number.isSafeInteger(r.revision) || r.revision < 1
  const changed = deleting && deleting.revision !== r.revision
  const spec = r.spec
  const rows = subjectRows(spec)
  const limits = spec.qos?.limits
  const qosFacts = spec.qos ? [
    { term: 'Class', detail: spec.qos.class },
    { term: 'Limit scope', detail: qosScopeLabel(spec.qos.scope) },
    ...(spec.qos.weight ? [{ term: 'Weight', detail: spec.qos.weight }] : []),
    ...(limits?.requests_per_minute ? [{ term: 'Requests per minute', detail: limits.requests_per_minute }] : []),
    ...(limits?.tokens_per_minute ? [{ term: 'Tokens per minute', detail: limits.tokens_per_minute }] : []),
    ...(limits?.concurrency ? [{ term: 'Concurrency', detail: limits.concurrency }] : []),
    ...(spec.qos.budget_refs?.length ? [{ term: 'Budgets', detail: spec.qos.budget_refs.join(', ') }] : []),
  ] : []

  return (
    <Page>
      <PageHeader
        title={spec.display_name || spec.id}
        back={{ to: '/access-points', label: 'All access points', breadcrumbs: true }}
        description="Who may call this access point, what it exposes, and how its traffic is routed and used."
        meta={<>{spec.display_name && <Code>{spec.id}</Code>}<span className="text-xs text-muted">Revision {r.revision}</span></>}
        actions={<>
          <Button variant="primary" onClick={() => setConnecting(true)}>Connect a client</Button>
          {access.isAdmin
            ? <LinkButton to={`/access-points/${encodeURIComponent(id)}/edit`}>Edit</LinkButton>
            : <Button disabledReason={ADMIN_REASON}>Edit</Button>}
          <Button variant="danger" onClick={() => setDeleting(deleting ?? r)} aria-expanded={!!deleting}
            disabledReason={access.reason('admin') ?? (unsafeRevision ? 'Reload a valid revision before deleting this access point.' : undefined)}>Delete</Button>
        </>}
      />

      {connecting && <ConnectWizard accessPointId={id} onClose={() => setConnecting(false)} />}
      {deleting && (
        <ConfirmAction
          message={<>Delete access point <strong>{spec.id}</strong> at revision {deleting.revision}? Clients using <Code>/ap/{spec.id}</Code> will stop working. This cannot be undone.</>}
          pending={remove.isPending} pendingLabel="Deleting…"
          disabledReason={changed || conflict ? 'Review the latest revision before deleting.' : undefined}
          error={changed ? 'The access point changed. Cancel and review the latest revision.' : remove.isError && !conflict ? `Could not delete: ${describeApiError(remove.error).summary}` : undefined}
          onConfirm={() => remove.mutate(deleting)}
          onCancel={() => { if (!remove.isPending) { setDeleting(null); remove.reset() } }} />
      )}
      {conflict && (
        <RevisionConflictNotice
          error={remove.error}
          onReload={() => { setDeleting(null); remove.reset(); void record.refetch() }}
          resource={`access point ${spec.id}`}
        />
      )}

      {!!spec.models?.length && (access.isAdmin
        ? <ModelSimulation revision={r.revision} id={spec.id} models={spec.models} />
        : <Button disabledReason={ADMIN_REASON}>Simulate request</Button>)}

      <Section title="Who may call" description={<>Caller kinds: <strong>{spec.caller_kinds.join(', ') || 'none'}</strong>. Principals, groups and agents form one identity constraint; client registrations are a separate constraint that is AND-ed with it.</>}>
        {legacyAgentSelectors(spec).length > 0 && (
          <Notice tone="warning" role="note">
            Non-canonical agent selector{legacyAgentSelectors(spec).length === 1 ? '' : 's'} ({legacyAgentSelectors(spec).join(', ')}) never match at runtime. Replace with canonical <Code>principal-...</Code> IDs resolved from Agent identities.
          </Notice>
        )}
        <SubjectTable
          rows={rows.map(row => row.kind === 'agent' && !isCanonicalPrincipalId(row.id)
            ? { ...row, detail: `${row.detail ? `${String(row.detail)} · ` : ''}non-canonical selector — never matches at runtime` }
            : row)}
          caption="Subject constraints"
          empty="No subject constraints: every caller of an allowed kind is admitted."
        />
      </Section>

      {invite && (
        <Section title="Invite people" description="Send this link to the people who may call this access point. Each signs in with their own account and runs one command to connect Claude Code and Codex.">
          <Code copyText={invite} copyLabel="join link">{invite}</Code>
          <p className="text-sm text-muted">The link holds no secret and grants no access.</p>
        </Section>
      )}

      <Section title="Resources">
        {!!spec.models?.length && (
          <Section level={3} title="Models">
            <Table caption="Models">
              <thead><tr><Th>Model name</Th><Th>Surface</Th><Th>Native model</Th><Th>Bridge</Th><Th>Affinity</Th></tr></thead>
              <tbody>{spec.models.map(m => {
                const bridgeSummary = m.bridge || m.backends?.map(b => b.bridge).filter(Boolean).join(', ') || 'None'
                const affinitySummary = m.routing?.affinity?.mode
                  ? `${m.routing.affinity.mode}${typeof m.routing.affinity.max_prefix_bytes === 'number' ? ` (${m.routing.affinity.max_prefix_bytes} B)` : ''}`
                  : 'None'
                return (
                  <tr key={m.name}>
                    <Td mono>{m.name}</Td>
                    <Td mono>{m.backends?.length ? m.backends.map((b, i) => <div key={i}>{b.surface_ref}</div>) : m.surface_ref || 'unknown'}</Td>
                    <Td mono>{m.backends?.length ? m.backends.map((b, i) => <div key={i}>{b.native_model}</div>) : m.native_model || 'unknown'}</Td>
                    <Td mono={bridgeSummary !== 'None'} muted={bridgeSummary === 'None'}>{bridgeSummary}</Td>
                    <Td mono={affinitySummary !== 'None'} muted={affinitySummary === 'None'}>{affinitySummary}</Td>
                  </tr>
                )
              })}</tbody>
            </Table>
          </Section>
        )}
        {!!spec.tools?.length && (
          <Section level={3} title="Tools">
            <Table caption="Tool connections">
              <thead><tr><Th>Tool connection</Th><Th>Exposed tools</Th></tr></thead>
              <tbody>{spec.tools.map(t => <tr key={t.connection_ref}><Td mono>{t.connection_ref}</Td><Td mono={!!t.expose?.length} wrap={!!t.expose?.length} muted={!t.expose?.length}>{t.expose?.length ? t.expose.join(', ') : 'everything the connection permits'}</Td></tr>)}</tbody>
            </Table>
          </Section>
        )}
        {!!spec.skills?.length && (
          <Section level={3} title="Skills">
            <Table caption="Skills">
              <thead><tr><Th>Skill instance</Th></tr></thead>
              <tbody>{spec.skills.map(sk => <tr key={sk.instance_ref}><Td mono>{sk.instance_ref}</Td></tr>)}</tbody>
            </Table>
          </Section>
        )}
        {!spec.models?.length && !spec.tools?.length && !spec.skills?.length && <p className="text-sm text-muted">This access point exposes no models, tools or skills.</p>}
        <Section level={3} title="Quality of service">
          {qosFacts.length > 0
            ? <DescriptionList items={qosFacts} />
            : <p className="text-sm text-muted">No QoS block: requests are not subject to access-point limits.</p>}
        </Section>
      </Section>

      {/* The detail view remounts when the access point changes. */}
      <AccessPointRoutingPanel accessPointId={spec.id} isAdmin={access.isAdmin} />
      <EndpointList spec={spec} connect={connect.isError ? undefined : connect.data} connectLoading={connect.isLoading} connectError={connect.isError ? connectErrorMessage(connect.error) : undefined} />
      <QuotaPlanPanel spec={spec} />
      <AccessPointUsagePanel accessPointId={spec.id} />
    </Page>
  )
}

export default function AccessPoints() {
  return (
    <Routes>
      <Route index element={<AccessPointList />} />
      <Route path="new" element={<AccessPointEditor />} />
      <Route path=":id" element={<AccessPointDetail />} />
      <Route path=":id/edit" element={<AccessPointEditor />} />
    </Routes>
  )
}
