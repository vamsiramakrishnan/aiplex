import { endpointGroupsFromConnect, type AccessPointSpec } from '../api/accessPoints'
import type { ConnectInfo } from '../api/overview'
import { Code, CopyButton, Loading, Notice, Panel, Section } from './ui'

/** Endpoint URLs of an access point, grouped by protocol, each with a copy button. The URLs come from the server. */
export default function EndpointList({ spec, connect, connectError, connectLoading }: {
  spec: AccessPointSpec
  /** The server's connect response: the only source of URLs. */
  connect?: ConnectInfo | null
  connectError?: string
  connectLoading?: boolean
}) {
  const groups = connect ? endpointGroupsFromConnect(spec, connect) : []
  return (
    <Section
      title="Endpoints"
      id="ap-endpoints"
      description={connect ? 'URLs are built by the server from its configured public URL and list only what this access point serves. Callers authenticate with their AIPlex token; the access point decides what that token may reach.' : undefined}
    >
      {!connect && (connectLoading
        ? <Loading label="Asking the server for its public URLs" />
        : (
          <Notice tone="warning" role="note">
            The server could not provide endpoint URLs{connectError ? `: ${connectError}` : ''}. The Console does not guess them from its own address, which may not be the address clients use.
          </Notice>
        ))}
      {connect && groups.length === 0 && <p className="text-sm text-muted">This access point exposes no models, tools or skills yet.</p>}
      {groups.map(g => (
        <Panel key={g.id} className="space-y-2 p-3">
         <div role="group" aria-label={g.title} className="space-y-2">
          <Section level={3} title={g.title} />
          {g.note && <p className="text-xs text-status-warning-fg">{g.note}</p>}
          <ul className="space-y-1">
            {g.urls.map(u => (
              <li key={u.url} className="flex flex-wrap items-center gap-2 text-sm">
                <span className="min-w-40 text-xs text-muted">{u.label}</span>
                <Code>{u.url}</Code>
                <CopyButton text={u.url} label={`${u.label} URL for ${g.title}`} />
              </li>
            ))}
          </ul>
         </div>
        </Panel>
      ))}
    </Section>
  )
}
