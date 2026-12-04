import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { errorStatus } from '../api/accessPoints'
import {
  deleteUserProvider, listUserProviderPresets, listUserProviders, planUserProvider,
  type UserPlan, type UserProvider,
} from '../api/userIdentity'
import { StepList } from '../components/SetupSteps'
import UserProviderForm, { describeProviderError } from '../components/UserProviderForm'
import RefreshGroups from '../components/RefreshGroups'
import UserTokenTest from '../components/UserTokenTest'
import { Fragment } from 'react'
import { useToast } from '../components/Toast'
import { Button, Code, ConfirmAction, DescriptionList, EmptyState, Loading, Notice, Page, PageHeader, Panel, Section, StatusBadge, Table, Td, Th } from '../components/ui'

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

export default function UserIdentity() {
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
        actions={<Button variant={form ? 'secondary' : 'primary'} disabledReason={catalog ? undefined : presets.error ? 'The provider catalog could not be loaded.' : 'The provider catalog has not loaded.'} onClick={() => setForm(form ? null : { mode: 'add' })}>{form ? 'Cancel' : 'Add provider'}</Button>}
      />

      {catalog && !catalog.live_authentication && (
        <Notice tone="warning" role="status">
          Live authentication is not enabled on this server. You can configure providers and test tokens against them, but they do not yet authenticate real requests.
        </Notice>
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
                    <Td>{p.display_name ? <><span className="font-medium">{p.display_name}</span><div><Code>{p.id}</Code></div></> : <Code>{p.id}</Code>}</Td>
                    <Td>{presetName(p.preset)}</Td>
                    <Td mono className="break-all">{p.issuer}</Td>
                    <Td mono className="break-all">{p.audience}</Td>
                    <Td mono>{p.subject_claim}</Td>
                    <Td><StatusBadge status={p.disabled ? 'disabled' : 'enabled'} /></Td>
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
    </Page>
  )
}
