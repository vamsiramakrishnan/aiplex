import { useState } from 'react'
import { createPortal } from 'react-dom'
import { useQuery } from '@tanstack/react-query'
import { connectErrorMessage, getConnect, listClientProfiles, type ConnectSnippet } from '../api/overview'
import { connectEndpointURL } from '../api/accessPoints'
import { Button, Code, CodeBlock, CopyButton, EmptyState, Field, Loading, Notice, SearchField, Section, selectClass } from './ui'
import ConnectSetup from './ConnectSetup'
import { useFocusTrap } from '../hooks/useFocusTrap'

/** Profiles that speak only the Claude apps gateway protocol sign in through a gateway server. */
const connectable = (p: { protocols: string[] }) => p.protocols.some(x => x !== 'claude-apps')

function UrlRow({ label, url }: { label: string; url: string }) {
  return (
    <li className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
      <span className="min-w-40 text-xs text-muted">{label}</span>
      <Code copyText={url} copyLabel={label}>{url}</Code>
    </li>
  )
}

function Snippets({ snippets }: { snippets: ConnectSnippet[] }) {
  const [search, setSearch] = useState('')
  const term = search.trim().toLowerCase()
  const rows = snippets.filter(s => [s.title, s.language, s.content].some(value => value.toLowerCase().includes(term)))
  return (
    <Section level={3} title="Configuration" description="Copy the snippets you need. Commands that send model requests can consume quota.">
      {snippets.length > 3 && <SearchField label="Find a snippet" placeholder="Model, protocol, file or language" value={search} onChange={setSearch} />}
      {rows.map(s => (
        <Section key={s.title + s.content} level={4} title={s.title} className="break-words"
          actions={<CopyButton label={`code for ${s.title}`} text={s.content} />}>
          <CodeBlock maxHeight="sm" label={s.title}><code data-language={s.language}>{s.content}</code></CodeBlock>
        </Section>
      ))}
      {!rows.length && <EmptyState action={<Button onClick={() => setSearch('')}>Clear search</Button>}>No snippet matches your search.</EmptyState>}
    </Section>
  )
}

/** Server-built connection details for one client profile. */
export function ConnectDetails({ accessPointId, client }: { accessPointId: string; client: string }) {
  const q = useQuery({
    queryKey: ['ap-connect', accessPointId, client], queryFn: () => getConnect(accessPointId, client),
    retry: false, refetchOnMount: 'always', refetchOnWindowFocus: false,
  })
  // Do not let the user copy an old configuration while rechecking the public URLs and access.
  if (q.isFetching || q.isPending) return <Loading label="Building connection details" />
  if (q.isError || q.data?.access_point_id !== accessPointId || q.data.client !== client || !q.data.auth) {
    return (
      <Notice tone="denied" role="alert">
        {q.isError ? connectErrorMessage(q.error) : 'The response did not match this client and access point.'}{' '}
        <Button variant="link" onClick={() => void q.refetch()}>Retry</Button>
      </Notice>
    )
  }
  const c = q.data
  const urls = Object.entries(c.base_urls ?? {})
  const endpoints = c.endpoints ?? []
  const hasURLs = urls.length > 0 || c.mcp_url || c.mcp_catalog_url || c.skills_url
  return (
    <div role="group" aria-label="Connection details" className="space-y-6">
      <ConnectSetup details={c} />
      {hasURLs && <Section level={3} title="URLs">
        <ul className="space-y-2">
          {urls.map(([family, url]) => <UrlRow key={family} label={`${family} base URL`} url={url} />)}
          {c.mcp_url && <UrlRow label="MCP URL" url={c.mcp_url} />}
          {c.mcp_catalog_url && <UrlRow label="MCP catalog URL" url={c.mcp_catalog_url} />}
          {c.skills_url && <UrlRow label="Skills URL" url={c.skills_url} />}
        </ul>
      </Section>}
      {!hasURLs && !endpoints.length && <EmptyState>This access point has nothing a client can connect to yet.</EmptyState>}
      {!!c.snippets?.length && <Snippets snippets={c.snippets} />}
      {!!endpoints.length && (
        <Section level={3} title="Protocol endpoints" description="Replace placeholders in braces with the values for your request.">
          <ul className="space-y-2">
            {endpoints.map(e => <UrlRow key={`${e.protocol}-${e.transport}-${e.url}`} label={`${e.label ?? e.protocol} (${e.transport}) URL`} url={connectEndpointURL(e)} />)}
          </ul>
        </Section>
      )}
      {!!c.models?.length && (
        <Section level={3} title="Models">
          <ul className="space-y-2 text-sm">{c.models.map(m => (
            <li key={m.name} className="flex flex-wrap items-center gap-2">
              <Code copyText={m.name} copyLabel={`model name ${m.name}`}>{m.name}</Code>
              <span className="text-xs text-muted">{(m.protocols ?? []).join(', ') || 'no client protocol reaches it'}</span>
            </li>
          ))}</ul>
        </Section>
      )}
      <Section level={3} title="Authentication">
        <p className="text-sm">Use <Code>{c.auth.header}</Code> with the token from <Code>${c.auth.token_env}</Code>. Caller kinds: {(c.auth.caller_kinds ?? []).join(', ') || 'unknown'}.</p>
        {c.auth.authorization_servers?.length ? <p className="break-all text-sm">Authorization servers: {c.auth.authorization_servers.join(', ')}</p> : null}
        {c.auth.resource_metadata_url && <ul><UrlRow label="Resource metadata URL" url={c.auth.resource_metadata_url} /></ul>}
        {!!c.auth.steps?.length && <ol className="ml-5 list-decimal space-y-1 text-sm">{c.auth.steps.map(s => <li key={s}>{s}</li>)}</ol>}
        <p role="note" aria-label="API key headers" className="text-sm text-muted">
          SDKs may pass the AIPlex token as their normal API key: on Anthropic paths in <Code>x-api-key</Code>, on Google paths in <Code>x-goog-api-key</Code>, and on Azure OpenAI model-gateway paths in <Code>api-key</Code>. OpenAI SDKs already send it as a bearer token. A token in a URL query parameter (such as <Code>?key=</Code>) is rejected.
        </p>
      </Section>
      {!!c.notes?.length && (
        <Section level={3} title="Notes"><ul className="ml-5 list-disc space-y-1 text-sm text-muted">{c.notes.map(n => <li key={n}>{n}</li>)}</ul></Section>
      )}
    </div>
  )
}

/** Generic and Branchyard are built into the connect endpoint, separate from ClientPlex profiles. */
export default function ConnectWizard({ accessPointId, onClose }: { accessPointId: string; onClose: () => void }) {
  const profiles = useQuery({ queryKey: ['client-profiles'], queryFn: listClientProfiles, retry: false })
  const [choice, setChoice] = useState('generic')
  const [shown, setShown] = useState<string | null>(null)
  const ref = useFocusTrap<HTMLElement>(true, onClose)
  const options = (profiles.data ?? []).filter(p => connectable(p) && p.id !== 'generic' && p.id !== 'branchyard')
  const profile = options.find(p => p.id === choice)
  return createPortal(
    <div className="fixed inset-0 z-40 flex items-start justify-center scrim p-2 sm:p-6" onMouseDown={e => { if (e.target === e.currentTarget) onClose() }}>
      <section ref={ref} role="dialog" aria-modal="true" aria-label={`Connect a client to ${accessPointId}`} tabIndex={-1}
        className="flex max-h-full w-full min-w-0 max-w-3xl flex-col rounded-md border border-line bg-raised text-sm text-fg">
        <div className="flex items-center justify-between gap-3 border-b border-line px-4 py-3">
          <Section as="div" title={<>Connect a client to <Code>{accessPointId}</Code></>} className="min-w-0" />
          <Button variant="ghost" onClick={onClose}>Close</Button>
        </div>
        <div className="space-y-5 overflow-y-auto overscroll-contain p-4">
          <div className="flex flex-col gap-3 sm:flex-row sm:items-end">
            <Field label="Harness or client" className="min-w-0 flex-1">
              {c => (
                <select {...c} value={choice} onChange={e => { setChoice(e.target.value); setShown(null) }} className={selectClass}>
                  <option value="generic">Generic API or MCP client</option>
                  <option value="branchyard">Branchyard (model gateway)</option>
                  {options.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
                </select>
              )}
            </Field>
            <Button variant={shown ? 'secondary' : 'primary'} aria-expanded={!!shown} onClick={() => setShown(shown ? null : choice)}>
              {shown ? 'Hide connection details' : 'Show connection details'}
            </Button>
          </div>
          {profile && <p className="text-xs text-muted">Client protocols: {profile.protocols.join(', ')}</p>}
          {profiles.isLoading && <Loading label="Loading client profiles" />}
          {profiles.isError && <Notice tone="warning" role="alert">Could not load client profiles. Generic and Branchyard are still available.{' '}<Button variant="link" onClick={() => void profiles.refetch()}>Retry profiles</Button></Notice>}
          {!shown && <p className="text-sm text-muted">Review the URLs and setup instructions before changing any settings. The Console never writes to your client.</p>}
          {shown && <ConnectDetails key={shown} accessPointId={accessPointId} client={shown} />}
        </div>
      </section>
    </div>,
    document.body,
  )
}
