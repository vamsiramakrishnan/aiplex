import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useAuth } from '../hooks/useAuth'
import { accessPointView, listAccessPointViews } from '../api/accessPoints'
import { TIME_PRESETS, presetSince, usageSummary, type TimePreset } from '../api/usage'
import { Button, Code, CopyButton, LinkButton, DescriptionList, EmptyState, Field, Loading, Panel, Section, selectClass } from './ui'
import { ErrorNotice } from './Forbidden'
import ConnectWizard from './ConnectWizard'
import UsageSummaryTable, { UsageHeadline } from './UsageSummaryTable'

const ENDPOINT_LABELS: Record<string, string> = {
  models: 'Model listing (OpenAI-compatible)',
  mcp: 'MCP tools (Streamable HTTP)',
  mcp_catalog: 'MCP registry catalog',
  skills: 'Skills manifest',
}
export const endpointLabel = (e: { kind: string; label?: string }) => e.label ?? ENDPOINT_LABELS[e.kind] ?? e.kind.replace(/[_-]/g, ' ')

/** Who the server says you are, and what you hold. */
export function IdentityCard() {
  const { user, ambient } = useAuth()
  if (!user) return null
  return (
    <Section title="Your identity">
      <Panel>
        <DescriptionList items={[
          { term: 'Name', detail: user.display_name || user.email },
          { term: 'Email', detail: <span className="break-all">{user.email}</span> },
          { term: 'Principal', detail: <span className="flex flex-wrap items-center gap-2"><span className="min-w-0 break-all"><Code>{user.sub}</Code></span><CopyButton text={user.sub} label="your principal ID" /></span> },
          { term: 'Role', detail: user.roles.length ? user.roles.join(', ') : 'none (you can use the access points that admit you)' },
          { term: 'Grants', detail: user.scopes.length ? <span className="break-all font-mono text-xs">{user.scopes.join(' ')}</span> : 'none yet. Ask an administrator for model and tool grants.' },
          ...(ambient ? [{ term: 'Session', detail: 'Signed in by this server.' }] : []),
        ]} />
      </Panel>
    </Section>
  )
}

/** The access points that admit the caller, each with endpoint URLs and a Connect panel. */
export function YourAccessPoints({ hideHeading }: { hideHeading?: boolean } = {}) {
  const list = useQuery({ queryKey: ['access-point-views'], queryFn: listAccessPointViews })
  const [connecting, setConnecting] = useState<string | null>(null)
  if (list.isLoading) return <Loading label="Loading your access points" />
  if (list.isError) return <ErrorNotice error={list.error} what="access points" onRetry={() => void list.refetch()} />
  const views = (list.data ?? []).map(accessPointView)
  const cards = (
    <>
      {views.length === 0 && <EmptyState>No access point admits you yet. Ask an administrator to add you to one.</EmptyState>}
      <ul className="grid gap-4 md:grid-cols-2">
        {views.map((v) => (
          <li key={v.id}>
            <Panel className="space-y-3">
              <Section level={hideHeading ? 2 : 3} title={v.display_name || v.id} description={<span className="font-mono text-xs">{v.id}</span>} />
              <ul className="space-y-1">
                {v.endpoints.slice(0, 3).map((e) => (
                  <li key={e.url} className="flex flex-wrap items-center gap-2">
                    <span className="text-xs text-muted">{endpointLabel(e)}</span>
                    <CopyButton text={e.url} label={`${endpointLabel(e)} URL of ${v.id}`} />
                  </li>
                ))}
              </ul>
              <div className="flex gap-3">
                <LinkButton variant="link" to={`/access-points/${encodeURIComponent(v.id)}`} aria-label={`Open ${v.display_name || v.id}`}>Open</LinkButton>
                <Button variant="link" aria-label={`Connect a client to ${v.id}`} onClick={() => setConnecting(connecting === v.id ? null : v.id)} aria-expanded={connecting === v.id}>Connect</Button>
              </div>
              {connecting === v.id && <ConnectWizard accessPointId={v.id} onClose={() => setConnecting(null)} />}
            </Panel>
          </li>
        ))}
      </ul>
    </>
  )
  return hideHeading
    ? <section aria-label="Your access points" className="space-y-3">{cards}</section>
    : (
      <Section title="Access points that admit you" actions={<LinkButton variant="link" to="/access-points">All access points</LinkButton>}>
        {cards}
      </Section>
    )
}

/** The caller's own usage (the server limits non-admins to their own records). */
export function YourUsage() {
  const [preset, setPreset] = useState<TimePreset>('24h')
  const [since, setSince] = useState(() => presetSince('24h'))
  const q = useQuery({ queryKey: ['own-usage', since ?? ''], queryFn: () => usageSummary(since ? { since } : {}, ['access_point_id']) })
  return (
    <Section
      title="Your usage"
      actions={
        <Field label="Time range">
          {(c) => (
            <select {...c} value={preset} onChange={(e) => { const p = e.target.value as TimePreset; setPreset(p); setSince(presetSince(p)) }} className={selectClass + ' w-auto'}>
              {TIME_PRESETS.map((p) => <option key={p.id} value={p.id}>{p.label}</option>)}
            </select>
          )}
        </Field>
      }
    >
      {q.isLoading && <Loading label="Loading your usage" />}
      {q.isError && <ErrorNotice error={q.error} what="usage" onRetry={() => void q.refetch()} />}
      {q.data && (q.data.groups.length === 0
        ? <EmptyState>No requests in this window.</EmptyState>
        : <><UsageHeadline groups={q.data.groups} label="Your usage totals" /><UsageSummaryTable groups={q.data.groups} keyField="access_point_id" heading="Access point" /></>)}
      <div><LinkButton variant="link" to="/usage">See every request</LinkButton></div>
    </Section>
  )
}
