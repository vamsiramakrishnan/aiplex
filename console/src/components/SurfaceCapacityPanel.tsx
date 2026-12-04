import { useQuery } from '@tanstack/react-query'
import * as api from '../api/modelSurfaces'
import { Button, DescriptionList, EmptyState, Loading, Notice, Panel, Section, Time } from './ui'

/**
 * Last provider limits a server replica observed for a surface, and the
 * capacity policy's cooldown phase. Limits the provider did not report are
 * "unknown", never zero.
 */
export default function SurfaceCapacityPanel({ surfaceId }: { surfaceId: string }) {
  const q = useQuery({ queryKey: ['surface-capacity', surfaceId], queryFn: () => api.getSurfaceCapacity(surfaceId), retry: false })
  if (q.isPending) return <Loading label="Loading capacity" />
  if (q.isError) {
    const status = (q.error as { status?: number }).status
    return <Notice tone={status === 403 ? 'unknown' : 'denied'} role="alert">{status === 403 ? 'Capacity details need an administrator.' : `Could not load capacity: ${(q.error as Error).message}`}</Notice>
  }
  const c = q.data
  const l = c.limits
  const policy = c.capacity_policy
  return <Panel>
    <Section
      level={3}
      title={`Capacity of ${surfaceId}`}
      description="Advisory. Each server replica keeps its own last observation, so another replica may show a different one."
      actions={<Button disabled={q.isFetching} onClick={() => void q.refetch()}>{q.isFetching ? 'Reloading…' : 'Reload'}</Button>}
    >

    <div role="group" aria-label="Last observed limits">
      <Section level={4} title="Last observed provider limits">
      {!c.observed || !l ? <EmptyState>No provider limit has been observed on this replica yet.</EmptyState> : <DescriptionList items={[
        { term: 'Observed', detail: <><Time value={l.observed_at} /> ({l.provider})</> },
        { term: 'Classification', detail: l.classification || 'none' },
        ...(l.http_status !== undefined ? [{ term: 'HTTP status', detail: l.http_status }] : []),
        { term: 'Retry after', detail: l.retry_after_ms === undefined ? api.UNKNOWN : `${l.retry_after_ms.toLocaleString('en-US')} ms` },
        { term: 'Requests', detail: api.describeWindow(l.requests) },
        { term: 'Tokens', detail: api.describeWindow(l.tokens) },
        { term: 'Input tokens', detail: api.describeWindow(l.input_tokens) },
        { term: 'Output tokens', detail: api.describeWindow(l.output_tokens) },
      ]} />}
      </Section>
    </div>

    <div role="group" aria-label="Capacity policy state">
      <Section level={4} title="Capacity policy">
      {!policy.enabled || !policy.policy ? <p className="text-sm text-muted">Off. Limits are observed but nothing is enforced.</p> : <>
        <p className="text-sm text-fg">Cooldown phase: <strong className="font-medium">{policy.cooldown?.phase ?? 'none'}</strong>{policy.cooldown?.until ? <> until <Time value={policy.cooldown.until} /></> : ''}{policy.cooldown?.retry_after_ms ? ` (retry after ${policy.cooldown.retry_after_ms.toLocaleString('en-US')} ms)` : ''}</p>
        <p className="text-xs text-muted">{api.PHASE_TEXT[policy.cooldown?.phase ?? 'none'] ?? ''}</p>
        <p className="text-xs text-muted">Cooldown {policy.policy.cooldown_enabled ? `on (up to ${policy.policy.max_cooldown_seconds}s)` : 'off'} · headroom {policy.policy.headroom_fraction ? `${policy.policy.headroom_fraction} (minimum weight ${policy.policy.min_weight}, default weight ${policy.policy.default_weight})` : 'off'} · signals used for up to {policy.policy.signal_max_age_seconds}s</p>
      </>}
      </Section>
    </div>
    </Section>
  </Panel>
}
