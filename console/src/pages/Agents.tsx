import { Fragment, useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { listAgents, listInstances, registerAgent, deleteAgent, type Agent } from '../api/client'
import { countOf } from '../api/counts'
import ScopeSelector from '../components/ScopeSelector'
import AgentIdentities from '../components/AgentIdentities'
import {
  Badge, Button, Code, CodeBlock, ConfirmAction, DescriptionList, EmptyState, Field, LoadError, Loading, Notice, Page, PageHeader, Panel,
  SearchField, Section, StatusBadge, Steps, Table, Td, Th, Time, inputClass, radioClass, textareaClass,
} from '../components/ui'

const AUTH_METHODS = [
  { value: 'client_credentials', label: 'Client credentials', desc: 'Server-to-server (internal agents, CI/CD)' },
  { value: 'authorization_code', label: 'Authorization code + PKCE', desc: 'IDE integrations (Cursor, VS Code)' },
  { value: 'device_code', label: 'Device grant', desc: 'CLI tools (Claude Code, terminal agents)' },
]

const STEPS = [
  { id: 'identity', label: 'Identity' },
  { id: 'auth', label: 'Auth method' },
  { id: 'permissions', label: 'Permissions' },
  { id: 'review', label: 'Review' },
]

export default function Agents() {
  const queryClient = useQueryClient()
  const agents = useQuery({ queryKey: ['agents'], queryFn: listAgents })
  const [showRegister, setShowRegister] = useState(false)
  const [expanded, setExpanded] = useState<string | null>(null)
  const [search, setSearch] = useState('')
  const [confirming, setConfirming] = useState<string | null>(null)
  const [issued, setIssued] = useState<{ clientId: string; secret: string } | null>(null)
  const [showSecret, setShowSecret] = useState(false)

  const remove = useMutation({
    mutationFn: (id: string) => deleteAgent(id, agents.data?.find(agent => agent.client_id === id)?.revision),
    onSuccess: (_data, id) => { if (issued?.clientId === id) setIssued(null); setConfirming(null); queryClient.invalidateQueries({ queryKey: ['agents'] }) },
  })

  const filteredAgents = agents.data?.filter(agent =>
    agent.client_id?.toLowerCase().includes(search.toLowerCase()) ||
    agent.display_name?.toLowerCase().includes(search.toLowerCase())
  ) || []
  const selectedAgent = expanded ? agents.data?.find(agent => agent.client_id === expanded) : undefined

  return (
    <Page>
      <PageHeader
        title="Agents"
        description="OAuth clients registered with AIPlex: the agents, IDE integrations and CLI tools that can call it."
        actions={
          <Button
            variant={showRegister ? 'secondary' : 'primary'}
            onClick={() => setShowRegister(!showRegister)}
            disabledReason={issued !== null && !showRegister ? 'Dismiss the issued credential first.' : undefined}
          >
            {showRegister ? 'Cancel' : 'Register agent'}
          </Button>
        }
      />

      {showRegister && (
        <RegisterAgentForm
          onSuccess={(agent) => {
            if (agent.client_secret) { setIssued({ clientId: agent.client_id, secret: agent.client_secret }); setShowSecret(false); delete agent.client_secret }
            setShowRegister(false)
            queryClient.invalidateQueries({ queryKey: ['agents'] })
          }}
        />
      )}

      {issued && (
        <Panel as="section">
          <Section
            title={`Credential issued for ${issued.clientId}`}
            description="Store this client secret in your approved secret manager now. It is returned once and cannot be retrieved from the client list."
          >
            <Field label="Issued client secret">
              {(c) => <input {...c} type={showSecret ? 'text' : 'password'} readOnly value={issued.secret} className={inputClass + ' font-mono text-xs'} />}
            </Field>
            <div className="flex gap-2">
              <Button onClick={() => setShowSecret(!showSecret)}>{showSecret ? 'Hide secret' : 'Show secret'}</Button>
              <Button onClick={() => { setIssued(null); setShowSecret(false) }}>Dismiss credential</Button>
            </div>
          </Section>
        </Panel>
      )}

      <Section title="Registered agents">
        {(agents.data?.length ?? 0) > 0 && (
          <SearchField label="Search agents" placeholder="Name or client ID" value={search} onChange={setSearch} />
        )}

        {agents.isLoading && <Loading label="Loading registered OAuth clients" />}
        {agents.error && <LoadError what="agents" error={agents.error} onRetry={() => void agents.refetch()} />}
        {!agents.isLoading && !agents.error && filteredAgents.length === 0 && (
          <EmptyState>
            {agents.data?.length === 0
              ? 'No agents registered yet. Choose Register agent to add one.'
              : `No agents match “${search}”.`}
          </EmptyState>
        )}
        {filteredAgents.length > 0 && (
          <Table caption="Registered agents">
            <thead>
              <tr>
                <Th>Name</Th>
                <Th>Auth method</Th>
                <Th>Scopes</Th>
                <Th>Status</Th>
                <Th><span className="sr-only">Actions</span></Th>
              </tr>
            </thead>
            <tbody>
              {filteredAgents.map((agent) => (
                <Fragment key={agent.client_id}>
                  <tr
                    className={'cursor-pointer hover:bg-surface' + (expanded === agent.client_id ? ' bg-surface' : '')}
                    onClick={() => setExpanded(expanded === agent.client_id ? null : agent.client_id)}
                  >
                    <Td className="font-medium">
                      <Button
                        variant="link"
                        aria-expanded={expanded === agent.client_id}
                        aria-controls={`agent-detail-${agent.client_id}`}
                        onClick={(e) => { e.stopPropagation(); setExpanded(expanded === agent.client_id ? null : agent.client_id) }}
                      >{agent.display_name || agent.client_id}</Button>
                      {agent.display_name && <div><Code>{agent.client_id}</Code></div>}
                    </Td>
                    <Td muted>{AUTH_METHODS.find(m => m.value === agent.auth_method)?.label ?? agent.auth_method}</Td>
                    <Td muted>{countOf(agent.allowed_scopes, 'scope')}</Td>
                    <Td><StatusBadge status={agent.status} /></Td>
                    <Td>
                      <Button
                        variant="danger"
                        size="sm"
                        aria-label={`Delete agent ${agent.client_id}`}
                        onClick={(e) => { e.stopPropagation(); remove.reset(); setConfirming(agent.client_id) }}
                      >
                        Delete
                      </Button>
                    </Td>
                  </tr>
                  {confirming === agent.client_id && (
                    <ConfirmAction
                      colSpan={5}
                      message={`Delete agent ${agent.client_id}? Its client credentials stop working and cannot be recovered.`}
                      confirmLabel="Confirm delete"
                      pendingLabel="Deleting…"
                      pending={remove.isPending}
                      error={remove.error ? `Could not delete agent: ${remove.error.message}` : undefined}
                      onConfirm={() => remove.mutate(agent.client_id)}
                      onCancel={() => { remove.reset(); setConfirming(null) }}
                    />
                  )}
                </Fragment>
              ))}
            </tbody>
          </Table>
        )}
      </Section>

      {selectedAgent && (
        <div id={`agent-detail-${selectedAgent.client_id}`}>
          <Section
            title={selectedAgent.display_name || selectedAgent.client_id}
            description={selectedAgent.description || undefined}
            actions={<Button onClick={() => setExpanded(null)}>Close agent</Button>}
          >
            <Panel className="space-y-6">
              <Section level={3} title="Allowed scopes">
                {selectedAgent.allowed_scopes?.length ? (
                  <div className="flex flex-wrap gap-1">
                    {selectedAgent.allowed_scopes.map(scope => <Badge key={scope}>{scope}</Badge>)}
                  </div>
                ) : (
                  <p className="text-sm text-muted">{countOf(selectedAgent.allowed_scopes, 'scope')}</p>
                )}
              </Section>
              <p className="text-xs text-muted">Registered <Time value={selectedAgent.registered_at} /></p>
              <AgentIdentities agentId={selectedAgent.client_id} />
            </Panel>
          </Section>
        </div>
      )}
    </Page>
  )
}

function RegisterAgentForm({ onSuccess }: { onSuccess: (agent: Agent) => void }) {
  const instances = useQuery({ queryKey: ['agent-scope-options'], queryFn: () => listInstances() })
  const availableScopes = [...new Set(instances.data?.flatMap((instance) => instance.scopes ?? []) ?? [])]
  const [step, setStep] = useState(1)
  const [clientId, setClientId] = useState('')
  const [displayName, setDisplayName] = useState('')
  const [description, setDescription] = useState('')
  const [authMethod, setAuthMethod] = useState('client_credentials')
  const [redirects, setRedirects] = useState('')
  const [scopes, setScopes] = useState<string[]>([])
  const [error, setError] = useState('')

  const register = useMutation({
    mutationFn: registerAgent,
    onSuccess,
    onError: (e) => setError((e as Error).message),
  })

  const grantTypes = authMethod === 'client_credentials' ? ['client_credentials'] :
                     authMethod === 'device_code' ? ['urn:ietf:params:oauth:grant-type:device_code'] :
                     ['authorization_code']
  const redirectURIs = redirects.split('\n').map((uri) => uri.trim()).filter(Boolean)

  return (
    <Panel as="section" className="space-y-5">
      <Section title="Agent registration">
        <Steps label="Registration steps" steps={STEPS} current={STEPS[step - 1].id} />
      </Section>

      {step === 1 && (
        <div className="space-y-4">
          <Field label="Client ID" hint="Unique identifier. Lowercase letters, digits and hyphens only.">
            {(c) => (
              <input
                {...c}
                value={clientId}
                onChange={e => setClientId(e.target.value.toLowerCase().replace(/[^a-z0-9-]/g, '-'))}
                className={inputClass + ' font-mono text-xs'}
                placeholder="tutor-agent"
              />
            )}
          </Field>
          <Field label="Display name">
            {(c) => <input {...c} value={displayName} onChange={e => setDisplayName(e.target.value)} className={inputClass} placeholder="Tutor Agent" />}
          </Field>
          <Field label="Description (optional)">
            {(c) => <textarea {...c} value={description} onChange={e => setDescription(e.target.value)} className={textareaClass + ' font-sans text-sm'} rows={2} placeholder="What does this agent do?" />}
          </Field>
          <Button variant="primary" disabledReason={!clientId || !displayName ? 'Enter a client ID and display name first.' : undefined} onClick={() => setStep(2)}>Next</Button>
        </div>
      )}

      {step === 2 && (
        <div className="space-y-4">
          <fieldset className="space-y-2">
            <legend className="text-sm font-medium text-fg">How will this agent authenticate?</legend>
            {AUTH_METHODS.map(m => (
              <label key={m.value} className={'flex cursor-pointer items-start gap-3 rounded-md border p-3 ' + (authMethod === m.value ? 'border-brand-600' : 'border-line')}>
                <input type="radio" name="agent-auth-method" value={m.value} checked={authMethod === m.value} onChange={() => setAuthMethod(m.value)} className={radioClass + ' mt-0.5 shrink-0'} />
                <span>
                  <span className="block text-sm font-medium text-fg">{m.label}</span>
                  <span className="block text-xs text-muted">{m.desc}</span>
                </span>
              </label>
            ))}
          </fieldset>
          {authMethod === 'authorization_code' && (
            <Field label="OAuth callback URIs" hint="The server validates callbacks before registering the authorization-code client.">
              {(c) => <textarea {...c} value={redirects} onChange={(event) => setRedirects(event.target.value)} rows={3} className={textareaClass} placeholder="One HTTPS or approved local callback URI per line" />}
            </Field>
          )}
          <div className="flex gap-2">
            <Button onClick={() => setStep(1)}>Back</Button>
            <Button variant="primary" disabledReason={authMethod === 'authorization_code' && redirectURIs.length === 0 ? 'Add at least one callback URI.' : undefined} onClick={() => setStep(3)}>Next</Button>
          </div>
        </div>
      )}

      {step === 3 && (
        <div className="space-y-4">
          <p className="text-sm text-muted">
            Set the maximum scopes this agent can request. Users can restrict these further at consent time.
            Options come from deployed instances; add exact scopes for other configured capabilities.
          </p>
          {instances.error && <Notice tone="warning" role="alert">Scope discovery unavailable: {instances.error.message}</Notice>}
          <ScopeSelector available={availableScopes} selected={scopes} onChange={setScopes} />
          <div className="flex gap-2">
            <Button onClick={() => setStep(2)}>Back</Button>
            <Button variant="primary" onClick={() => setStep(4)}>Review</Button>
          </div>
        </div>
      )}

      {step === 4 && (
        <div className="space-y-4">
          <DescriptionList items={[
            { term: 'Client ID', detail: <Code>{clientId}</Code> },
            { term: 'Name', detail: displayName },
            { term: 'Auth method', detail: AUTH_METHODS.find(m => m.value === authMethod)?.label ?? authMethod },
            {
              term: `Scopes (${scopes.length})`,
              detail: scopes.length > 0
                ? <span className="flex flex-wrap gap-1">{scopes.map(s => <Badge key={s}>{s}</Badge>)}</span>
                : <span className="text-muted">No scopes selected</span>,
            },
          ]} />

          {/* JSON preserves user-entered strings without YAML interpolation. */}
          <details className="text-sm">
            <summary className="cursor-pointer text-muted">View as JSON</summary>
            <div className="mt-2">
              <CodeBlock>{JSON.stringify({ agents: [{ client_id: clientId, display_name: displayName, description: description || undefined, auth_method: authMethod, grant_types: grantTypes, allowed_scopes: scopes, redirect_uris: authMethod === 'authorization_code' ? redirectURIs : undefined }] }, null, 2)}</CodeBlock>
            </div>
          </details>

          {error && <Notice tone="denied" role="alert">{error}</Notice>}

          <div className="flex gap-2">
            <Button onClick={() => setStep(3)}>Back</Button>
            <Button
              variant="primary"
              onClick={() => register.mutate({
                client_id: clientId,
                display_name: displayName,
                description: description || undefined,
                auth_method: authMethod,
                grant_types: grantTypes,
                allowed_scopes: scopes,
                redirect_uris: authMethod === 'authorization_code' ? redirectURIs : undefined,
              })}
              disabled={register.isPending}
            >
              {register.isPending ? 'Registering…' : 'Register agent'}
            </Button>
          </div>
        </div>
      )}
    </Panel>
  )
}
