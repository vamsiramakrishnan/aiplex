import { useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { errorStatus, getAccessPointRouting, purgeAccessPointCache, type AccessPointRouting, type RoutedBackend, type RoutingOutcome } from '../api/accessPoints'
import { UNKNOWN } from '../api/usage'
import { Button, Loading, Notice, Section, Table, Td, Th, toneText } from './ui'

/** A value the API did not send is unknown: never 0, never blank, never "healthy" or "closed". */
const text = (v: unknown): string => (typeof v === 'string' && v !== '' ? v : UNKNOWN)
const num = (v: unknown): string => (typeof v === 'number' && Number.isFinite(v) ? String(v) : UNKNOWN)
const when = (v: string): string => {
  const d = new Date(v)
  return Number.isNaN(d.getTime()) ? UNKNOWN : d.toLocaleTimeString()
}
const messageOf = (e: unknown) => (e instanceof Error ? e.message : String(e))

/**
 * The breaker state, then when it opened and when it may retry, each only when the API sent it
 * (the API omits both for a breaker that has not opened). Nothing is printed for an absent time.
 */
const breakerText = (b: RoutedBackend) => text(b.breaker?.state)
  + (b.breaker?.opened_at ? `, opened at ${when(b.breaker.opened_at)}` : '')
  + (b.breaker?.half_open_at ? `, retry at ${when(b.breaker.half_open_at)}` : '')

/** Recent outcomes in order. The API omits upstream_status when there was none, so no suffix is shown then. */
function recentText(recent: RoutingOutcome[] | undefined): string {
  if (!Array.isArray(recent)) return UNKNOWN
  if (recent.length === 0) return 'none recorded'
  return recent.map(o => text(o.outcome) + (typeof o.upstream_status === 'number' && o.upstream_status !== 0 ? `(${o.upstream_status})` : '')).join(', ')
}

/**
 * Routing state of one access point in the API process that answered: each
 * routed model's backends in routing order with their breaker, and the cache.
 * Operators read it; purging the response cache is offered to admins only and
 * asks first. A failed refresh keeps the last good figures, labelled as stale.
 */
export default function AccessPointRoutingPanel({ accessPointId, isAdmin }: { accessPointId: string; isAdmin: boolean }) {
  const queryClient = useQueryClient()
  const [confirming, setConfirming] = useState(false)
  const routing = useQuery({ queryKey: ['ap-routing', accessPointId], queryFn: () => getAccessPointRouting(accessPointId) })
  const purgeRef = useRef<HTMLButtonElement>(null)
  const confirmRef = useRef<HTMLButtonElement>(null)
  // Opening the confirmation moves focus to its button; cancelling returns it to Purge cache.
  useEffect(() => { if (confirming) confirmRef.current?.focus() }, [confirming])
  const purge = useMutation({
    mutationFn: () => purgeAccessPointCache(accessPointId),
    onSuccess: () => { void queryClient.invalidateQueries({ queryKey: ['ap-routing', accessPointId] }) },
    onSettled: () => setConfirming(false),
  })

  const purgedCount = purge.data?.purged
  const purgeScope = purge.data?.process_local === true ? ' (this API process)' : ''
  return (
    <Section
      title="Routing"
      actions={<>
        <Button onClick={() => void routing.refetch()} disabled={routing.isFetching}>Refresh routing state</Button>
        {isAdmin && routing.data?.cache_store && <Button ref={purgeRef} onClick={() => setConfirming(true)} disabled={purge.isPending} aria-expanded={confirming}>Purge cache</Button>}
      </>}
    >
      {isAdmin && confirming && (
        <div role="group" aria-label="Confirm purge" className="flex flex-wrap items-center gap-2 text-sm">
          <span>
            Remove the cached answers of {accessPointId}?
            {routing.data?.process_local === true && ' This clears only the API process that answers; other replicas keep their own cache.'}
          </span>
          <Button ref={confirmRef} variant="danger" onClick={() => purge.mutate()} disabled={purge.isPending}>
            {purge.isPending ? 'Purging…' : 'Confirm purge'}
          </Button>
          <Button onClick={() => { setConfirming(false); setTimeout(() => purgeRef.current?.focus(), 0) }} disabled={purge.isPending}>Cancel</Button>
        </div>
      )}
      {purge.isError && (
        <p role="alert" className={'text-sm ' + toneText('denied')}>
          {errorStatus(purge.error) === 403 ? 'Purging the cache requires the admin role.' : `Could not purge the cache: ${messageOf(purge.error)}`}
        </p>
      )}
      {purge.isSuccess && (
        <p role="status" className="text-sm text-fg">
          {typeof purgedCount === 'number'
            ? `Removed ${purgedCount} cached answers of access point ${accessPointId}${purgeScope}.`
            : `The API did not say how many cached answers were removed${purgeScope}.`}
        </p>
      )}

      {routing.isPending && <Loading label="Loading routing state" />}
      {routing.isError && (
        <Notice tone="denied" role="alert">
          {routing.data
            ? `The latest refresh of routing state failed (${messageOf(routing.error)}). The figures shown are from the last successful refresh at ${new Date(routing.dataUpdatedAt).toLocaleTimeString()}.`
            : `Could not load routing state: ${messageOf(routing.error)}.`}
          {' '}<Button variant="link" onClick={() => void routing.refetch()}>Retry</Button>
        </Notice>
      )}
      {routing.data && <RoutingView view={routing.data} />}
    </Section>
  )
}

function RoutingView({ view }: { view: AccessPointRouting }) {
  const models = view.models
  return (
    <div className="space-y-4">
      {!Array.isArray(models) && <p className="text-sm">Routed models: {UNKNOWN}</p>}
      {Array.isArray(models) && models.length === 0 && (
        <p className="text-sm text-muted">No routed models: this access point has no backends, routing or cache.</p>
      )}
      {Array.isArray(models) && models.map((m, i) => (
        <Section level={3} key={`${m.name ?? 'model'}-${i}`} title={text(m.name)}>
          <p className="text-sm">Strategy: <span className="font-semibold">{text(m.strategy)}</span></p>
          {!Array.isArray(m.backends) ? <p className="text-sm">Backends: {UNKNOWN}</p> : m.backends.length === 0 ? <p className="text-sm text-muted">No backends.</p> : (
            <Table caption={`Backends of ${text(m.name)}`}>
              <thead>
                <tr>
                  <Th align="right">Order</Th>
                  <Th>Backend</Th>
                  <Th align="right">Weight</Th>
                  <Th align="right">Priority</Th>
                  <Th>Breaker</Th>
                  <Th align="right">Consecutive failures</Th>
                  <Th>Recent outcomes</Th>
                </tr>
              </thead>
              <tbody>
                {m.backends.map((b, j) => (
                  <tr key={j}>
                    <Td numeric>{j + 1}</Td>
                    <Td mono>{`${text(b.surface_ref)}/${text(b.native_model)}`}</Td>
                    <Td numeric>{num(b.weight)}</Td>
                    <Td numeric>{num(b.priority)}</Td>
                    <Td>{breakerText(b)}</Td>
                    <Td numeric>{num(b.breaker?.consecutive_failures)}</Td>
                    <Td className="text-xs">{recentText(b.breaker?.recent)}</Td>
                  </tr>
                ))}
              </tbody>
            </Table>
          )}
        </Section>
      ))}
      {view.cache_store && (
        <p className="text-sm">Response cache (this process): {num(view.cache_store.entries)} entries, {num(view.cache_store.bytes)} of {num(view.cache_store.max_bytes)} bytes</p>
      )}
      {view.process_local === true && <p className="text-xs text-muted">State is per API process and in memory: other replicas keep their own.</p>}
      {typeof view.process_local !== 'boolean' && <p className="text-xs text-muted">Scope of this state: unknown.</p>}
    </div>
  )
}
