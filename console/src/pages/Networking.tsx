import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  approveNetworkPlan,
  executeNetworkPlan,
  listDeploymentIntents,
  listNetworkPlans,
  listNetworkProfiles,
  observeNetworkPlan,
  planDeploymentIntent,
} from '../api/networking'
import { ErrorNotice } from '../components/Forbidden'
import { useToast } from '../components/Toast'
import {
  Badge, Button, EmptyState, Loading, Page, PageHeader, Section, Table, Td, Th,
} from '../components/ui'

export default function Networking() {
  const qc = useQueryClient()
  const toast = useToast()

  const profilesQuery = useQuery({ queryKey: ['network-profiles'], queryFn: listNetworkProfiles, retry: false })
  const intentsQuery = useQuery({ queryKey: ['network-intents'], queryFn: listDeploymentIntents, retry: false })
  const plansQuery = useQuery({ queryKey: ['network-plans'], queryFn: listNetworkPlans, retry: false })

  const planMut = useMutation({
    mutationFn: (id: string) => planDeploymentIntent(id),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ['network-plans'] }); toast.success('Deployment plan generated.') },
    onError: (e) => toast.error(e instanceof Error ? e.message : 'Plan failed.'),
  })
  const approveMut = useMutation({
    mutationFn: (id: string) => approveNetworkPlan(id),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ['network-plans'] }); toast.success('Plan approved.') },
    onError: (e) => toast.error(e instanceof Error ? e.message : 'Approval failed.'),
  })
  const execMut = useMutation({
    mutationFn: (id: string) => executeNetworkPlan(id),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ['network-plans'] }); toast.success('Plan execution recorded.') },
    onError: (e) => toast.error(e instanceof Error ? e.message : 'Execution failed.'),
  })
  const obsMut = useMutation({
    mutationFn: (id: string) => observeNetworkPlan(id),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ['network-plans'] }); toast.success('Live observation updated.') },
    onError: (e) => toast.error(e instanceof Error ? e.message : 'Observation failed.'),
  })

  return (
    <Page>
      <PageHeader
        title="Networking and deployment plans"
        description="Inspect network profiles and deployment intents, and move each plan through approve, execute and observe."
      />

      <div className="grid grid-cols-1 gap-8 lg:grid-cols-2">
        <Section title="Network profiles">
          {profilesQuery.isError ? (
            <ErrorNotice error={profilesQuery.error} need="operator" what="network profiles" />
          ) : profilesQuery.isLoading ? (
            <Loading label="Loading network profiles" />
          ) : (profilesQuery.data?.length ?? 0) === 0 ? (
            <EmptyState>No network profiles are configured.</EmptyState>
          ) : (
            <Table caption="Network profiles">
              <thead>
                <tr>
                  <Th>ID</Th>
                  <Th align="right">Revision</Th>
                  <Th>Provider</Th>
                </tr>
              </thead>
              <tbody>
                {profilesQuery.data!.map((p) => {
                  const provider = (p.spec as { provider?: string }).provider
                  return (
                    <tr key={p.id}>
                      <Td mono>{p.id}</Td>
                      <Td numeric>{p.revision}</Td>
                      <Td>{provider ? <Badge>{String(provider)}</Badge> : 'unknown'}</Td>
                    </tr>
                  )
                })}
              </tbody>
            </Table>
          )}
        </Section>

        <Section title="Deployment intents">
          {intentsQuery.isError ? (
            <ErrorNotice error={intentsQuery.error} need="operator" what="deployment intents" />
          ) : intentsQuery.isLoading ? (
            <Loading label="Loading deployment intents" />
          ) : (intentsQuery.data?.length ?? 0) === 0 ? (
            <EmptyState>No deployment intents are defined for this tenant.</EmptyState>
          ) : (
            <Table caption="Deployment intents">
              <thead>
                <tr>
                  <Th>ID</Th>
                  <Th align="right">Revision</Th>
                  <Th><span className="sr-only">Actions</span></Th>
                </tr>
              </thead>
              <tbody>
                {intentsQuery.data!.map((intent) => (
                  <tr key={intent.id}>
                    <Td mono>{intent.id}</Td>
                    <Td numeric>{intent.revision}</Td>
                    <Td className="whitespace-nowrap">
                      <div className="flex justify-end">
                        <Button size="sm" variant="secondary" disabled={planMut.isPending} onClick={() => planMut.mutate(intent.id)}>Generate plan</Button>
                      </div>
                    </Td>
                  </tr>
                ))}
              </tbody>
            </Table>
          )}
        </Section>
      </div>

      <Section title="Execution plans">
        {plansQuery.isError ? (
          <ErrorNotice error={plansQuery.error} need="operator" what="network plans" />
        ) : plansQuery.isLoading ? (
          <Loading label="Loading plans" />
        ) : (plansQuery.data?.length ?? 0) === 0 ? (
          <EmptyState>No deployment plans have been generated yet. Generate one from a deployment intent above.</EmptyState>
        ) : (
          <Table caption="Execution plans">
            <thead>
              <tr>
                <Th>Plan ID</Th>
                <Th>Intent</Th>
                <Th>State</Th>
                <Th align="right">Actions</Th>
              </tr>
            </thead>
            <tbody>
              {plansQuery.data!.map((plan) => (
                <tr key={plan.id}>
                  <Td mono>{plan.id}</Td>
                  <Td mono muted>{plan.intent_id || 'unknown'}</Td>
                  <Td><Badge>{plan.state || 'unknown'}</Badge></Td>
                  <Td>
                    <div className="flex justify-end gap-4 whitespace-nowrap">
                      <Button size="sm" variant="link" onClick={() => approveMut.mutate(plan.id)}>Approve</Button>
                      <Button size="sm" variant="link" onClick={() => execMut.mutate(plan.id)}>Execute</Button>
                      <Button size="sm" variant="link" onClick={() => obsMut.mutate(plan.id)}>Observe</Button>
                    </div>
                  </Td>
                </tr>
              ))}
            </tbody>
          </Table>
        )}
      </Section>
    </Page>
  )
}
