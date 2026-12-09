import { useRef, useState } from 'react'
import { Route, Routes, useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  accessPointView, qosScopeLabel, deleteAccessPoint, errorStatus, fieldIssue, type FieldIssue, getAccessPoint, isCanonicalPrincipalId, isRevisionConflict, legacyAgentSelectors, listAccessPoints, putAccessPoint,
  type AccessPointRecord, type AccessPointSpec,
} from '../api/accessPoints'
import { describeApiError, isRevisionRequired } from '../api/errors'
import { RevisionConflictNotice } from '../components/RevisionConflictNotice'
import { connectErrorMessage, getConnect, listAllOverviewAccessPoints } from '../api/overview'
import { CoverageCell } from '../components/AccessPointStrip'
import ConnectWizard from '../components/ConnectWizard'
import AccessPointForm from '../components/AccessPointForm'
import AccessPointUsagePanel from '../components/AccessPointUsagePanel'
import EndpointList from '../components/EndpointList'
import QuotaPlanPanel from '../components/QuotaPlanPanel'
import AccessPointRoutingPanel from '../components/AccessPointRoutingPanel'
import { useAccess, ADMIN_REASON } from '../hooks/useAccess'
import { ForbiddenNotice } from '../components/Forbidden'
import { YourAccessPoints, endpointLabel } from '../components/YourAccess'
import SubjectTable, { type SubjectRow } from '../components/SubjectTable'
import { Button, Code, ConfirmAction, DescriptionList, EmptyState, Loading, LoadError as GenericLoadError, LinkButton, Notice, Page, PageHeader, Section, Table, TextLink, Td, Th } from '../components/ui'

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

function OperatorList() {
  const access = useAccess()
  const list = useQuery({ queryKey: ['access-points'], queryFn: listAccessPoints })
  // The same one-call coverage list the Overview uses.
  const coverage = useQuery({ queryKey: ['overview-access-point-list'], queryFn: listAllOverviewAccessPoints, retry: false })
  const coverageById = new Map((coverage.data ?? []).map(row => [row.id, row.quota_coverage]))
  const create = access.isAdmin
    ? <LinkButton to="/access-points/new" variant="primary">Create access point</LinkButton>
    : <Button variant="primary" disabledReason={ADMIN_REASON}>Create access point</Button>
  return (
    <Page>
      <PageHeader
        title="Access points"
        description="One stable URL per team, tool or client that enforces who can reach which models, tools and skills."
        actions={create}
      />
      {list.isLoading && <Loading label="Loading access points" />}
      {list.isError && <LoadError error={list.error} what="access points" onRetry={() => void list.refetch()} />}
      {list.data && list.data.length === 0 && (
        <EmptyState>No access points yet. Create one to give IDEs, agents and users a single URL for models and tools.</EmptyState>
      )}
      {!!list.data?.length && (
        <Table caption="Access points">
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
            </tr>
          </thead>
          <tbody>
            {list.data.map(r => (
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
              </tr>
            ))}
          </tbody>
        </Table>
      )}
    </Page>
  )
}

// ---- create / edit ---------------------------------------------------------

function AccessPointEditor() {
  const access = useAccess()
  if (!access.isAdmin) return <ForbiddenNotice need="admin" what="Creating and editing access points" />
  return <AccessPointEditorForm />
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

  // The form is keyed by formKey and the record never refetches by itself, so a
  // background refresh cannot replace what the user is typing.
  const record = useQuery({ queryKey: ['access-point', id], queryFn: () => getAccessPoint(id!), enabled: editing, staleTime: Infinity, refetchOnWindowFocus: false })
  const hasRevision = Number.isSafeInteger(record.data?.revision) && (record.data?.revision ?? 0) > 0
  const revisionError = editing && record.data && !hasRevision ? 'The saved revision is missing or cannot be represented safely. Reload before editing, or use the CLI or API with the exact current revision.' : null

  const save = useMutation({
    mutationFn: (spec: AccessPointSpec) => {
      if (editing && !hasRevision) throw new Error(revisionError ?? 'Reload the current revision before editing.')
      return putAccessPoint(spec, editing ? record.data!.revision : 0)
    },
    onSuccess: (saved) => {
      queryClient.setQueryData(['access-point', saved.id], saved)
      void queryClient.invalidateQueries({ queryKey: ['access-points'] })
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
  return access.isOperator ? <OperatorDetail /> : <ReducedDetail />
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
  const [confirming, setConfirming] = useState(false)
  const [conflict, setConflict] = useState(false)
  const [conflictError, setConflictError] = useState<unknown>(null)
  const [connecting, setConnecting] = useState(false)
  const deleteRef = useRef<HTMLButtonElement>(null)
  const connect = useQuery({ queryKey: ['ap-connect', id, 'generic'], queryFn: () => getConnect(id, 'generic'), retry: false })

  const remove = useMutation({
    mutationFn: (r: AccessPointRecord) => deleteAccessPoint(r.id, r.revision),
    onSuccess: () => {
      queryClient.removeQueries({ queryKey: ['access-point', id] })
      void queryClient.invalidateQueries({ queryKey: ['access-points'] })
      navigate('/access-points')
    },
    onError: (e) => {
      if (isRevisionConflict(e) || isRevisionRequired(e)) {
        setConflict(true)
        setConflictError(e)
      }
    },
  })

  if (record.isLoading) return <Loading label="Loading access point" />
  if (record.isError) return <Page><PageHeader title="Access point" back={{ to: '/access-points', label: 'All access points', breadcrumbs: true }} /><LoadError error={record.error} what="this access point" onRetry={() => void record.refetch()} /></Page>
  const r = record.data!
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
          <Button ref={deleteRef} variant="danger" onClick={() => setConfirming(true)} aria-expanded={confirming} disabledReason={access.reason('admin')}>Delete</Button>
        </>}
      />

      {connecting && <ConnectWizard accessPointId={id} onClose={() => setConnecting(false)} />}
      {confirming && (
        <ConfirmAction
          message={<>Delete access point <strong>{spec.id}</strong>? Clients using <Code>/ap/{spec.id}</Code> will stop working. This cannot be undone.</>}
          pending={remove.isPending} pendingLabel="Deleting…"
          onConfirm={() => remove.mutate(r)}
          onCancel={() => { setConfirming(false); setConflict(false); setConflictError(null); remove.reset(); setTimeout(() => deleteRef.current?.focus(), 0) }} />
      )}
      {conflict && (
        <RevisionConflictNotice
          error={conflictError}
          onReload={() => { setConflict(false); setConflictError(null); setConfirming(false); remove.reset(); void record.refetch() }}
          resource={`access point ${spec.id}`}
        />
      )}
      {remove.isError && !conflict && (
        <Notice tone="denied" role="alert">Could not delete: {describeApiError(remove.error).summary}</Notice>
      )}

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
                    <Td mono>{m.surface_ref}</Td>
                    <Td mono>{m.native_model}</Td>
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

      {/* Keyed by access point: switching to another one remounts the panel, so no success message or open confirmation carries over. */}
      <AccessPointRoutingPanel key={spec.id} accessPointId={spec.id} isAdmin={access.isAdmin} />
      <EndpointList spec={spec} connect={connect.data} connectLoading={connect.isLoading} connectError={connect.isError ? connectErrorMessage(connect.error) : undefined} />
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
