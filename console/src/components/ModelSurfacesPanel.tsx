import { Fragment, type ReactNode, useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import * as api from '../api/modelSurfaces'
import { REVISION_CONFLICT_MESSAGE, describeApiError, isRevisionConflict, isRevisionRequired } from '../api/errors'
import ModelSurfaceEditor from './ModelSurfaceEditor'
import SurfaceCapacityPanel from './SurfaceCapacityPanel'
import { Button, Code, ConfirmAction, EmptyState, Loading, LoadError, Notice, Section, Table, Td, Th } from './ui'

// The column header says these are references; the cell names the kind (secret or identity) and the reference.
const refCell = (kind: string, ref: string): ReactNode => <span className="whitespace-nowrap"><span className="text-muted">{kind}</span> <Code nowrap>{ref}</Code></span>
const authCell = (s: api.SurfaceSpec, provider?: string): ReactNode => s.identity_ref ? refCell('identity', s.identity_ref) : s.auth?.secret_ref ? refCell('secret', s.auth.secret_ref) : s.auth ? `credential: ${s.auth.type}` : provider ? api.UNKNOWN : 'server identity (Google Cloud)'

/** Model surfaces: list, add/edit with the provider-driven editor, capacity, delete. */
export default function ModelSurfacesPanel() {
  const client = useQueryClient()
  const query = useQuery({ queryKey: ['model-surfaces'], queryFn: api.listSurfaces })
  const [editing, setEditing] = useState<{ record?: api.SurfaceRecord } | null>(null)
  const [capacityOf, setCapacityOf] = useState<string | null>(null)
  const [confirmDelete, setConfirmDelete] = useState<api.SurfaceRecord | null>(null)
  const [message, setMessage] = useState('')
  const [busy, setBusy] = useState(false)
  // The confirm takes focus when it opens (ConfirmAction); focus returns to the row's Delete button when it closes.
  const deleteButtons = useRef<Record<string, HTMLButtonElement | null>>({})
  const confirmed = useRef<string | null>(null)
  useEffect(() => {
    if (confirmDelete) confirmed.current = confirmDelete.id
    else if (confirmed.current) { deleteButtons.current[confirmed.current]?.focus(); confirmed.current = null }
  }, [confirmDelete])

  async function remove(record: api.SurfaceRecord) {
    setBusy(true); setMessage('')
    try {
      await api.deleteSurface(record.id, record.revision)
      setConfirmDelete(null)
      await client.invalidateQueries({ queryKey: ['model-surfaces'] })
    } catch (err) {
      if (isRevisionConflict(err) || isRevisionRequired(err)) {
        setMessage(`${REVISION_CONFLICT_MESSAGE} for ${record.id}. The list has been refreshed.`)
        setConfirmDelete(null)
        await client.invalidateQueries({ queryKey: ['model-surfaces'] })
      } else {
        setMessage(describeApiError(err).summary)
      }
    } finally { setBusy(false) }
  }

  return <Section
    title="Model surfaces"
    description="A surface fixes which operations and models callers may use on one provider endpoint. Credentials are references, never values."
    actions={<Button variant="primary" onClick={() => setEditing({})}>Add surface</Button>}
  >
    {message && <Notice tone="denied" role="alert">{message}</Notice>}

    {query.isPending ? <Loading label="Loading model surfaces" />
      : query.isError ? <LoadError what="model surfaces" error={query.error} onRetry={() => void query.refetch()} />
      : query.data.length === 0 ? <EmptyState>No model surfaces are configured. Add one to let callers reach a provider.</EmptyState>
      : <Table caption="Model surfaces">
        <thead><tr>{['ID', 'Provider', 'Protocol', 'Operations', 'Models', 'Credential (reference)', 'Capacity policy'].map(h => <Th key={h}>{h}</Th>)}<Th><span className="sr-only">Actions</span></Th></tr></thead>
        <tbody>{query.data.map(r => {
          const provider = r.spec.surface.provider?.id
          return <Fragment key={r.id}>
            <tr>
              <Th rowHeader className="whitespace-nowrap">{r.id}</Th>
              <Td>{provider ? (api.PROVIDER_LABELS[provider as api.ProviderId] ?? provider) : 'Google Cloud'}</Td><Td mono>{r.spec.surface.protocol}</Td>
              <Td numeric>{r.spec.surface.operations ? r.spec.surface.operations.length : api.UNKNOWN}</Td><Td mono>{(r.spec.surface.models ?? []).length ? (r.spec.surface.models ?? []).map(m => <span key={m} className="block">{m}</span>) : '—'}</Td>
              <Td>{authCell(r.spec, provider)}</Td><Td>{r.spec.capacity_policy ? 'on' : 'off'}</Td>
              <Td className="whitespace-nowrap"><span className="inline-flex items-center gap-1.5">
                {provider ? <Button size="sm" aria-label={`Edit surface ${r.id}`} onClick={() => { setEditing({ record: r }); setMessage('') }}>Edit</Button> : <span className="text-xs text-muted">Edit with the CLI or API</span>}
                {provider && <Button size="sm" aria-label={`Capacity of surface ${r.id}`} onClick={() => setCapacityOf(capacityOf === r.id ? null : r.id)}>Capacity</Button>}
                <Button ref={el => { deleteButtons.current[r.id] = el }} size="sm" variant="danger" aria-label={`Delete surface ${r.id}`} onClick={() => { setConfirmDelete(r); setMessage('') }}>Delete</Button>
              </span></Td>
            </tr>
            {confirmDelete?.id === r.id && <ConfirmAction
              colSpan={8}
              message={<>Delete model surface <strong>{r.id}</strong>? Callers can no longer use it to reach its provider. This cannot be undone.</>}
              pending={busy}
              pendingLabel="Deleting…"
              onConfirm={() => void remove(r)}
              onCancel={() => setConfirmDelete(null)}
            />}
          </Fragment>
        })}</tbody>
      </Table>}

    {capacityOf && <SurfaceCapacityPanel key={capacityOf} surfaceId={capacityOf} />}
    {editing && <ModelSurfaceEditor key={editing.record ? `${editing.record.id}@${editing.record.revision}` : 'new'} record={editing.record} onClose={() => setEditing(null)} />}
  </Section>
}
