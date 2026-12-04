import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { RequestExplanation as Explanation } from '@aiplex/sdk/wire'
import { authenticatedRequest, pathSegment } from '../api/client'
import { ErrorPanel } from './UsageError'
import { Button, Field, Loading, Notice, Section, Table, Td, Th, inputClass } from './ui'

/** Explains a request by ID. requestId, when given, is looked up at once and stays editable. */
export function RequestExplanation({ requestId = '' }: { requestId?: string } = {}) {
  const [draft, setDraft] = useState(requestId)
  const [id, setId] = useState(requestId)
  const result = useQuery({
    queryKey: ['usage', 'request-explanation', id],
    enabled: !!id,
    queryFn: ({signal}) => authenticatedRequest<Explanation>(`/api/v1/usage/requests/${pathSegment(id)}/explanation`, {signal}),
  })
  return <Section title="Explain a request" description="Trace a request and its visible child exchanges using the request ID from the response.">
    <form className="flex flex-wrap items-end gap-3" onSubmit={e => { e.preventDefault(); setId(draft.trim()) }}>
      <Field label="Request ID">{control => <input {...control} className={inputClass} value={draft} required maxLength={128} pattern="[A-Za-z0-9._:\-]+" onChange={e => setDraft(e.target.value)} />}</Field>
      <Button type="submit">Explain request</Button>
    </form>
    {id && result.isPending && <Loading label="Looking up exchanges" />}
    {result.isError && <ErrorPanel error={result.error} what="request explanation" onRetry={() => void result.refetch()} />}
    {result.data && <>
      {result.data.truncated && <Notice tone="warning">Partial results. Look up a child request ID to continue.</Notice>}
      {result.data.exchanges?.length ? <Table caption={`Visible exchanges for ${result.data.request_id}`}>
        <thead><tr>{['Request', 'Parent', 'Operation', 'Dispatch', 'Usage', 'Delivery', 'Quota', 'Attempt'].map(h => <Th key={h}>{h}</Th>)}</tr></thead>
        <tbody>{result.data.exchanges.map(e => <tr key={e.record_id}><Td mono>{e.request_id}</Td><Td>{e.parent_request_id ?? '—'}</Td><Td>{e.operation}</Td><Td>{e.dispatch}{e.provider_status ? ` (HTTP ${e.provider_status})` : ''}</Td><Td>{e.usage_bound}</Td><Td>{e.delivery}</Td><Td>{e.quota_state}</Td><Td mono>{e.attempt_id ?? '—'}</Td></tr>)}</tbody>
      </Table> : <p>No visible managed exchange was found. Execution and delivery are unknown.</p>}
    </>}
  </Section>
}
