import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { ACCESS_POINT_ID } from '../api/accessPoints'
import { splitList, type ToolConnectionRecord } from '../api/toolAuth'
import {
  ToolListFailure, checkAnvilDiscovery, errorCode, errorWithCode, errorStatus, listConnectionTools,
  validateAllowedTools, validAnvilConnection,
} from '../api/toolConnections'
import { UNKNOWN } from '../api/usage'
import { Button, Code, CodeBlock, Field, Notice, Panel, Section, Table, Td, Th, inputClass, textareaClass } from './ui'

function explain(e: unknown): string {
  if (errorCode(e) === 'ACCESS_POINT_REQUIRED') return 'This deployment requires an access point. Check discovery through the caller’s access point instead of listing the connection directly.'
  if (errorCode(e) === 'UPSTREAM_SESSION_FAILED') return 'The MCP session could not start. Check the server credential, TLS, protocol version and whether the same replica receives the entire handshake.'
  if (e instanceof ToolListFailure) return `The tool server refused tools/list through the gateway: ${errorWithCode(e)}`
  const status = errorStatus(e)
  if (status === 502 || status === 504) return `tools/list through the gateway failed: ${errorWithCode(e)}. The gateway could not get a valid answer from the server at the connection's URL.`
  return `tools/list through the gateway failed: ${errorWithCode(e)}`
}

function AnvilSetup({ id, saved }: { id: string; saved: unknown }) {
  const [ap, setAP] = useState('')
  const [subject, setSubject] = useState('')
  const [selection, setSelection] = useState(() => Array.isArray(saved) && !validateAllowedTools(saved) ? saved.join(', ') : '')
  const names = splitList(selection, /[\n,]+/)
  const check = useMutation({
    mutationFn: () => checkAnvilDiscovery(ap, id, names), retry: false, gcTime: 0,
  })
  if (!validAnvilConnection(id) || !Array.isArray(saved) || validateAllowedTools(saved)) {
    return <Notice tone="warning">This connection cannot be used with the Anvil CLI. Check the ID and exact tool names against the SDK manifest.</Notice>
  }
  const namesError = validateAllowedTools(names) || (names.some(name => !saved.includes(name)) ? 'Choose only tools allowed on this connection.' : undefined)
  const pointOK = ACCESS_POINT_ID.test(ap)
  const userOK = /^[a-zA-Z0-9][a-zA-Z0-9@.+_-]{0,253}$/.test(subject)
  const create = pointOK && userOK ? `aiplex access-points create ${ap} --tool ${id} --callers user --allow-users=${subject}` : ''
  const verify = pointOK && !namesError ? `aiplex mcp anvil ${id} --check ${ap} --tools=${names.join(',')}` : ''
  return (
    <details className="space-y-3 text-sm">
      <summary className="cursor-pointer">Connect an Anvil Python or TypeScript SDK</summary>
      <p>For one bundle, add <Code>{id}</Code> to a team access point. Admit the intended caller and grant <Code>mcp:tools:&lt;name&gt;</Code> for each permitted tool.</p>
      <Field label="Access point ID" error={ap && !pointOK && 'Start with a letter or number. Use up to 128 letters, numbers, dots, underscores or hyphens.'} announceError={false}>
        {c => <input {...c} className={inputClass} value={ap} onChange={e => { setAP(e.target.value); check.reset() }} placeholder="finance" autoComplete="off" spellCheck={false} />}
      </Field>
      <details className="space-y-2">
        <summary className="cursor-pointer">Create a new access point for one user</summary>
        <p className="text-xs text-muted">This command exposes the whole connection to the named user, subject to their tool grants and policy. For an existing access point, edit it to preserve its settings.</p>
        <Field label="Verified user subject or email" hint="Enter the access point ID above and one user to prepare the command." error={subject && !userOK && 'Use a single subject or email with letters, digits, dots, underscores, hyphens, + or @.'} announceError={false}>
          {c => <input {...c} className={inputClass} value={subject} onChange={e => setSubject(e.target.value)} autoComplete="off" spellCheck={false} />}
        </Field>
        {create && <CodeBlock copyText={create} copyLabel="create access point command">{create}</CodeBlock>}
      </details>
      <Field label="Read tools to check" hint="Choose a subset of the saved names, separated by commas or new lines. This check leaves grants unchanged." error={namesError} announceError={false}>
        {c => <textarea {...c} className={textareaClass} rows={2} spellCheck={false} value={selection} onChange={e => { setSelection(e.target.value); check.reset() }} />}
      </Field>
      <p className="text-xs text-muted">Discovery may contact every server on this access point. It checks read-only hints without invoking any tool. Run the command as the intended caller.</p>
      {verify && <CodeBlock copyText={verify} copyLabel="Anvil discovery command">{verify}</CodeBlock>}
      <Button onClick={() => check.mutate()} disabled={check.isPending} disabledReason={!verify ? 'Enter an access point and exact tool names.' : undefined}>
        {check.isPending ? 'Checking…' : 'Check as me'}
      </Button>
      {check.isError && <Notice tone="denied" role="alert">Could not verify discovery. {errorWithCode(check.error)}</Notice>}
      {check.isSuccess && <Notice tone="ok" role="status">Verified read tool discovery through <Code>{ap}</Code> for your current session. Other callers and tool execution remain unverified.</Notice>}
      <ul className="list-disc space-y-1.5 pl-5 text-muted">
        <li>Set <Code>ANVIL_GATEWAY_URL</Code> to the public AIPlex URL ending in <Code>/ap/{pointOK ? ap : '<access-point-id>'}/mcp</Code>.</li>
        <li>Set <Code>ANVIL_GATEWAY_CONNECTOR</Code> to the connection ID <Code>{id}</Code>. The SDK adds the prefix to tool names.</li>
        <li>Point <Code>ANVIL_GATEWAY_TOKEN_FILE</Code> to the file containing the caller’s AIPlex token.</li>
      </ul>
    </details>
  )
}

/**
 * Lists the tools callers can see: a real tools/list through the gateway, with
 * the connection's credential and tools policy applied (what
 * `aiplex mcp connections test` does). Access point discovery is independent.
 * The parent keys this panel by connection id and revision to discard stale checks.
 */
export default function ToolConnectionTools({ record, stale, onClose }: { record: ToolConnectionRecord; stale: boolean; onClose: () => void }) {
  const { id, spec } = record
  const isolated = spec.execution?.mode === 'isolated-session'
  const list = useMutation({ mutationFn: () => listConnectionTools(id) })
  const tools = list.data?.tools
  return (
    <Panel>
      <Section
        level={3}
        title={`Tools through the gateway: ${id}`}
        description="List the tools visible through this connection with your current grants, without invoking a tool."
        actions={(
          <>
            <Button autoFocus onClick={() => list.mutate()} disabled={list.isPending}>{list.isPending ? 'Listing…' : list.data ? 'List again' : 'List tools'}</Button>
            <Button variant="ghost" onClick={onClose}>Close</Button>
          </>
        )}
      >
        {isolated && !stale && <p className="text-sm text-muted">Saved connection, revision {record.revision}. Use the SDK setup below to verify discovery through an access point.</p>}
        {list.isError && <Notice tone="denied" role="alert" className="whitespace-pre-wrap">{explain(list.error)}</Notice>}
        {isolated && !stale && <AnvilSetup id={id} saved={spec.execution?.allowed_tools} />}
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
