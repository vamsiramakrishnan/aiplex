import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useAuth } from '../hooks/useAuth'
import { accessPointView, listAccessPointViews } from '../api/accessPoints'
import { TIME_PRESETS, presetSince, usageSummary, type TimePreset } from '../api/usage'
import { Button, Code, LinkButton, DescriptionList, EmptyState, Field, Loading, Panel, Section, TextLink, Time, selectClass } from './ui'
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

function formatUnresolvedTenantReason(reason: string): string {
  switch (reason) {
    case 'ambiguous_grants':
      return 'ambiguous grants across multiple tenants'
    case 'no_binding':
      return 'no tenant binding for this caller'
    default:
      return reason.replace(/_/g, ' ')
  }
}

/** Who the server says you are, and what you hold. */
export function IdentityCard() {
  const { user, ambient } = useAuth()
  if (!user) return null
  const principalId = user.principal_id || user.sub
  const roles = user.roles ?? []
  const scopes = user.scopes ?? []
  return (
    <Section title="Your identity">
      <Panel>
        <DescriptionList items={[
          { term: 'Name', detail: user.display_name || user.email || user.subject || 'unknown' },
          ...(user.email ? [{ term: 'Email', detail: <span className="break-all">{user.email}</span> }] : []),
          ...(user.subject ? [{ term: 'Subject', detail: <Code>{user.subject}</Code> }] : []),
          { term: 'Principal', detail: principalId ? <Code copyText={principalId} copyLabel="your principal ID">{principalId}</Code> : 'unknown' },
          {
            term: 'Actor',
            detail: user.actor_id || user.actor_subject ? (
              <span>
                <Code>{user.actor_id || 'unknown ID'}</Code>
                <span className="ml-1.5 text-muted">
                  (acting for the principal{user.actor_subject ? `, subject ${user.actor_subject}` : ''})
                </span>
              </span>
            ) : 'none',
          },
          { term: 'OAuth client', detail: user.azp ? <Code>{user.azp}</Code> : 'none' },
          {
            term: 'Tenant',
            detail: user.tenant_id ? (
              <span>
                <Code>{user.tenant_id}</Code>
                {user.home_tenant && user.home_tenant !== user.tenant_id && (
                  <span className="ml-1.5 text-muted">(home tenant: <Code>{user.home_tenant}</Code>)</span>
                )}
              </span>
            ) : user.tenant_unresolved_reason ? (
              <span>unknown ({formatUnresolvedTenantReason(user.tenant_unresolved_reason)})</span>
            ) : 'unknown',
          },
          {
            term: 'Groups',
            detail: user.groups_known === false
              ? 'unknown (not verified for this token)'
              : user.groups_known === true
                ? (user.groups?.length ? user.groups.join(', ') : 'none (verified empty)')
                : (user.groups?.length ? user.groups.join(', ') : 'unknown'),
          },
          { term: 'Role', detail: roles.length ? roles.join(', ') : 'none (you can use the access points that admit you)' },
          { term: 'Grants', detail: scopes.length ? <span className="break-all font-mono text-xs">{scopes.join(' ')}</span> : 'none yet. Ask an administrator for model and tool grants.' },
          ...(user.token_expires_at ? [{ term: 'Token expires', detail: <Time value={user.token_expires_at} /> }] : []),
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
              <Section as="div" level={hideHeading ? 2 : 3} title={<TextLink to={`/access-points/${encodeURIComponent(v.id)}`}>{v.display_name || v.id}</TextLink>} description={<span className="font-mono text-xs">{v.id}</span>} />
              <ul className="space-y-1">
                {v.endpoints.slice(0, 3).map((e) => (
                  <li key={e.url} className="flex flex-wrap items-center gap-2">
                    <span className="text-xs text-muted">{endpointLabel(e)}</span>
                    <Code copyText={e.url} copyLabel={`${endpointLabel(e)} URL of ${v.id}`}>{e.url}</Code>
                  </li>
                ))}
              </ul>
              <div className="flex gap-3">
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
