import { Fragment, useRef, useState } from 'react'
import { metaOf } from '../moduleMeta'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { authenticatedRequest } from '../api/client'
import ClientDestinationsPanel from '../components/ClientDestinationsPanel'
import { Button, Code, CodeBlock, ConfirmAction, CopyButton, EmptyState, Field, LoadError, Loading, Notice, Page, PageHeader, Panel, Section, Table, Tabs, Td, Th, textareaClass } from '../components/ui'

interface Profile { id: string; name: string; surface: string; modes: string[]; protocols: string[] }
interface Registration { id: string; profile_id: string; mode: string; protocol: string; principal_binding: string; [key: string]: unknown }
interface Record { id: string; revision: number; spec: Registration }
interface Plan { support_status: string; commands?: string[][]; version_requirements?: string[]; artifacts: { target: string; format: string; merge_strategy: string; content: string }[]; services: { host: string; purpose: string; required: boolean }[]; credential_bindings?: { reference: string; environment: string }[]; warnings: string[] }
const starter: Registration = { id: 'developer', profile_id: 'codex', mode: 'direct', protocol: 'openai-responses', principal_binding: 'replace-with-canonical-principal', project_id: 'your-project', location: 'global', model_id: 'replace-with-enabled-model-id', auth_mode: 'adc' }
const base = '/api/v1/clients'
const idPattern = /^[a-z][a-z0-9-]{0,62}$/

// registrationFromProfile builds a starting registration from the profile the API returned. It takes the
// first gateway mode (direct mode needs Google Cloud project data the page does not have), pairs it with
// the protocol that matches it (the claude-apps protocol belongs only to claude-apps-gateway), and fills
// every key the server requires for that mode (pkg/clientplex, Registration.Validate). Values the operator
// must decide are placeholders starting with "replace-" or "REPLACE_", so saving fails until they are replaced.
function registrationFromProfile(profile: Profile): Registration {
  const mode = profile.modes.find((m) => m !== 'direct') ?? profile.modes[0] ?? ''
  const protocol = profile.protocols.find((p) => (p === 'claude-apps') === (mode === 'claude-apps-gateway')) ?? profile.protocols[0] ?? ''
  const id = idPattern.test(`developer-${profile.id}`) ? `developer-${profile.id}` : 'developer'
  const registration: Registration = { id, profile_id: profile.id, mode, protocol, principal_binding: 'replace-with-canonical-principal', auth_mode: '' }
  if (mode === 'direct') {
    Object.assign(registration, { project_id: 'replace-with-project-id', location: 'replace-with-location', auth_mode: 'adc' })
  } else {
    Object.assign(registration, { destination_ref: 'replace-with-destination-id' })
    if (mode === 'claude-apps-gateway') {
      registration.auth_mode = 'oidc'
    } else {
      Object.assign(registration, { auth_mode: 'gateway-key', credential_env: 'REPLACE_WITH_ENV_VAR', credential_ref: 'replace-with-credential-ref' })
    }
  }
  return registration
}

export default function ClientPlex() {
  const cache = useQueryClient()
  const profiles = useQuery({ queryKey: ['clientplex-profiles'], queryFn: () => authenticatedRequest<Profile[]>(`${base}/profiles`) })
  const registrations = useQuery({ queryKey: ['clientplex-registrations'], queryFn: () => authenticatedRequest<Record[]>(`${base}/registrations`) })
  const [editor, setEditor] = useState(JSON.stringify(starter, null, 2))
  const [revision, setRevision] = useState(0)
  const [selected, setSelected] = useState('')
  const [plan, setPlan] = useState<Plan | null>(null)
  // Save acknowledgements belong to an editor session; deletes also depend on its text.
  const editorSession = useRef(0)
  const draftGeneration = useRef(0)
  const planGeneration = useRef(0)
  const clearPlan = () => { planGeneration.current++; setPlan(null) }
  const updateEditor = (text: string) => {
    draftGeneration.current++
    setEditor(text); clearPlan()
  }
  const changeEditor = (text: string, id: string, expected: number) => {
    editorSession.current++
    setSelected(id); setRevision(expected); updateEditor(text)
  }
  const save = useMutation({
    mutationFn: async ({ editor, revision, selected, session }: { editor: string; revision: number; selected: string; session: number }) => {
      const spec = JSON.parse(editor) as Registration
      if (!idPattern.test(spec.id)) throw new Error('A valid registration ID is required')
      // The server accepts placeholder values, so the page refuses to save them.
      const placeholders = Object.entries(spec).filter(([, value]) => typeof value === 'string' && /^(replace-|REPLACE_)/.test(value)).map(([key]) => key)
      if (placeholders.length) throw new Error(`Replace the placeholder values before saving: ${placeholders.join(', ')}`)
      if (revision > 0 && spec.id !== selected) throw new Error('Start a new registration to change the ID')
      const record = await authenticatedRequest<Record>(`${base}/registrations/${encodeURIComponent(spec.id)}`, { method: 'PUT', headers: revision ? { 'If-Match': `"${revision}"` } : {}, body: JSON.stringify(spec) })
      return { record, session }
    },
    onSuccess: ({ record, session }) => {
      cache.invalidateQueries({ queryKey: ['clientplex-registrations'] })
      if (session !== editorSession.current) return
      setSelected(record.id); setRevision(record.revision); clearPlan()
    },
  })
  const render = useMutation({
    mutationFn: async ({ id, generation }: { id: string; generation: number }) => {
      const plan = await authenticatedRequest<Plan>(`${base}/registrations/${encodeURIComponent(id)}/plan`, { method: 'POST' })
      return { generation, plan }
    },
    onSuccess: ({ generation, plan }) => { if (generation === planGeneration.current) setPlan(plan) },
  })
  const requestPlan = (id: string) => {
    const generation = ++planGeneration.current
    setPlan(null)
    render.mutate({ id, generation })
  }
  const remove = useMutation({
    mutationFn: ({ record }: { record: Record; generation: number }) => authenticatedRequest<void>(`${base}/registrations/${encodeURIComponent(record.id)}`, { method: 'DELETE', headers: { 'If-Match': `"${record.revision}"` } }),
    onSuccess: (_result, { record, generation }) => {
      cache.invalidateQueries({ queryKey: ['clientplex-registrations'] })
      clearPlan()
      if (generation === draftGeneration.current && selected === record.id) changeEditor(JSON.stringify(starter, null, 2), '', 0)
    },
  })
  // A profile prefills a new registration from the fields the API returned for it: its ID, its first mode and protocol.
  const prefill = (profile: Profile) => changeEditor(JSON.stringify(registrationFromProfile(profile), null, 2), '', 0)
  const [confirming, setConfirming] = useState<string | null>(null)
  const tableError = render.error ?? remove.error
  const [tab, setTab] = useState<'registrations' | 'destinations'>('registrations')
  const startOver = () => changeEditor(JSON.stringify(starter, null, 2), '', 0)
  return (
    <Page>
      <PageHeader
        module="clientplex"
        title="ClientPlex"
        description={metaOf('clientplex').description}
      />

      <Tabs
        label="ClientPlex views"
        value={tab}
        onChange={setTab}
        items={[
          { id: 'registrations', label: 'Registrations' },
          { id: 'destinations', label: 'Destinations' },
        ]}
      >
        {tab === 'destinations' ? <ClientDestinationsPanel /> : (
          <div className="space-y-6">

      <Section title="Supported profiles" description="A profile describes a client and the modes and wire protocols it supports. Use one to prefill a registration.">
        {profiles.isPending && <Loading label="Loading profiles" />}
        {profiles.isError && <LoadError what="profiles" error={profiles.error} onRetry={() => { void profiles.refetch() }} />}
        {profiles.data?.length === 0 && <EmptyState>The API returned no client profiles.</EmptyState>}
        {!!profiles.data?.length && (
          <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
            {profiles.data.map((profile) => (
              <Panel key={profile.id} className="space-y-2">
                <p className="font-medium text-fg">{profile.name}</p>
                <p className="text-sm text-muted">{profile.surface} · {profile.modes.join(', ')}</p>
                <div className="flex flex-wrap gap-1">{profile.protocols.map((protocol) => <Code key={protocol}>{protocol}</Code>)}</div>
                <Button
                  size="sm"
                  disabledReason={!profile.modes.length || !profile.protocols.length ? 'This profile lists no modes or no wire protocols, so it cannot prefill a registration.' : undefined}
                  onClick={() => prefill(profile)}
                >
                  Use profile
                </Button>
              </Panel>
            ))}
          </div>
        )}
      </Section>

      <Section title="Registrations" description="A registration binds a client profile to a principal and a destination.">
        {registrations.isPending && <Loading label="Loading registrations" />}
        {registrations.isError && <LoadError what="registrations" error={registrations.error} onRetry={() => { void registrations.refetch() }} />}
        {tableError && <Notice tone="denied" role="alert">{tableError.message}</Notice>}
        {registrations.data?.length === 0 && <EmptyState>No registrations yet. Use a profile above or start a new registration below.</EmptyState>}
        {!!registrations.data?.length && (
          <Table caption="Registrations">
            <thead>
              <tr><Th>ID</Th><Th>Profile</Th><Th>Mode</Th><Th align="right">Revision</Th><Th><span className="sr-only">Actions</span></Th></tr>
            </thead>
            <tbody>
              {registrations.data.map((record) => (
                <Fragment key={record.id}>
                  <tr>
                    <Td mono>{record.id}</Td>
                    <Td>{record.spec.profile_id}</Td>
                    <Td>{record.spec.mode}</Td>
                    <Td numeric>{record.revision}</Td>
                    <Td>
                      <div className="flex gap-2">
                        <Button size="sm" aria-label={`Edit ${record.id}`} onClick={() => changeEditor(JSON.stringify(record.spec, null, 2), record.id, record.revision)}>Edit</Button>
                        <Button size="sm" aria-label={`Plan ${record.id}`} onClick={() => requestPlan(record.id)}>Plan</Button>
                        <Button size="sm" variant="danger" aria-label={`Delete ${record.id}`} onClick={() => setConfirming(record.id)} disabled={remove.isPending}>Delete</Button>
                      </div>
                    </Td>
                  </tr>
                  {confirming === record.id && (
                    <ConfirmAction
                      colSpan={5}
                      message={<>Delete registration <strong>{record.id}</strong>? Its saved settings are removed. This cannot be undone.</>}
                      pending={remove.isPending}
                      onConfirm={() => { remove.mutate({ record, generation: draftGeneration.current }); setConfirming(null) }}
                      onCancel={() => setConfirming(null)}
                    />
                  )}
                </Fragment>
              ))}
            </tbody>
          </Table>
        )}
      </Section>

      <Section title={revision ? `Edit registration ${selected}, revision ${revision}` : 'New registration'}>
        <Panel className="max-w-3xl space-y-3">
          <Field label="Registration JSON" hint="Use credential references and environment-variable names. Do not paste tokens or keys.">
            {(control) => <textarea {...control} className={textareaClass} rows={16} value={editor} onChange={(event) => updateEditor(event.target.value)} />}
          </Field>
          {save.error && <Notice tone="denied" role="alert">{save.error.message}</Notice>}
          <div className="flex gap-2">
            <Button variant="primary" disabled={save.isPending} onClick={() => save.mutate({ editor, revision, selected, session: editorSession.current })}>{save.isPending ? 'Saving…' : 'Save registration'}</Button>
            <Button onClick={startOver}>Start over</Button>
          </div>
        </Panel>
      </Section>

      {plan && (
        <Section title="Connection plan" description={`Support status: ${plan.support_status}`}>
          {plan.version_requirements?.map((requirement) => <p key={requirement} className="text-sm text-fg">{requirement}</p>)}
          {plan.commands?.map((command) => <CodeBlock key={command.join(' ')} label="Command" copyText={command.join(' ')} copyLabel="command">{command.join(' ')}</CodeBlock>)}
          {plan.warnings.length > 0 && (
            <Notice tone="warning" role="note">
              <p className="font-medium">Before you use this plan</p>
              <ul className="ml-5 list-disc">{plan.warnings.map((warning) => <li key={warning}>{warning}</li>)}</ul>
            </Notice>
          )}
          {plan.credential_bindings?.map((binding) => <p key={binding.environment} className="text-sm text-fg">Credential reference <Code>{binding.reference}</Code> → environment <Code>{binding.environment}</Code></p>)}
          {plan.artifacts.map((artifact) => (
            <Section key={artifact.target} level={3} title={artifact.target} description={`${artifact.format} · ${artifact.merge_strategy}`}
              actions={<CopyButton text={artifact.content} label={artifact.target} />}>
              <CodeBlock label={artifact.target}>{artifact.content}</CodeBlock>
            </Section>
          ))}
          {plan.services.length > 0 && (
            <Table caption="Hosts this client contacts">
              <thead><tr><Th>Host</Th><Th>Purpose</Th><Th>Required</Th></tr></thead>
              <tbody>
                {plan.services.map((service) => (
                  <tr key={`${service.host}:${service.purpose}`}>
                    <Td mono wrap>{service.host}</Td>
                    <Td>{service.purpose}</Td>
                    <Td>{service.required ? 'Yes' : 'When configured'}</Td>
                  </tr>
                ))}
              </tbody>
            </Table>
          )}
        </Section>
      )}
          </div>
        )}
      </Tabs>
    </Page>
  )
}
