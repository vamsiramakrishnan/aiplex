import { useMutation } from '@tanstack/react-query'
import { ToolListFailure, errorWithCode, errorStatus, listConnectionTools } from '../api/toolConnections'
import { UNKNOWN } from '../api/usage'
import { Button, Code, Notice, Panel, Section, Table, Td, Th } from './ui'

function explain(e: unknown): string {
  if (e instanceof ToolListFailure) return `The tool server refused tools/list through the gateway: ${errorWithCode(e)}`
  if (errorStatus(e) === 502) return `tools/list through the gateway failed: ${errorWithCode(e)}. The gateway could not get a valid answer from the server at the connection's URL.`
  return `tools/list through the gateway failed: ${errorWithCode(e)}`
}

/**
 * Lists the tools callers can see: a real tools/list through the gateway, with
 * the connection's credential and tools policy applied (what
 * `aiplex mcp connections test` does). A failure is what a client would hit.
 * The parent keys this panel by connection id, so nothing carries over.
 */
export default function ToolConnectionTools({ id, onClose }: { id: string; onClose: () => void }) {
  const list = useMutation({ mutationFn: () => listConnectionTools(id) })
  const tools = list.data?.tools
  return (
    <Panel>
      <Section
        level={3}
        title={`Tools through the gateway: ${id}`}
        description="Sends a real tools/list to the server with the connection’s credential and tools policy applied, and shows the tools callers can see. It does not call any tool."
        actions={(
          <>
            <Button autoFocus onClick={() => list.mutate()} disabled={list.isPending}>{list.isPending ? 'Listing…' : list.data ? 'List again' : 'List tools'}</Button>
            <Button variant="ghost" onClick={onClose}>Close</Button>
          </>
        )}
      >
        {list.isError && <Notice tone="denied" role="alert" className="whitespace-pre-wrap">{explain(list.error)}</Notice>}
        {tools && tools.length === 0 && <p role="status" className="text-sm">The server listed no tools. The connection&rsquo;s tools policy may be hiding them, or the server may have none.</p>}
        {tools && tools.length > 0 && (
          <Table caption={`Tools callers can see on ${id}`}>
            <thead><tr><Th>Tool</Th><Th>Description</Th><Th>Read-only</Th></tr></thead>
            <tbody>
              {[...tools].sort((a, b) => a.name.localeCompare(b.name)).map((t) => (
                <tr key={t.name}>
                  <Td><Code nowrap>{t.name}</Code></Td>
                  <Td>{t.description || t.title || 'not reported'}</Td>
                  <Td muted>{typeof t.annotations?.readOnlyHint === 'boolean' ? String(t.annotations.readOnlyHint) : UNKNOWN}</Td>
                </tr>
              ))}
            </tbody>
          </Table>
        )}
        {list.data?.truncated && <p role="status" className="text-sm">The server has more pages than the Console reads. This list is not complete.</p>}
      </Section>
    </Panel>
  )
}
