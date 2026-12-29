import { useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { fixCommands, getQuotaDeploymentPlan, getSetupChecks, quotaFileFromPlan, type QuotaDeploymentPlan, type SetupCheck } from '../api/setup'
import { ErrorPanel } from '../components/UsageError'
import { downloadText } from '../lib/download'
import { Button, Code, DescriptionList, EmptyState, Field, Loading, Notice, Page, PageHeader, Panel, ReloadButton, Section, Stat, Table, Td, Th, inputClass } from '../components/ui'

const GROUPS: readonly { severity: string; title: string; description: string }[] = [
  { severity: 'error', title: 'Errors', description: 'Calls are refused, or a setting silently grants or enforces nothing.' },
  { severity: 'warning', title: 'Warnings', description: 'What is recorded or enforced differs from what the configuration suggests.' },
  { severity: 'info', title: 'Information', description: 'What the checks could not verify. Nothing is guessed.' },
]
const KNOWN = new Set(GROUPS.map((g) => g.severity))
const MERGE_COMMAND = 'aiplex quota deployment-file --from <current quota file> --out quota.json'

function Finding({ check }: { check: SetupCheck }) {
  const commands = fixCommands(check.fix)
  const name = check.subject ? `${check.code} ${check.subject}` : check.code
  return <li>
    <Panel className="space-y-2">
      <p className="flex flex-wrap items-center gap-2"><Code nowrap>{check.code}</Code>{check.subject && <span className="text-xs text-muted">{check.subject}</span>}</p>
      <p className="text-sm text-fg">{check.message}</p>
      {check.fix ? <p className="text-sm text-muted">Fix: {check.fix}</p> : <p className="text-sm text-muted">No fix is needed.</p>}
      {commands.length > 0 && <ul className="space-y-1.5">
        {commands.map((cmd, i) => <li key={i}><Code copyText={cmd} copyLabel={`command ${i + 1} for ${name}`}>{cmd}</Code></li>)}
      </ul>}
    </Panel>
  </li>
}

function Findings() {
  const query = useQuery({ queryKey: ['setup-checks'], queryFn: getSetupChecks, retry: false })
  const report = query.data
  const checks = report?.checks ?? []
  const groups = [
    ...GROUPS.map((g) => ({ ...g, checks: checks.filter((c) => c.severity === g.severity) })),
    { severity: 'other', title: 'Other findings', description: 'Findings of a severity this Console does not know.', checks: checks.filter((c) => !KNOWN.has(c.severity)) },
  ].filter((g) => g.checks.length > 0)
  return <Section title="Findings"
    description="The checks read saved configuration and the deployment's identity settings. They do not call providers, verify that a price is correct, or prove that a group exists in the identity provider."
    actions={<ReloadButton label="Run checks again" fetching={query.isFetching} onClick={() => void query.refetch()} />}>
    {query.isPending ? <Loading label="Running setup checks…" />
      : query.isError ? <ErrorPanel error={query.error} what="the setup checks" onRetry={() => void query.refetch()} />
      : <div className="space-y-6">
        {query.isRefetchError && <Notice tone="warning" role="alert">The checks could not be run again; the findings below may be out of date.</Notice>}
        <div className="grid gap-3 sm:grid-cols-3">
          <Stat label="Errors" value={report!.errors} />
          <Stat label="Warnings" value={report!.warnings} />
          <Stat label="Information" value={checks.filter((c) => c.severity === 'info').length} />
        </div>
        {checks.length === 0
          ? <EmptyState>The checks found no setup mistakes in the saved configuration of this tenant.</EmptyState>
          : groups.map((g) => <Section key={g.severity} level={3} title={`${g.title} (${g.checks.length})`} description={g.description}>
            <ul className="space-y-3">{g.checks.map((c, i) => <Finding key={`${c.code}-${c.subject ?? ''}-${i}`} check={c} />)}</ul>
          </Section>)}
      </div>}
  </Section>
}

type Rendered = { plan: QuotaDeploymentPlan; downloaded: boolean; problem?: string }

function QuotaFile() {
  const [concurrency, setConcurrency] = useState('')
  const [result, setResult] = useState<Rendered | null>(null)
  const trimmed = concurrency.trim()
  const concurrencyError = trimmed && (!/^\d+$/.test(trimmed) || Number(trimmed) < 1 || Number(trimmed) > 100000) ? 'Enter a whole number from 1 to 100000, or leave it blank.' : undefined
  const render = useMutation({
    mutationFn: () => getQuotaDeploymentPlan(trimmed ? Number(trimmed) : undefined),
    onMutate: () => setResult(null),
    onSuccess: (plan) => {
      if (!plan.validation.valid) { setResult({ plan, downloaded: false }); return }
      try {
        setResult({ plan, downloaded: downloadText(quotaFileFromPlan(plan), 'quota.json') })
      } catch (err) {
        setResult({ plan, downloaded: false, problem: err instanceof Error ? err.message : String(err) })
      }
    },
  })
  const plan = result?.plan
  const ref = plan?.validation.reference
  return <Section title="Quota file"
    description="The file every replica mounts as AIPLEX_QUOTA_FILE: the next policy revision, a request-count binding for every operation of the saved model surfaces, tool connections and agent connections, and price books from the saved model prices. Downloading it activates nothing.">
    <Panel className="space-y-4">
      <Field label="Concurrent calls across the tenant in a first policy" hint="Used only when this tenant has no active quota policy. Leave it blank for 64." error={concurrencyError} announceError={false}>
        {(c) => <input {...c} className={inputClass + ' sm:max-w-xs'} inputMode="numeric" value={concurrency} onChange={(e) => setConcurrency(e.target.value)} />}
      </Field>
      <div className="flex flex-wrap items-center gap-3">
        <Button variant="primary" disabled={render.isPending} disabledReason={concurrencyError ? 'Correct the concurrency first.' : undefined} onClick={() => render.mutate()}>{render.isPending ? 'Rendering quota file…' : 'Download quota file'}</Button>
      </div>
      <p className="text-sm text-muted">The file holds only this tenant. To keep the other tenants and sections of an existing quota file, merge the plan into it with the CLI:</p>
      <Code copyText={MERGE_COMMAND} copyLabel="merge command">{MERGE_COMMAND}</Code>
    </Panel>
    {render.isError && <ErrorPanel error={render.error} what="the quota deployment plan" />}
    {result && plan && <div className="space-y-4">
      {!plan.validation.valid
        ? <Notice tone="denied" role="alert">The planned quota deployment does not validate ({plan.validation.validator || 'unknown validator'}): {plan.validation.error || 'no reason given'}. Nothing was downloaded.</Notice>
        : result.problem
          ? <Notice tone="denied" role="alert">Could not write the quota file: {result.problem}. Nothing was downloaded.</Notice>
          : result.downloaded
            ? <Notice tone="ok" role="status">Downloaded quota.json. It validates ({plan.validation.validator}){ref ? <>: policy <Code nowrap>{ref.id}</Code> revision {String(ref.revision)}</> : ''}. Mount it as AIPLEX_QUOTA_FILE on every replica, with quotaplex in AIPLEX_MODULES, and restart them.</Notice>
            : <Notice tone="warning" role="alert">This browser cannot save files from the Console. Use the CLI command above, leaving out --from for a first file.</Notice>}
      <DescriptionList items={[
        { term: 'Tenant', detail: <Code nowrap>{plan.tenant_id}</Code> },
        { term: 'Validation', detail: plan.validation.valid ? `valid (${plan.validation.validator})` : `invalid (${plan.validation.validator || 'unknown validator'})` },
        ...(ref ? [{ term: 'Policy', detail: <>{ref.id} revision {String(ref.revision)} <Code>{ref.digest}</Code></> }] : []),
        { term: 'Bindings', detail: `${plan.generated} generated, ${plan.kept} kept, ${plan.dropped.length} dropped for removed resources` },
        ...(plan.dropped.length ? [{ term: 'Dropped bindings', detail: plan.dropped.join(', ') }] : []),
        { term: 'Price books', detail: `${plan.price_books.length} from saved model prices` },
      ]} />
      {plan.warnings.length > 0 && <Notice tone="warning" role="note"><p className="font-medium">Warnings</p><ul className="mt-1 list-disc pl-5">{plan.warnings.map((w) => <li key={w}>{w}</li>)}</ul></Notice>}
      <Section level={3} title="Unpriced models" description="Models the price books cannot price exactly. Their cost stays unknown, and a cost budget that applies refuses their calls unless it allows unknown cost.">
        {plan.unpriced.length === 0
          ? <EmptyState>The price books price every bound model.</EmptyState>
          : <Table caption="Unpriced models">
            <thead><tr><Th>Resource</Th><Th>Model</Th><Th>Reason</Th></tr></thead>
            <tbody>{plan.unpriced.map((u, i) => <tr key={`${u.resource}-${u.model}-${i}`}><Td mono>{u.resource}</Td><Td mono>{u.model}</Td><Td>{u.reason}</Td></tr>)}</tbody>
          </Table>}
      </Section>
    </div>}
  </Section>
}

export default function Setup() {
  return <Page>
    <PageHeader title="Setup" description="Setup mistakes in this tenant that fail silently, each with the command that fixes it." />
    <Findings />
    <QuotaFile />
  </Page>
}
