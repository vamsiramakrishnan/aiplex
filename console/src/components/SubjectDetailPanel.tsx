import { useEffect, useRef } from 'react'
import { useQuery } from '@tanstack/react-query'
import { getSubject, type OverviewAccessItem, type OverviewAccessPointQuota, type SubjectDetail, type SubjectKind } from '../api/overview'
import { errorStatus } from '../api/accessPoints'
import { countNoun } from '../api/usage'
import { CostText, RequestsText, TokensText, UsageGroupsTable, lastSeenText } from './OverviewUsageCells'
import { Button, Code, DescriptionList, EmptyState, Loading, LoadError, Notice, Panel, Section, StatusBadge, Table, Td, Th, toneText, type Tone } from './ui'

export interface AccessLabel { text: string; tone: 'granted' | 'unknown' | 'denied' | 'conditional' }

/**
 * How an access item reads. Only a state of "granted" whose reasons are not all
 * conditional reads as Granted; unknown and conditional never do.
 */
export function accessLabel(item: Pick<OverviewAccessItem, 'state' | 'reasons'>): AccessLabel {
  if (item.state === 'not_granted') return { text: 'Not granted', tone: 'denied' }
  if (item.state === 'granted') {
    const reasons = item.reasons ?? []
    if (reasons.length > 0 && reasons.every(r => r.conditional)) return { text: 'Conditional', tone: 'conditional' }
    return { text: 'Granted', tone: 'granted' }
  }
  return { text: 'Unknown', tone: 'unknown' }
}
const STATUS_TONE: Record<AccessLabel['tone'], Tone> = { granted: 'ok', denied: 'unknown', unknown: 'warning', conditional: 'warning' }
const TONE = {
  granted: toneText('ok'), denied: 'text-muted',
  unknown: toneText('warning'), conditional: toneText('warning'),
} as const

function AccessTable({ title, items }: { title: string; items: OverviewAccessItem[] | null }) {
  if (!items || items.length === 0) return <EmptyState>No {title.toLowerCase()} are reachable through the access points considered.</EmptyState>
  return (
    <Table caption={title}>
      <thead><tr><Th>Name</Th><Th>Access point</Th><Th>Access</Th><Th>Why</Th></tr></thead>
      <tbody>
        {items.map(it => {
          const label = accessLabel(it)
          return (
            <tr key={`${it.access_point_id}:${it.kind}:${it.name}`}>
              <Td mono>{it.name}</Td>
              <Td className="text-xs">{it.access_point_id}</Td>
              <Td><StatusBadge status={label.text} tone={STATUS_TONE[label.tone]} /></Td>
              <Td className="text-xs">
                <ul className="space-y-0.5">
                  {(it.reasons ?? []).map((r, i) => (
                    <li key={i}>
                      <span className="text-muted">{r.type}{r.ref ? ` ${r.ref}` : ''}</span>
                      {r.conditional && <span className="ml-1"><StatusBadge status="conditional" tone="warning" /></span>}
                      {r.detail && <span>: {r.detail}</span>}
                    </li>
                  ))}
                  {(it.reasons ?? []).length === 0 && <li className="text-muted">No explanation provided.</li>}
                </ul>
              </Td>
            </tr>
          )
        })}
      </tbody>
    </Table>
  )
}

export function CoverageBadge({ coverage }: { coverage: OverviewAccessPointQuota['coverage'] }) {
  const map: Record<string, [string, Tone]> = {
    covered: ['Quota covered', 'ok'],
    not_required: ['No quota required', 'unknown'],
    uncovered: ['Quota uncovered: requests are rejected', 'denied'],
    unknown: ['Quota coverage unknown', 'warning'],
  }
  const [text, tone] = map[coverage.state] ?? [`Quota ${coverage.state}`, 'warning']
  return <StatusBadge status={text} tone={tone} />
}

/** Everything the overview knows about one subject: identity, access with reasons, quota, usage. */
export default function SubjectDetailPanel({ kind, id, since, onClose }: { kind: SubjectKind; id: string; since: string; onClose: () => void }) {
  const q = useQuery({ queryKey: ['overview-subject', kind, id, since], queryFn: () => getSubject(kind, id, since) })
  const ref = useRef<HTMLElement>(null)
  // The panel opens below the table: move focus to it so a keyboard or screen reader user lands on it.
  useEffect(() => { ref.current?.focus() }, [])
  const close = () => {
    onClose()
    setTimeout(() => [...document.querySelectorAll<HTMLElement>('[data-details-for]')].find(el => el.dataset.detailsFor === id)?.focus(), 0)
  }
  return (
    <aside ref={ref} tabIndex={-1} aria-label={`Details for ${id}`} className="focus:outline-none">
      <Panel className="space-y-4">
        <Section title={q.data?.display_name || id} actions={<Button variant="ghost" size="sm" onClick={close}>Close</Button>} />
        {q.isLoading && <Loading label="Loading details…" />}
        {q.isError && (errorStatus(q.error) === 403
          ? <Notice tone="denied" role="alert">You do not have access to subject details.</Notice>
          : <LoadError what="details" error={q.error} />)}
        {q.data && <Body d={q.data} />}
      </Panel>
    </aside>
  )
}

function Body({ d }: { d: SubjectDetail }) {
  return (
    <div className="space-y-6">
      <Section level={3} title="Identity">
        <p className="text-sm text-fg"><strong>{d.identity.source}</strong>{d.identity.detail ? `: ${d.identity.detail}` : ''}</p>
        <p className="break-all"><Code>{d.id}</Code></p>
        {d.aliases?.length ? <p className="text-xs text-muted">Also known as: {d.aliases.join(', ')}</p> : null}
        {d.identity_bindings?.map(b => <p key={b.id} className="text-xs text-fg">Identity binding <Code>{b.id}</Code> ({b.preset}): issuer <Code>{b.issuer}</Code>, subject <Code>{b.subject}</Code></p>)}
        {d.user_identity_providers?.map(p => <p key={p.id} className="text-xs text-fg">User identity provider <Code>{p.id}</Code>{p.disabled ? ' (disabled)' : ''}: issuer <Code>{p.issuer}</Code></p>)}
        <p className="text-xs text-muted">Last seen: {lastSeenText(d.last_seen)}</p>
      </Section>

      <Section level={3} title="Access points">
        {(d.access_points ?? []).length === 0 ? <EmptyState>No access points were evaluated for this subject.</EmptyState> : (
          <ul className="space-y-1 text-sm">
            {d.access_points!.map(a => (
              <li key={a.id}><Code>{a.id}</Code>: <strong className={a.admits === 'yes' ? TONE.granted : a.admits === 'no' ? TONE.denied : TONE.unknown}>{a.admits === 'yes' ? 'Admitted' : a.admits === 'no' ? 'Not admitted' : 'Unknown'}</strong> <span className="text-xs text-muted">{a.reason}</span></li>
            ))}
          </ul>
        )}
      </Section>

      <Section level={3} title="What it can reach" description={<>{d.access.scopes_note}{!d.access.scopes_known && ' Items that depend on scopes are shown as unknown, not as granted.'}</>}>
        {d.access.truncated && <Notice tone="warning" role="alert">The access list was truncated.</Notice>}
        <p className="text-xs font-medium text-muted">Models</p><AccessTable title="Models" items={d.access.models} />
        <p className="text-xs font-medium text-muted">Tools</p><AccessTable title="Tools" items={d.access.tools} />
        <p className="text-xs font-medium text-muted">Skills</p><AccessTable title="Skills" items={d.access.skills} />
      </Section>

      <Section level={3} title="Quota">
        {(d.quota.access_points ?? []).map(a => (
          <div key={a.access_point_id} className="text-sm">
            <Code>{a.access_point_id}</Code>{a.qos_class ? ` (${a.qos_class})` : ''}: <CoverageBadge coverage={a.coverage} /> <span className="text-xs text-muted">{a.coverage.detail}</span>
            <div className="text-xs text-muted">{a.coverage.state === 'unknown'
              ? 'Allocations: unknown (no quota policy is visible to this server)'
              : `Allocations: ${countNoun(a.allocations?.budgets?.length ?? 0, 'budget')}, ${countNoun(a.allocations?.rates?.length ?? 0, 'rate limit')}, ${countNoun(a.allocations?.concurrency?.length ?? 0, 'concurrency limit')}`}</div>
          </div>
        ))}
        <p className="text-sm text-fg">{d.quota.balance.available ? 'Balance is available.' : <>Balance unavailable: {d.quota.balance.reason || 'no reason given'}</>}</p>
      </Section>

      <Section level={3} title="Usage">
        <DescriptionList items={[
          { term: 'Requests', detail: <strong><RequestsText usage={d.usage} /></strong> },
          { term: 'Tokens', detail: <TokensText usage={d.usage} /> },
          { term: 'Cost', detail: <CostText usage={d.usage} /> },
        ]} />
        <p className="text-xs font-medium text-muted">By model</p><UsageGroupsTable groups={d.usage_by_model} field="model_id" heading="Model" />
        <p className="text-xs font-medium text-muted">By tool</p><UsageGroupsTable groups={d.usage_by_tool} field="tool_name" heading="Tool" />
      </Section>

      {!!d.notes?.length && <ul aria-label="Notes" className="ml-5 list-disc text-xs text-muted">{d.notes.map(n => <li key={n}>{n}</li>)}</ul>}
    </div>
  )
}
