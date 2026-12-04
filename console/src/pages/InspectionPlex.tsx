import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { InspectionCoverage, InspectionPreview } from '@aiplex/sdk/wire'
import { authenticatedRequest } from '../api/client'
import { ErrorPanel } from '../components/UsageError'
import { Button, Field, Loading, Page, PageHeader, Section, Table, Td, Th, inputClass, selectClass } from '../components/ui'
import { metaOf } from '../moduleMeta'

export default function InspectionPlex() {
  const [kind, setKind] = useState('surface')
  const [id, setId] = useState('')
  const [ap, setAP] = useState('')
  const [query, setQuery] = useState('')
  const catalog = useQuery({queryKey: ['inspection', 'coverage'], queryFn: ({signal}) =>
    authenticatedRequest<InspectionCoverage>('/api/v1/inspection/coverage', {signal})})
  const preview = useQuery({queryKey: ['inspection', 'preview', query], enabled: !!query, queryFn: ({signal}) =>
    authenticatedRequest<InspectionPreview>(`/api/v1/inspection/preview?${query}`, {signal})})
  return <Page>
    <PageHeader title="InspectionPlex" description={metaOf('inspectionplex').description} />
    <Section title="Effective policy" description="Preview the hooks configured for a stored route.">
      <form className="flex flex-wrap items-end gap-3" onSubmit={e => {
        e.preventDefault()
        const params = new URLSearchParams({[kind]: id.trim()})
        if (kind !== 'surface' && ap.trim()) params.set('access_point', ap.trim())
        setQuery(params.toString())
      }}>
        <Field label="Route">{control => <select {...control} className={selectClass} value={kind} onChange={e => {setKind(e.target.value); setId(''); setAP(''); setQuery('')}}>
          <option value="surface">Direct model surface</option><option value="model">Access-point model</option><option value="connection">Tool connection</option>
        </select>}</Field>
        <Field label={kind === 'model' ? 'Exposed model' : kind === 'surface' ? 'Surface ID' : 'Connection ID'}>{control => <input {...control} required className={inputClass} value={id} onChange={e => setId(e.target.value)} />}</Field>
        {kind !== 'surface' && <Field label={kind === 'model' ? 'Access point ID' : 'Access point ID (optional)'}>{control => <input {...control} required={kind === 'model'} className={inputClass} value={ap} onChange={e => setAP(e.target.value)} />}</Field>}
        <Button type="submit">Preview policy</Button>
      </form>
      {query && preview.isPending && <Loading label="Resolving inspection policy" />}
      {preview.isError && <ErrorPanel error={preview.error} what="inspection policy" onRetry={() => void preview.refetch()} />}
      {preview.data && <div className="space-y-2">
        <p>Route {(preview.data.surfaces ?? [preview.data.connection]).join(', ')}{preview.data.access_point && ` via ${preview.data.access_point} (revision ${preview.data.access_point_revision})`}. Streaming {preview.data.streaming}. Non-text {preview.data.non_text}.</p>
        {preview.data.hooks?.length ? <Table caption="Configured hooks in execution order"><thead><tr>{['Hook', 'Revision', 'Scope', 'Type', 'Phases', 'Uninspectable', 'Fail open'].map(h => <Th key={h}>{h}</Th>)}</tr></thead>
          <tbody>{preview.data.hooks.map(h => <tr key={h.name}><Td>{h.name}</Td><Td>{h.policy_revision}</Td><Td>{h.scope.id ?? h.scope.kind}</Td><Td>{h.type}</Td><Td>{h.phases?.join(', ')}</Td><Td>{h.on_uninspectable}</Td><Td>{h.fail_open ? 'Yes' : 'No'}</Td></tr>)}</tbody></Table> : <p>No configured hook matches this route.</p>}
      </div>}
    </Section>
    <Section title="Wire coverage" description="Model Armor capabilities compiled into this API version. Use the route preview to check which hooks apply.">
      {catalog.isPending && <Loading label="Loading wire coverage" />}
      {catalog.isError && <ErrorPanel error={catalog.error} what="inspection coverage" onRetry={() => void catalog.refetch()} />}
      {catalog.data && <Table caption="Model Armor coverage by wire format"><thead><tr>{['Wire', 'Request', 'Response', 'Stream'].map(h => <Th key={h}>{h}</Th>)}</tr></thead>
        <tbody>{catalog.data.wires?.map(w => <tr key={w.wire}><Td>{w.wire}</Td><Td>{w.request}</Td><Td>{w.response}</Td><Td>{w.stream}</Td></tr>)}</tbody></Table>}
    </Section>
  </Page>
}
