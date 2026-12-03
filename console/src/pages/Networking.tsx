import { useQuery } from '@tanstack/react-query'
import {
  listDeploymentIntents,
  listNetworkPlans,
  listNetworkProfiles,
  type ResourceItem,
} from '../api/networking'
import { ErrorNotice, isForbidden } from '../components/Forbidden'
import ShortId from '../components/ShortId'
import {
  Badge, Code, CodeBlock, EmptyState, LoadError, Loading, Page, PageHeader, Section, Table, Td, Th,
} from '../components/ui'

/** What GET /network/plans returns: a stored record whose spec holds the plan and the intent it came from. */
interface SavedPlan {
  intent_id?: string
  plan?: { state?: string }
}
interface Profile {
  kind?: string
}

const asRecords = <T,>(rows: unknown): ResourceItem<T>[] => rows as ResourceItem<T>[]

const PLAN_STEPS = `aiplex resources plan deployment-intent <id> --idempotency-key <key>
aiplex infra approve <plan-id> --digest <digest> --reason <text>
aiplex infra execute <plan-id> --digest <digest> --approval <approval-id>
aiplex infra observe <plan-id> --idempotency-key <key>`

function Failed({ what, query }: { what: string; query: { error: unknown; refetch: () => unknown } }) {
  return isForbidden(query.error)
    ? <ErrorNotice error={query.error} need="operator" what={what} />
    : <LoadError what={what} error={query.error} onRetry={() => void query.refetch()} />
}

export default function Networking() {
  const profilesQuery = useQuery({ queryKey: ['network-profiles'], queryFn: listNetworkProfiles, retry: false })
  const intentsQuery = useQuery({ queryKey: ['network-intents'], queryFn: listDeploymentIntents, retry: false })
  const plansQuery = useQuery({ queryKey: ['network-plans'], queryFn: listNetworkPlans, retry: false })

  const profiles = profilesQuery.data ? asRecords<Profile>(profilesQuery.data) : undefined
  const plans = plansQuery.data ? asRecords<SavedPlan>(plansQuery.data) : undefined

  return (
    <Page>
      <PageHeader
        title="Networking and deployment plans"
        description="Network profiles, deployment intents and the plans made from them; plans are approved and run with aiplex infra."
      />

      <div className="grid grid-cols-1 gap-8 lg:grid-cols-2">
        <Section title="Network profiles">
          {profilesQuery.isError ? (
            <Failed what="network profiles" query={profilesQuery} />
          ) : !profiles ? (
            <Loading label="Loading network profiles" />
          ) : profiles.length === 0 ? (
            <EmptyState>No network profiles. Create one with <Code>aiplex resources apply network-profile {'<id>'} -f {'<file>'}</Code>.</EmptyState>
          ) : (
            <Table caption="Network profiles">
              <thead>
                <tr>
                  <Th>ID</Th>
                  <Th align="right">Revision</Th>
                  <Th>Kind</Th>
                </tr>
              </thead>
              <tbody>
                {profiles.map((p) => (
                  <tr key={p.id}>
                    <Td mono>{p.id}</Td>
                    <Td numeric>{p.revision}</Td>
                    <Td>{p.spec?.kind ? <Badge>{p.spec.kind}</Badge> : 'unknown'}</Td>
                  </tr>
                ))}
              </tbody>
            </Table>
          )}
        </Section>

        <Section title="Deployment intents">
          {intentsQuery.isError ? (
            <Failed what="deployment intents" query={intentsQuery} />
          ) : !intentsQuery.data ? (
            <Loading label="Loading deployment intents" />
          ) : intentsQuery.data.length === 0 ? (
            <EmptyState>No deployment intents. Create one with <Code>aiplex resources apply deployment-intent {'<id>'} -f {'<file>'}</Code>.</EmptyState>
          ) : (
            <Table caption="Deployment intents">
              <thead>
                <tr>
                  <Th>ID</Th>
                  <Th align="right">Revision</Th>
                </tr>
              </thead>
              <tbody>
                {intentsQuery.data.map((intent) => (
                  <tr key={intent.id}>
                    <Td mono>{intent.id}</Td>
                    <Td numeric>{intent.revision}</Td>
                  </tr>
                ))}
              </tbody>
            </Table>
          )}
        </Section>
      </div>

      <Section title="Execution plans" description="Each step needs the plan's digest and an idempotency key or approval, so the steps run from the CLI.">
        <CodeBlock copyText={PLAN_STEPS} copyLabel="plan steps" label="Plan commands">{PLAN_STEPS}</CodeBlock>
        {plansQuery.isError ? (
          <Failed what="network plans" query={plansQuery} />
        ) : !plans ? (
          <Loading label="Loading plans" />
        ) : plans.length === 0 ? (
          <EmptyState>No plans. Make one with <Code>aiplex resources plan deployment-intent {'<id>'} --idempotency-key {'<key>'}</Code>.</EmptyState>
        ) : (
          <Table caption="Execution plans">
            <thead>
              <tr>
                <Th>Plan ID</Th>
                <Th>Intent</Th>
                <Th>State</Th>
              </tr>
            </thead>
            <tbody>
              {plans.map((plan) => (
                <tr key={plan.id}>
                  <Td mono><ShortId value={plan.id} /></Td>
                  <Td mono muted>{plan.spec?.intent_id || 'unknown'}</Td>
                  <Td><Badge>{plan.spec?.plan?.state || 'unknown'}</Badge></Td>
                </tr>
              ))}
            </tbody>
          </Table>
        )}
      </Section>
    </Page>
  )
}
