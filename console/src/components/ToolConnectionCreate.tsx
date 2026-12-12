import { useState } from 'react'
import { splitList, validateAuthValues, type AuthValues, type ToolAuthCatalog, type ToolConnectionRecord } from '../api/toolAuth'
import {
  FORM_AUTH_TYPES, SESSION_PROTOCOL, buildConnectionSpec, createToolConnection, errorStatus, errorWithCode, isAlreadyExists, parsePastedSpec, validateAllowedTools, validateConnectionId, validateToolEndpoint,
  type TransportMode,
} from '../api/toolConnections'
import { FieldInput } from './ToolAuthEditor'
import { Button, Code, Field, Notice, Panel, Section, Tabs, inputClass, selectClass, textareaClass } from './ui'

// Sensible starting values for enum fields, as the CLI defaults them.
const DEFAULTS: Record<string, string> = { in: 'header', client_auth_method: 'client_secret_basic' }

interface Props {
  catalog: ToolAuthCatalog
  onCreated: (record: ToolConnectionRecord) => void
  onCancel: () => void
}

/**
 * Create a connection. A credential is a secret reference: there is no field in
 * this form that accepts a secret value, and every reference field is checked
 * against the reference shape (and against the look of a credential) before any
 * request is made. Auth types the form does not offer go through "Paste a full
 * specification", which applies the same checks.
 */
export default function ToolConnectionCreate({ catalog, onCreated, onCancel }: Props) {
  const offered = FORM_AUTH_TYPES.flatMap((name) => catalog.types.filter((t) => t.type === name))
  const [mode, setMode] = useState<'form' | 'paste'>('form')
  const [id, setId] = useState('')
  const [url, setUrl] = useState('')
  const [transport, setTransport] = useState<TransportMode>('streamable-http')
  const [version, setVersion] = useState(SESSION_PROTOCOL)
  const isolated = transport === 'isolated-session'
  const protocolVersion = isolated ? SESSION_PROTOCOL : version
  const [authType, setAuthType] = useState(offered.find((t) => t.type === 'none')?.type ?? offered[0]?.type ?? '')
  const [values, setValues] = useState<AuthValues>({})
  const [tools, setTools] = useState('')
  const [pasted, setPasted] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [specErrors, setSpecErrors] = useState<string[]>([])
  const [saving, setSaving] = useState(false)
  const [failure, setFailure] = useState<string | null>(null)

  const type = catalog.types.find((t) => t.type === authType)
  const changeType = (next: string) => {
    setAuthType(next)
    const t = catalog.types.find((x) => x.type === next)
    const start: AuthValues = {}
    for (const f of t?.fields ?? []) if (DEFAULTS[f.name] && f.enum?.includes(DEFAULTS[f.name])) start[f.name] = DEFAULTS[f.name]
    setValues(start)
    setErrors({})
    setFailure(null)
  }

  const write = async (cid: string, spec: Parameters<typeof createToolConnection>[1]) => {
    setSaving(true)
    setFailure(null)
    try { onCreated(await createToolConnection(cid, spec)) } catch (e) {
      const refused = errorStatus(e) === 409 || errorStatus(e) === 412
      setFailure(isAlreadyExists(e) ? errorWithCode(e)
        : refused ? `Nothing was saved: the server refused the create because a connection with this id exists now (it may have been created meanwhile). What you typed is kept. Server: ${errorWithCode(e)}`
        : `Could not create the connection: ${errorWithCode(e)}`)
    } finally { setSaving(false) }
  }

  const submitForm = async (event: React.FormEvent) => {
    event.preventDefault()
    if (saving || !type) return
    const found: Record<string, string> = {}
    const idProblem = validateConnectionId(id)
    if (idProblem) found.id = idProblem
    const urlProblem = validateToolEndpoint(url)
    if (urlProblem) found.url = urlProblem
    const names = splitList(tools, /[\n,]+/)
    const toolsProblem = validateAllowedTools(names)
    if (toolsProblem) found.tools = toolsProblem
    if (!protocolVersion.trim()) found.version = 'Required'
    Object.assign(found, validateAuthValues(catalog, type, values))
    setErrors(found)
    if (Object.keys(found).length) return
    await write(id, buildConnectionSpec(catalog, { id, url, mode: transport, protocolVersion, authType, values, tools: names }))
  }

  const submitPaste = async (event: React.FormEvent) => {
    event.preventDefault()
    if (saving) return
    const parsed = parsePastedSpec(pasted, catalog)
    if (!parsed.ok) { setSpecErrors(parsed.errors); return }
    setSpecErrors([])
    await write(parsed.spec.id, parsed.spec)
  }

  const referenceHelp = (
    <p className="text-xs text-muted">
      Credentials are entered as <strong>secret references</strong>: the name of a secret that already exists in the tenant secret store
      {catalog.secret_references.namespace ? ` (${catalog.secret_references.namespace})` : ''}. This form never takes a secret value. Store the secret first
      (with <Code>aiplex dev</Code>, set <Code>AIPLEX_TOOL_SECRET_&lt;NAME&gt;</Code> in the environment of the API process); the gateway checks the reference exists when
      the connection is saved and resolves it only when a tool is called.
    </p>
  )
  const actions = (
    <div className="flex gap-2">
      <Button type="submit" variant="primary" disabled={saving || (mode === 'form' && !type)}>{saving ? 'Creating…' : 'Create connection'}</Button>
      <Button onClick={onCancel} disabled={saving}>Cancel</Button>
    </div>
  )

  return (
    <Panel>
      <Section level={3} title="Add tool connection">
        <Tabs
          label="How to describe the connection"
          value={mode}
          onChange={(next) => { setMode(next); setFailure(null) }}
          items={[{ id: 'form', label: 'Guided form' }, { id: 'paste', label: 'Paste a full specification' }]}
        >
          <div className="space-y-4">
            {failure && <Notice tone="denied" role="alert" className="whitespace-pre-wrap">{failure}</Notice>}

            {mode === 'form' ? (
              <form onSubmit={submitForm} aria-label="New tool connection form" noValidate className="space-y-4">
                {referenceHelp}
                <Field label="Connection ID (required)" error={errors.id && <span role="alert">id: {errors.id}</span>}>
                  {(c) => <input {...c} className={inputClass} value={id} onChange={(e) => setId(e.target.value)} autoComplete="off" spellCheck={false} />}
                </Field>
                <Field label="MCP server URL (required)" hint={isolated ? 'Use the HTTPS endpoint for the upstream MCP server, such as https://anvil.example.com/mcp. Keep credentials out of the URL.' : 'The streamable HTTP endpoint. No credentials in the URL.'} error={errors.url && <span role="alert">url: {errors.url}</span>}>
                  {(c) => <input {...c} className={inputClass} value={url} onChange={(e) => setUrl(e.target.value)} autoComplete="off" spellCheck={false} placeholder="https://mcp.example.com/mcp" />}
                </Field>
                <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                  <Field label="Transport" hint={isolated && 'AIPlex opens a fresh session for each tool list or call. Sessions are never shared.'}>
                    {(c) => (
                      <select {...c} className={selectClass} value={transport} onChange={(e) => setTransport(e.target.value as TransportMode)}>
                        <option value="streamable-http">streamable-http</option>
                        <option value="json">json</option>
                        <option value="isolated-session">Isolated session (Anvil)</option>
                      </select>
                    )}
                  </Field>
                  <Field label="MCP protocol version" hint={isolated && 'Isolated sessions require this version.'} error={!isolated && errors.version && <span role="alert">protocol version: {errors.version}</span>}>
                    {(c) => <input {...c} className={inputClass} value={protocolVersion} readOnly={isolated} onChange={(e) => setVersion(e.target.value)} autoComplete="off" />}
                  </Field>
                </div>
                <Field
                  label="Auth type"
                  hint={<>{type?.description} Other types (delegated user OAuth, token exchange, Google ID token) go through &ldquo;Paste a full specification&rdquo;.</>}
                >
                  {(c) => (
                    <select {...c} className={selectClass} value={authType} onChange={(e) => changeType(e.target.value)}>
                      {offered.map((t) => <option key={t.type} value={t.type}>{t.title} ({t.type})</option>)}
                    </select>
                  )}
                </Field>
                {offered.length === 0 && <Notice tone="denied" role="alert">The auth type catalog offers none of the types this form supports. Use &ldquo;Paste a full specification&rdquo;.</Notice>}
                {type?.fields.map((field) => (
                  <FieldInput key={`${type.type}.${field.name}`} field={field} value={values[field.name] ?? ''} error={errors[field.name]}
                    onChange={(v) => setValues((prev) => ({ ...prev, [field.name]: v }))}
                    pattern={catalog.secret_references.pattern} namespace={catalog.secret_references.namespace} />
                ))}
                <Field label="Allowed tools (required)" hint={isolated
                  ? <>Enter exact tool names, one per line or comma separated. For an Anvil bundle, choose reviewed <Code>mcpTool</Code> entries from <Code>sdk/manifest.json</Code>.</>
                  : 'The tools callers may use (execution.allowed_tools), one per line or comma separated.'} error={errors.tools && <span role="alert">tools: {errors.tools}</span>}>
                  {(c) => <textarea {...c} className={textareaClass} rows={3} value={tools} onChange={(e) => setTools(e.target.value)} spellCheck={false} />}
                </Field>
                {actions}
              </form>
            ) : (
              <form onSubmit={submitPaste} aria-label="Paste tool connection specification" noValidate className="space-y-4">
                {referenceHelp}
                <Field
                  label="Full specification (JSON)"
                  hint={<>Credentials in the auth block must be references (<Code>secret_ref</Code>, <Code>client_secret_ref</Code>). A specification that carries a secret value is refused here, before anything is sent.</>}
                >
                  {(c) => <textarea {...c} className={textareaClass} rows={12} value={pasted} onChange={(e) => setPasted(e.target.value)} spellCheck={false} />}
                </Field>
                {specErrors.length > 0 && (
                  <Notice tone="denied" role="alert">
                    <ul className="list-disc pl-5">
                      {specErrors.map((e) => <li key={e} className="whitespace-pre-wrap">{e}</li>)}
                    </ul>
                  </Notice>
                )}
                {actions}
              </form>
            )}
          </div>
        </Tabs>
      </Section>
    </Panel>
  )
}
