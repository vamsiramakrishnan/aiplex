import { Fragment, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { errorStatus } from '../api/accessPoints'
import { listAgents } from '../api/client'
import {
  deleteUserProvider, listUserProviderPresets, listUserProviders, planUserProvider,
  type UserPlan, type UserProvider,
} from '../api/userIdentity'
import AgentIdentities from '../components/AgentIdentities'
import OAuthProfilesPanel from '../components/OAuthProfilesPanel'
import { StepList } from '../components/SetupSteps'
import UserProviderForm, { describeProviderError } from '../components/UserProviderForm'
import RefreshGroups from '../components/RefreshGroups'
import UserTokenTest from '../components/UserTokenTest'
import { useToast } from '../components/Toast'
import {
  Badge, Button, Code, ConfirmAction, DescriptionList, EmptyState, Field, LinkButton, Loading, Notice, Page, PageHeader, Panel, Section, StatusBadge, Table, Tabs, Td, Th, selectClass,
} from '../components/ui'

export type IdentityTab = 'providers' | 'oauth-profiles' | 'agent-federation'

function initialIdentityTab(explicit?: IdentityTab): IdentityTab {
  if (explicit) return explicit
  if (typeof window !== 'undefined') {
    const q = new URLSearchParams(window.location.search).get('tab')
    if (q === 'oauth-profiles' || q === 'agent-federation' || q === 'providers') return q
  }
  return 'providers'
}

function PlanView({ plan, onClose }: { plan: UserPlan; onClose: () => void }) {
  return (
    <Panel className="space-y-4">
      <div role="region" aria-label={`Setup plan for ${plan.provider.id}`} className="space-y-4">
        <Section
          level={3}
          title={`Setup plan: ${plan.provider.id} (${plan.vendor})`}
          actions={<Button size="sm" onClick={onClose}>Close plan</Button>}
        >
          <DescriptionList items={[
            { term: 'Issuer', detail: <Code>{plan.issuer}</Code> },
            { term: 'Audience', detail: <Code>{plan.audience}</Code> },
            { term: 'Subject claim', detail: <Code>{plan.subject_claim}</Code> },
            { term: 'Groups from', detail: <>{plan.groups_from}{plan.group_claim ? <> (<Code>{plan.group_claim}</Code>)</> : null}</> },
            { term: 'Principal pool', detail: <Code>{plan.principal_pool}</Code> },
          ]} />
        </Section>
        <Section level={3} title="In your identity provider"><StepList steps={plan.steps} numbered /></Section>
        {plan.token_snippet?.title && <Section level={3} title="Getting a token"><StepList steps={[plan.token_snippet]} /></Section>}
        {!!plan.aiplex_steps?.length && <Section level={3} title="In AIPlex"><StepList steps={plan.aiplex_steps} numbered /></Section>}
        {!!plan.notes?.length && <ul className="list-disc space-y-1 pl-5 text-sm text-muted">{plan.notes.map(n => <li key={n}>{n}</li>)}</ul>}
      </div>
    </Panel>
  )
}

function AgentFederationTab() {
  const agents = useQuery({ queryKey: ['agents'], queryFn: listAgents })
  const [selectedAgent, setSelectedAgent] = useState('')
  const activeAgent = selectedAgent || agents.data?.[0]?.client_id || ''

  return (
    <div className="space-y-4">
      <Section
        title="Agent federation bindings"
        description="Configure workload identity federation bindings (GCP, AWS, Azure, GitHub Actions, Kubernetes, OIDC) for registered agents."
        actions={<LinkButton to="/agents">Manage OAuth agents</LinkButton>}
      >
        {agents.isLoading && <Loading label="Loading registered agents…" />}
        {agents.isError && <Notice tone="denied" role="alert">Could not load agents: {(agents.error as Error).message}</Notice>}
        {agents.data && agents.data.length === 0 && (
          <EmptyState>No agents are registered yet. Register an agent on the Agents page before adding workload identity bindings.</EmptyState>
        )}
        {agents.data && agents.data.length > 0 && (
          <div className="space-y-4">
            <Field label="Registered agent" className="max-w-md">
              {(c) => (
                <select
                  {...c}
                  className={selectClass}
                  value={activeAgent}
                  onChange={(e) => setSelectedAgent(e.target.value)}
                >
                  {agents.data.map((a) => (
                    <option key={a.client_id} value={a.client_id}>
                      {a.display_name ? `${a.display_name} (${a.client_id})` : a.client_id}
                    </option>
                  ))}
                </select>
              )}
            </Field>
            {activeAgent && (
              <Panel>
                <AgentIdentities agentId={activeAgent} />
              </Panel>
            )}
          </div>
        )}
      </Section>
    </div>
  )
}

export default function UserIdentity({ initialTab }: { initialTab?: IdentityTab } = {}) {
  const [tab, setTab] = useState<IdentityTab>(() => initialIdentityTab(initialTab))
  const queryClient = useQueryClient()
  const presets = useQuery({ queryKey: ['user-provider-presets'], queryFn: listUserProviderPresets })
  const providers = useQuery({ queryKey: ['user-providers'], queryFn: listUserProviders })
  const [form, setForm] = useState<{ mode: 'add' } | { mode: 'edit'; provider: UserProvider } | null>(null)
  const [plan, setPlan] = useState<UserPlan | null>(null)
  const [testing, setTesting] = useState<string | null>(null)
  const toast = useToast()
  const [warnings, setWarnings] = useState<string[]>([])
  const [refreshing, setRefreshing] = useState<UserProvider | null>(null)
  const refresh = () => queryClient.invalidateQueries({ queryKey: ['user-providers'] })

  const planMutation = useMutation({ mutationFn: planUserProvider, onSuccess: setPlan })
  const remove = useMutation({
    mutationFn: (p: UserProvider) => deleteUserProvider(p.id, p.revision),
    onSuccess: (_d, p) => { toast.success(`Removed provider ${p.id}.`); setConfirming(null); if (plan?.provider.id === p.id) setPlan(null); void refresh() },
    onError: () => void refresh(),
  })
  const [confirming, setConfirming] = useState<string | null>(null)

  const catalog = presets.data
  const presetName = (id: string) => catalog?.presets.find(p => p.id === id)?.display_name ?? id
  const loadError = providers.error ?? presets.error
  const forbidden = errorStatus(loadError) === 403

  return (
    <Page>
      <PageHeader
        title="User identity"
        description="Trust your organization's identity provider so people sign in to AIPlex-governed models and tools with their own accounts."
        meta={
          catalog ? (
            <StatusBadge
              status={catalog.live_authentication ? 'live auth active' : 'live auth inactive'}
              tone={catalog.live_authentication ? 'ok' : 'warning'}
            />
          ) : undefined
        }
        actions={
          tab === 'providers' ? (
            <Button
              variant={form ? 'secondary' : 'primary'}
              disabledReason={catalog ? undefined : presets.error ? 'The provider catalog could not be loaded.' : 'The provider catalog has not loaded.'}
              onClick={() => setForm(form ? null : { mode: 'add' })}
            >
              {form ? 'Cancel' : 'Add provider'}
            </Button>
          ) : undefined
        }
      />

      <Tabs
        label="IdentityPlex sections"
        items={[
          { id: 'providers', label: 'User providers' },
          { id: 'oauth-profiles', label: 'OAuth profiles' },
          { id: 'agent-federation', label: 'Agent federation' },
        ]}
        value={tab}
        onChange={setTab}
      >
        {tab === 'providers' && (
          <div className="space-y-6">
            {catalog && !catalog.live_authentication && (
              <Notice tone="warning" role="status">
                Live authentication is not enabled on this server. You can configure providers and test tokens against them, but they do not yet authenticate real requests.
              </Notice>
            )}
            {catalog && catalog.live_authentication && (
              <p className="text-sm text-muted">
                Tenant live authentication status: <Badge>active</Badge> — configured, non-disabled providers authenticate live bearer tokens for this tenant.
              </p>
            )}
            {(presets.isLoading || providers.isLoading) && <Loading label="Loading user identity providers" />}
            {loadError && (
              <Notice tone="denied" role="alert">
                {forbidden ? 'You do not have access to user identity providers (administrator or deployer role required).' : `Could not load user identity providers: ${(loadError as Error).message}`}
              </Notice>
            )}
            {warnings.length > 0 && <Notice tone="warning" role="status"><ul aria-label="Warnings" className="list-disc pl-5">{warnings.map(w => <li key={w}>{w}</li>)}</ul></Notice>}

            {form && catalog && (
              <UserProviderForm
                key={form.mode === 'edit' ? `${form.provider.id}@${form.provider.revision}` : 'add'}
                presets={catalog.presets}
                existing={form.mode === 'edit' ? form.provider : undefined}
                onCancel={() => setForm(null)}
                onDone={(saved) => { setForm(null); toast.success(`Saved provider ${saved.id}.`); setWarnings(saved.warnings ?? []); void refresh() }}
              />
            )}

            {planMutation.error && <Notice tone="denied" role="alert">{describeProviderError(planMutation.error, 'Could not build the setup plan')}</Notice>}

            {providers.data && !providers.error && (
              <Section
                title="Providers"
                actions={<Button onClick={() => setTesting(testing === null ? '' : null)}>{testing === null ? 'Test a token' : 'Close token test'}</Button>}
              >
                {providers.data.length === 0 ? (
                  <EmptyState>No user identity providers yet. Add one to let people from Google Workspace, Microsoft Entra ID, Okta or any OIDC issuer sign in.</EmptyState>
                ) : (
                  <Table caption="User identity providers">
                    <thead>
                      <tr>
                        <Th>Provider</Th><Th>Preset</Th><Th>Issuer</Th><Th>Audience</Th><Th>Subject claim</Th><Th>State</Th><Th><span className="sr-only">Actions</span></Th>
                      </tr>
                    </thead>
                    <tbody>
                      {providers.data.map(p => (
                        <Fragment key={p.id}>
                          <tr>
                            <Td>{p.display_name ? <><span className="font-medium">{p.display_name}</span><div><Code nowrap>{p.id}</Code></div></> : <Code nowrap>{p.id}</Code>}</Td>
                            <Td>{presetName(p.preset)}</Td>
                            <Td mono wrap>{p.issuer}</Td>
                            <Td mono wrap>{p.audience}</Td>
                            <Td mono>{p.subject_claim}</Td>
                            <Td>
                              <div className="space-y-1">
                                <div className="flex flex-wrap items-center gap-1.5">
                                  <StatusBadge status={p.disabled ? 'disabled' : 'enabled'} />
                                  {p.shadowed_by && (
                                    <StatusBadge status="shadowed" tone="warning" />
                                  )}
                                </div>
                                {p.shadowed_by && (
                                  <p className="text-xs text-muted">
                                    Shadowed by static identity source (<Code nowrap>{p.shadowed_by.issuer}</Code>, pool <Code nowrap>{p.shadowed_by.pool_id}</Code>). Static source takes precedence on live tokens.
                                  </p>
                                )}
                              </div>
                            </Td>
                            <Td>
                              <div className="flex flex-wrap items-center gap-2">
                                <Button size="sm" aria-label={`Edit provider ${p.id}`} onClick={() => setForm({ mode: 'edit', provider: p })}>Edit</Button>
                                <Button size="sm" aria-label={`Show setup plan for ${p.id}`} onClick={() => planMutation.mutate(p.id)}>Plan</Button>
                                {p.directory && <Button size="sm" aria-label={`Refresh groups for a user of ${p.id}`} onClick={() => setRefreshing(p)}>Refresh groups</Button>}
                                <Button size="sm" aria-label={`Test a token against ${p.id}`} onClick={() => setTesting(p.id)}>Test</Button>
                                <Button variant="danger" size="sm" aria-label={`Remove provider ${p.id}`} onClick={() => { remove.reset(); setConfirming(p.id) }}>Remove</Button>
                              </div>
                            </Td>
                          </tr>
                          {confirming === p.id && (
                            <ConfirmAction
                              colSpan={7}
                              message={`Remove provider ${p.id}? Users from this provider can no longer sign in.`}
                              confirmLabel="Confirm remove"
                              pendingLabel="Removing…"
                              pending={remove.isPending}
                              error={remove.error ? describeProviderError(remove.error, 'Could not remove provider') : undefined}
                              onConfirm={() => remove.mutate(p)}
                              onCancel={() => { remove.reset(); setConfirming(null) }}
                            />
                          )}
                        </Fragment>
                      ))}
                    </tbody>
                  </Table>
                )}
              </Section>
            )}

            {refreshing && <RefreshGroups provider={refreshing} onClose={() => setRefreshing(null)} />}
            {plan && <PlanView plan={plan} onClose={() => setPlan(null)} />}
            {providers.data && !providers.error && testing !== null && <UserTokenTest providers={providers.data} initialProvider={testing} />}
          </div>
        )}

        {tab === 'oauth-profiles' && <OAuthProfilesPanel />}
        {tab === 'agent-federation' && <AgentFederationTab />}
      </Tabs>
    </Page>
  )
}
