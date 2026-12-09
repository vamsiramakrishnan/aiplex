import { useState, type FormEvent } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  deleteClientDestination,
  getClientDestination,
  listClientDestinations,
  putClientDestination,
  type ClientDestination,
  type ClientDestinationRecord,
} from '../api/clients'
import { describeApiError, isRevisionConflict, isRevisionRequired } from '../api/errors'
import { OPERATOR_REASON, useAccess } from '../hooks/useAccess'
import { RevisionConflictNotice } from './RevisionConflictNotice'
import type { Tone } from './StatusBadge'
import {
  Button,
  Code,
  ConfirmAction,
  EmptyState,
  Field,
  LoadError,
  Loading,
  Notice,
  Panel,
  ReloadButton,
  Section,
  StatusBadge,
  Table,
  Td,
  Th,
  inputClass,
  selectClass,
} from './ui'

function splitCsv(raw: string): string[] {
  return raw
    .split(/[,\n]/)
    .map((s) => s.trim())
    .filter(Boolean)
}

function availabilityTone(status: string): Tone {
  if (status === 'configured') return 'ok'
  if (status === 'unverified') return 'warning'
  if (status === 'unavailable') return 'denied'
  return 'unknown'
}

export default function ClientDestinationsPanel() {
  const access = useAccess()
  const queryClient = useQueryClient()
  const destinations = useQuery({
    queryKey: ['clientplex-destinations'],
    queryFn: listClientDestinations,
    enabled: access.isOperator,
  })

  const [editing, setEditing] = useState<ClientDestinationRecord | null>(null)
  const [id, setId] = useState('')
  const [provider, setProvider] = useState('google-cloud')
  const [endpoint, setEndpoint] = useState('')
  const [protocols, setProtocols] = useState('openai-responses')
  const [projectId, setProjectId] = useState('')
  const [location, setLocation] = useState('')
  const [availability, setAvailability] = useState('configured')
  const [modelIds, setModelIds] = useState('')

  const [saving, setSaving] = useState(false)
  const [reloading, setReloading] = useState(false)
  const [conflictError, setConflictError] = useState<unknown>(null)
  const [confirmDelete, setConfirmDelete] = useState<ClientDestinationRecord | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [notice, setNotice] = useState<string | null>(null)

  function startNew() {
    setEditing(null)
    setId('')
    setProvider('google-cloud')
    setEndpoint('')
    setProtocols('openai-responses')
    setProjectId('')
    setLocation('')
    setAvailability('configured')
    setModelIds('')
    setConflictError(null)
    setError(null)
    setNotice(null)
  }

  function startEdit(rec: ClientDestinationRecord) {
    setEditing(rec)
    setId(rec.spec.id)
    setProvider(rec.spec.provider ?? '')
    setEndpoint(rec.spec.endpoint ?? '')
    setProtocols((rec.spec.protocols ?? []).join(', '))
    setProjectId(rec.spec.project_id ?? '')
    setLocation(rec.spec.location ?? '')
    setAvailability(rec.spec.availability ?? 'configured')
    setModelIds((rec.spec.model_ids ?? []).join(', '))
    setConflictError(null)
    setError(null)
    setNotice(null)
  }

  async function refresh() {
    await queryClient.invalidateQueries({ queryKey: ['clientplex-destinations'] })
  }

  async function reloadLatest() {
    const targetId = editing?.id ?? id.trim()
    if (!targetId) return
    setReloading(true)
    setError(null)
    try {
      const latest = await getClientDestination(targetId)
      startEdit(latest)
      await refresh()
    } catch (err) {
      setError(describeApiError(err).summary)
    } finally {
      setReloading(false)
    }
  }

  async function handleSave(e: FormEvent) {
    e.preventDefault()
    setError(null)
    setNotice(null)
    const cleanId = id.trim()
    const cleanProvider = provider.trim()
    const cleanEndpoint = endpoint.trim()
    const cleanProtocols = splitCsv(protocols)
    if (!cleanId) {
      setError('Destination ID is required.')
      return
    }
    if (!cleanProvider) {
      setError('Provider is required.')
      return
    }
    if (!cleanEndpoint) {
      setError('Endpoint is required.')
      return
    }
    if (cleanProtocols.length === 0) {
      setError('At least one protocol is required.')
      return
    }

    const spec: ClientDestination = {
      ...(editing?.spec ?? {}),
      id: cleanId,
      provider: cleanProvider,
      endpoint: cleanEndpoint,
      protocols: cleanProtocols,
      availability: availability.trim() || 'configured',
    }
    if (projectId.trim()) spec.project_id = projectId.trim()
    else delete spec.project_id
    if (location.trim()) spec.location = location.trim()
    else delete spec.location
    const cleanModels = splitCsv(modelIds)
    if (cleanModels.length > 0) spec.model_ids = cleanModels
    else delete spec.model_ids

    setSaving(true)
    try {
      const saved = await putClientDestination(spec, editing?.revision ?? 0)
      startEdit(saved)
      setNotice(`Saved destination ${saved.id}.`)
      await refresh()
    } catch (err) {
      if (isRevisionConflict(err) || isRevisionRequired(err)) {
        setConflictError(err)
      } else {
        setError(describeApiError(err).summary)
      }
    } finally {
      setSaving(false)
    }
  }

  async function handleDelete(rec: ClientDestinationRecord) {
    setError(null)
    setNotice(null)
    setSaving(true)
    try {
      await deleteClientDestination(rec.id, rec.revision)
      setConfirmDelete(null)
      if (editing?.id === rec.id) startNew()
      setNotice(`Deleted destination ${rec.id}.`)
      await refresh()
    } catch (err) {
      if (isRevisionConflict(err) || isRevisionRequired(err)) {
        setConflictError(err)
        setConfirmDelete(null)
      } else {
        setError(describeApiError(err).summary)
      }
    } finally {
      setSaving(false)
    }
  }

  if (!access.isOperator) {
    return (
      <Section title="Destinations" description="Endpoint destinations referenced by client registrations via destination_ref.">
        <Notice tone="denied" role="alert">{OPERATOR_REASON}</Notice>
      </Section>
    )
  }

  return (
    <div className="space-y-6">
      <Section
        title="Destinations"
        description="Endpoint destinations referenced by client registrations via destination_ref."
        actions={<ReloadButton onClick={() => void destinations.refetch()} fetching={destinations.isFetching} />}
      >
        {destinations.isLoading && <Loading label="Loading destinations" />}
        {destinations.error && <LoadError what="destinations" error={destinations.error} onRetry={() => void destinations.refetch()} />}

        {confirmDelete && (
          <ConfirmAction
            message={`Delete destination ${confirmDelete.id}? Client registrations targeting it will fail validation until updated.`}
            confirmLabel="Confirm delete"
            pendingLabel="Deleting…"
            pending={saving}
            onCancel={() => setConfirmDelete(null)}
            onConfirm={() => void handleDelete(confirmDelete)}
          />
        )}

        {!destinations.isLoading && !destinations.error && (destinations.data?.length ?? 0) === 0 && (
          <EmptyState>No client destinations registered yet. Create one below for client registrations to target.</EmptyState>
        )}

        {!destinations.isLoading && !destinations.error && (destinations.data?.length ?? 0) > 0 && (
          <Table caption="Client destinations">
            <thead>
              <tr>
                <Th>ID</Th>
                <Th>Provider</Th>
                <Th>Endpoint</Th>
                <Th>Protocols</Th>
                <Th>Project and location</Th>
                <Th>Availability</Th>
                <Th>Models</Th>
                <Th><span className="sr-only">Actions</span></Th>
              </tr>
            </thead>
            <tbody>
              {destinations.data?.map((rec) => {
                const loc = [rec.spec.project_id, rec.spec.location].filter(Boolean).join(' · ')
                return (
                  <tr key={rec.id}>
                    <Td><Code nowrap>{rec.id}</Code></Td>
                    <Td>{rec.spec.provider}</Td>
                    <Td><Code>{rec.spec.endpoint}</Code></Td>
                    <Td muted>{(rec.spec.protocols ?? []).join(', ') || 'None'}</Td>
                    <Td muted>{loc || 'Not set'}</Td>
                    <Td><StatusBadge tone={availabilityTone(rec.spec.availability)} status={rec.spec.availability} /></Td>
                    <Td muted>{rec.spec.model_ids?.length ? rec.spec.model_ids.join(', ') : 'All'}</Td>
                    <Td className="whitespace-nowrap">
                      <div className="flex gap-2">
                        <Button size="sm" onClick={() => startEdit(rec)} aria-label={`Edit destination ${rec.id}`}>Edit</Button>
                        <Button size="sm" variant="danger" onClick={() => setConfirmDelete(rec)} aria-label={`Delete destination ${rec.id}`}>Delete</Button>
                      </div>
                    </Td>
                  </tr>
                )
              })}
            </tbody>
          </Table>
        )}
      </Section>

      <Panel className="space-y-4">
        <Section
          level={3}
          title={editing ? `Edit destination ${editing.id}, revision ${editing.revision}` : 'New destination'}
          actions={editing ? <Button size="sm" onClick={startNew}>Start over</Button> : undefined}
        >
          {conflictError != null && (
            <RevisionConflictNotice error={conflictError} loading={reloading} onReload={() => void reloadLatest()} />
          )}
          {error && <Notice tone="denied" role="alert">{error}</Notice>}
          {notice && <Notice tone="ok" role="status">{notice}</Notice>}

          <form onSubmit={handleSave} className="space-y-4" aria-label="Client destination form">
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <Field label="Destination ID">
                {(c) => (
                  <input
                    {...c}
                    className={inputClass}
                    value={id}
                    onChange={(e) => setId(e.target.value)}
                    disabled={!!editing}
                    placeholder="gcp-gateway"
                    autoComplete="off"
                    spellCheck={false}
                  />
                )}
              </Field>
              <Field label="Provider">
                {(c) => (
                  <input
                    {...c}
                    className={inputClass}
                    value={provider}
                    onChange={(e) => setProvider(e.target.value)}
                    placeholder="google-cloud"
                    autoComplete="off"
                    spellCheck={false}
                  />
                )}
              </Field>
            </div>

            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <Field label="Endpoint URL">
                {(c) => (
                  <input
                    {...c}
                    className={inputClass}
                    value={endpoint}
                    onChange={(e) => setEndpoint(e.target.value)}
                    placeholder="https://aiplex.example.com/ap/ide-team/v1"
                    autoComplete="off"
                    spellCheck={false}
                  />
                )}
              </Field>
              <Field label="Availability">
                {(c) => (
                  <select {...c} className={selectClass} value={availability} onChange={(e) => setAvailability(e.target.value)}>
                    <option value="configured">configured</option>
                    <option value="unverified">unverified</option>
                    <option value="unavailable">unavailable</option>
                  </select>
                )}
              </Field>
            </div>

            <Field label="Protocols (comma separated)">
              {(c) => (
                <input
                  {...c}
                  className={inputClass}
                  value={protocols}
                  onChange={(e) => setProtocols(e.target.value)}
                  placeholder="openai-responses, anthropic-messages"
                  autoComplete="off"
                  spellCheck={false}
                />
              )}
            </Field>

            <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
              <Field label="Project ID (optional)">
                {(c) => (
                  <input
                    {...c}
                    className={inputClass}
                    value={projectId}
                    onChange={(e) => setProjectId(e.target.value)}
                    autoComplete="off"
                    spellCheck={false}
                  />
                )}
              </Field>
              <Field label="Location (optional)">
                {(c) => (
                  <input
                    {...c}
                    className={inputClass}
                    value={location}
                    onChange={(e) => setLocation(e.target.value)}
                    placeholder="global"
                    autoComplete="off"
                    spellCheck={false}
                  />
                )}
              </Field>
              <Field label="Model IDs (optional, comma separated)">
                {(c) => (
                  <input
                    {...c}
                    className={inputClass}
                    value={modelIds}
                    onChange={(e) => setModelIds(e.target.value)}
                    autoComplete="off"
                    spellCheck={false}
                  />
                )}
              </Field>
            </div>

            <Button type="submit" variant="primary" disabled={saving || conflictError != null}>
              {saving ? 'Saving…' : 'Save destination'}
            </Button>
          </form>
        </Section>
      </Panel>
    </div>
  )
}
