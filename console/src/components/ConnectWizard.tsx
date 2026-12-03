import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { connectErrorMessage, getConnect, listClientProfiles } from '../api/overview'
import { Button, Code, CopyButton, Field, Loading, Notice, Section, selectClass } from './ui'
import { StepCode } from './SetupSteps'
import { useFocusTrap } from '../hooks/useFocusTrap'

/** Profiles that speak only the Claude apps gateway protocol sign in through a gateway server, not an access point. */
const connectable = (p: { protocols: string[] }) => p.protocols.some(x => x !== 'claude-apps')

function UrlRow({ label, url }: { label: string; url: string }) {
  return (
    <li className="flex flex-wrap items-center gap-2 text-sm">
      <span className="min-w-40 text-xs text-muted">{label}</span>
      <Code>{url}</Code>
      <CopyButton text={url} label={`${label} URL`} />
    </li>
  )
}

/** Step 2: server-built connection details for one client profile. */
export function ConnectDetails({ accessPointId, client }: { accessPointId: string; client: string }) {
  const q = useQuery({ queryKey: ['ap-connect', accessPointId, client], queryFn: () => getConnect(accessPointId, client), retry: false })
  if (q.isLoading) return <Loading label="Building connection details" />
  if (q.isError) return <Notice tone="denied" role="alert">{connectErrorMessage(q.error)}</Notice>
  const c = q.data!
  const urls = Object.entries(c.base_urls ?? {})
  const endpoints = c.endpoints ?? []
  return (
    <div aria-label="Connection details" className="space-y-6">
      <Section level={3} title="URLs">
        <ul className="space-y-1">
          {urls.map(([family, url]) => <UrlRow key={family} label={`${family} base URL`} url={url} />)}
          {endpoints.map(e => <UrlRow key={`${e.protocol}-${e.transport}-${e.url}`} label={`${e.label ?? e.protocol} (${e.transport})${e.query?.length ? `, requires ?${e.query.join('&')}=` : ''}`} url={e.url} />)}
          {c.mcp_url && <UrlRow label="MCP URL" url={c.mcp_url} />}
          {c.mcp_catalog_url && <UrlRow label="MCP catalog URL" url={c.mcp_catalog_url} />}
          {c.skills_url && <UrlRow label="Skills URL" url={c.skills_url} />}
        </ul>
        {urls.length === 0 && endpoints.length === 0 && !c.mcp_url && !c.skills_url && <p className="text-sm text-muted">This access point has nothing a client can connect to yet.</p>}
      </Section>
      {!!c.models?.length && (
        <Section level={3} title="Models">
          <ul className="ml-5 list-disc text-sm">{c.models.map(m => <li key={m.name}><Code>{m.name}</Code>: {(m.protocols ?? []).join(', ') || 'no client protocol reaches it'}</li>)}</ul>
        </Section>
      )}
      <Section level={3} title="Authentication">
        <p role="note" aria-label="API key headers" className="text-sm text-muted">
          SDKs may pass the AIPlex token as their normal API key: on Anthropic paths in <Code>x-api-key</Code>, on Google paths in <Code>x-goog-api-key</Code>, and on Azure OpenAI model-gateway paths in <Code>api-key</Code>. OpenAI SDKs already send it as a bearer token. A token in a URL query parameter (such as <Code>?key=</Code>) is rejected.
        </p>
        <p className="text-sm text-muted">
          {c.auth.scheme} in the <Code>{c.auth.header}</Code> header, read from <Code>${c.auth.token_env}</Code>. For caller kinds: {(c.auth.caller_kinds ?? []).join(', ') || 'any'}.
        </p>
        {c.auth.authorization_servers?.length ? <p className="text-sm">Authorization servers: {c.auth.authorization_servers.join(', ')}</p> : null}
        {c.auth.resource_metadata_url && <ul><UrlRow label="Resource metadata" url={c.auth.resource_metadata_url} /></ul>}
        {!!c.auth.steps?.length && <ol className="ml-5 list-decimal space-y-1 text-sm">{c.auth.steps.map(s => <li key={s}>{s}</li>)}</ol>}
      </Section>
      {!!c.snippets?.length && (
        <Section level={3} title="Configuration">
          {c.snippets.map((s, i) => (
            <div key={`${i}-${s.title}`}><p className="text-sm font-medium text-fg">{s.title}</p><StepCode step={{ title: s.title, language: s.language, content: s.content }} /></div>
          ))}
        </Section>
      )}
      {!!c.notes?.length && (
        <Section level={3} title="Notes"><ul className="ml-5 list-disc text-sm text-muted">{c.notes.map(n => <li key={n}>{n}</li>)}</ul></Section>
      )}
    </div>
  )
}

/** Connect wizard: pick a client profile (or generic), then show how to connect it. */
export default function ConnectWizard({ accessPointId, onClose }: { accessPointId: string; onClose: () => void }) {
  const profiles = useQuery({ queryKey: ['client-profiles'], queryFn: listClientProfiles })
  const [choice, setChoice] = useState('generic')
  const [shown, setShown] = useState<string | null>(null)
  const ref = useFocusTrap<HTMLElement>(true, onClose)
  return (
    <div className="fixed inset-0 z-40 flex items-start justify-center overflow-y-auto scrim p-4" onMouseDown={e => { if (e.target === e.currentTarget) onClose() }}>
      <section ref={ref} role="dialog" aria-modal="true" aria-label={`Connect a client to ${accessPointId}`} tabIndex={-1} className="w-full max-w-3xl space-y-4 rounded-md border border-line bg-raised p-4 shadow-lg">
        <div className="flex items-start justify-between gap-3">
          <Section title={`Connect a client to ${accessPointId}`} className="min-w-0" />
          <Button variant="ghost" onClick={onClose}>Close</Button>
        </div>
        <div className="flex flex-wrap items-end gap-2">
          <Field label="Harness or client">
            {c => (
              <select {...c} value={choice} onChange={e => { setChoice(e.target.value); setShown(null) }} className={selectClass + ' max-w-full'}>
                <option value="generic">Generic (any OpenAI, Anthropic, Google or MCP client)</option>
                {(profiles.data ?? []).filter(connectable).map(p => <option key={p.id} value={p.id}>{p.name} ({p.protocols.join(', ')})</option>)}
              </select>
            )}
          </Field>
          <Button variant="primary" onClick={() => setShown(choice)}>Show connection details</Button>
        </div>
        {profiles.isError && <Notice tone="warning" role="alert">Could not load client profiles ({(profiles.error as Error).message}); only the generic option is available.</Notice>}
        {shown && <ConnectDetails key={shown} accessPointId={accessPointId} client={shown} />}
      </section>
    </div>
  )
}
