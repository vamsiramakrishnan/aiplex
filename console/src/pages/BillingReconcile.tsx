import { useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import * as billing from '../api/billing'
import { BillingConfigStatus } from '../components/PriceSync'
import { ErrorPanel } from '../components/UsageError'
import { Code, EmptyState, Field, FilterBar, Loading, Notice, Page, PageHeader, Section, StatusBadge, Table, Td, Th, inputClass, selectClass, type Tone } from '../components/ui'

const SINCE = [
  { id: '24h', label: 'Last 24 hours' },
  { id: '72h', label: 'Last 3 days' },
  { id: '7d', label: 'Last 7 days' },
  { id: '30d', label: 'Last 30 days' },
] as const

const STATUS: Record<string, { label: string; tone: Tone }> = {
  ok: { label: 'ok', tone: 'ok' },
  outside_tolerance: { label: 'outside tolerance', tone: 'denied' },
  unverified: { label: 'unverified', tone: 'warning' },
  currency_mismatch: { label: 'currency mismatch', tone: 'denied' },
  incomplete: { label: 'incomplete', tone: 'unknown' },
}

const zero = (amount: string) => /^-?0*(\.0*)?$/.test(amount.trim())
export const UNKNOWN = 'unknown'

/** AIPlex's cost of a row: unknown when every record's cost is unknown, a lower bound when some are. */
export function aiplexCostText(cost: string, unknownRecords: billing.ReconcileRow['aiplex_unknown_cost_records']): string {
  if (!billing.positive(unknownRecords)) return cost
  return zero(cost) ? UNKNOWN : `at least ${cost}`
}
/** A difference is unknown while AIPlex's side is a lower bound, or when the two sides are in different currencies. */
export function differenceText(row: Pick<billing.ReconcileRow, 'difference' | 'aiplex_unknown_cost_records' | 'status'>): string {
  if (billing.positive(row.aiplex_unknown_cost_records) || row.status === 'currency_mismatch') return UNKNOWN
  return row.difference
}
const billedText = (row: billing.ReconcileRow) => (billing.positive(row.line_items) || !zero(row.billed) ? row.billed : 'no export rows')
const validTolerance = (t: string) => {
  const s = t.trim()
  const pct = /^(\d+(?:\.\d+)?)%$/.exec(s)
  if (pct) return Number(pct[1]) <= 100
  return /^\d+(?:\.\d+)?$/.test(s)
}

function Report({ report }: { report: billing.ReconcileReport }) {
  const failing = report.rows.filter((r) => r.status !== 'ok' && r.status !== 'incomplete').length
  return <div className="space-y-8">
    <Notice tone={report.ok ? 'ok' : 'denied'} role="status">
      {report.ok
        ? `Every complete row is within ${report.tolerance} on ${report.compare} cost.`
        : `${report.failures} complete row(s) are outside ${report.tolerance} on ${report.compare} cost, unverified, or in another currency.`}
      {billing.positive(report.aiplex_unknown_cost_records) && <> {String(report.aiplex_unknown_cost_records)} AIPlex record(s) have unknown cost and are in no amount below.</>}
    </Notice>

    <Section title="Totals" description="One row per currency. No amount is converted between currencies.">
      {report.totals.length === 0
        ? <EmptyState>No billed or recorded cost in this window.</EmptyState>
        : <Table caption="Totals per currency">
          <thead><tr><Th>Currency</Th><Th align="right">Billed</Th><Th align="right">AIPlex cost</Th><Th align="right">Difference</Th><Th align="right">Unattributed</Th><Th align="right">Unknown-cost records</Th><Th>Note</Th></tr></thead>
          <tbody>{report.totals.map((t) => <tr key={t.currency}>
            <Th rowHeader>{t.currency || UNKNOWN}</Th>
            <Td numeric>{t.billed}</Td>
            <Td numeric>{t.includes_unknown ? (zero(t.aiplex_cost) ? UNKNOWN : `at least ${t.aiplex_cost}`) : t.aiplex_cost}</Td>
            <Td numeric>{t.includes_unknown ? UNKNOWN : t.difference}</Td>
            <Td numeric>{t.unattributed}</Td>
            <Td numeric>{String(t.aiplex_unknown_cost_records)}</Td>
            <Td className="text-xs">{[t.includes_unknown ? 'AIPlex cost is a lower bound' : '', t.includes_incomplete ? 'includes days the export may not have caught up on' : ''].filter(Boolean).join('; ')}</Td>
          </tr>)}</tbody>
        </Table>}
    </Section>

    <Section title="By day, access point and surface" description={`Rows from ${report.incomplete_from} on are incomplete: the export lags 24 to 48 hours, so they never fail the run.${failing ? ` ${failing} row(s) need a look.` : ''}`}>
      {report.rows.length === 0
        ? <EmptyState>No labelled export rows and no AIPlex records in this window.</EmptyState>
        : <Table caption="Reconciliation rows">
          <thead><tr><Th>Day</Th><Th>Access point</Th><Th>Surface</Th><Th>Currency</Th><Th align="right">Billed</Th><Th align="right">AIPlex cost</Th><Th align="right">Difference</Th><Th align="right">Unknown-cost records</Th><Th>Status</Th><Th>Note</Th></tr></thead>
          <tbody>{report.rows.map((r, i) => {
            const status = STATUS[r.status] ?? { label: r.status, tone: 'unknown' as Tone }
            return <tr key={`${r.day}-${r.access_point}-${r.surface}-${r.currency}-${i}`}>
              <Td className="whitespace-nowrap">{r.day}</Td>
              <Td mono>{r.access_point || UNKNOWN}</Td>
              <Td mono>{r.surface || UNKNOWN}</Td>
              <Td>{r.currency || UNKNOWN}</Td>
              <Td numeric>{billedText(r)}</Td>
              <Td numeric>{aiplexCostText(r.aiplex_cost, r.aiplex_unknown_cost_records)}</Td>
              <Td numeric>{differenceText(r)}</Td>
              <Td numeric>{String(r.aiplex_unknown_cost_records)}</Td>
              <Td><StatusBadge status={status.label} tone={status.tone} /></Td>
              <Td className="text-xs">{r.note || ''}</Td>
            </tr>
          })}</tbody>
        </Table>}
    </Section>

    <Section title="Unattributed cost" description="Export cost of the service with no AIPlex labels: calls that did not go through AIPlex, or calls whose labels were not set.">
      {report.unattributed.length === 0
        ? <EmptyState>The export has no unlabelled cost for this service in this window.</EmptyState>
        : <Table caption="Unattributed cost">
          <thead><tr><Th>Day</Th><Th>Currency</Th><Th align="right">Gross</Th><Th align="right">Credits</Th><Th align="right">Line items</Th></tr></thead>
          <tbody>{report.unattributed.map((u, i) => <tr key={`${u.day}-${u.currency}-${i}`}>
            <Td className="whitespace-nowrap">{u.day}</Td><Td>{u.currency || UNKNOWN}</Td><Td numeric>{u.gross}</Td><Td numeric>{u.credits}</Td><Td numeric>{String(u.line_items)}</Td>
          </tr>)}</tbody>
        </Table>}
    </Section>

    {report.notes.length > 0 && <ul className="list-disc space-y-1 pl-5 text-sm text-muted">{report.notes.map((n) => <li key={n}>{n}</li>)}</ul>}
  </div>
}

export default function BillingReconcile() {
  const config = useQuery({ queryKey: ['billing-config'], queryFn: billing.getBillingConfig, retry: false })
  const [since, setSince] = useState<string>('72h')
  const [tolerance, setTolerance] = useState('2%')
  const [compare, setCompare] = useState<billing.Compare>('gross')
  const run = useMutation({ mutationFn: billing.reconcileBilling })
  const toleranceError = validTolerance(tolerance) ? undefined : 'Enter a percentage from 0% to 100%, such as 2%, or an amount, such as 0.50.'
  const ready = config.data?.configured && !!config.data.export_table

  return <Page>
    <PageHeader title="Billing reconciliation" description="Compare the cost AIPlex recorded with the Cloud Billing export, per day, access point and surface." />
    <Section title="Billing settings">
      {config.isPending ? <Loading label="Loading the billing settings…" />
        : config.isError ? <ErrorPanel error={config.error} what="the billing settings" onRetry={() => void config.refetch()} />
        : <>
          <BillingConfigStatus config={config.data} need="reconcile" />
          {config.data.configured && !config.data.export_table && <Notice tone="warning" role="alert">The Cloud Billing export table is not set (AIPLEX_BILLING_EXPORT_TABLE), so there is nothing to compare with.</Notice>}
        </>}
    </Section>
    {ready && <Section title="Reconcile with billing" description="The server queries the export table with its own identity. Amounts are exact decimals from both sides.">
      <FilterBar label="Reconciliation settings" applyLabel={run.isPending ? 'Reconciling…' : 'Reconcile'} applyDisabledReason={toleranceError ? 'Correct the tolerance first.' : run.isPending ? 'A reconciliation is running.' : undefined}
        onApply={() => run.mutate({ since, tolerance: tolerance.trim(), compare })}>
        <Field label="Window">{(c) => <select {...c} className={selectClass} value={since} onChange={(e) => setSince(e.target.value)}>
          {SINCE.map((s) => <option key={s.id} value={s.id}>{s.label}</option>)}
        </select>}</Field>
        <Field label="Tolerance" hint="A share of the billed amount (2%) or an amount in the row's currency (0.50)." error={toleranceError} announceError={false}>
          {(c) => <input {...c} className={inputClass} value={tolerance} onChange={(e) => setTolerance(e.target.value)} />}
        </Field>
        <Field label="Compare with">{(c) => <select {...c} className={selectClass} value={compare} onChange={(e) => setCompare(e.target.value as billing.Compare)}>
          <option value="gross">Gross cost (before credits)</option>
          <option value="net">Net cost (after credits)</option>
        </select>}</Field>
      </FilterBar>
      {run.isError && <ErrorPanel error={run.error} what="the reconciliation" />}
      {run.data && <p className="text-xs text-muted">Compared {run.data.compare} cost with a tolerance of <Code nowrap>{run.data.tolerance}</Code>.</p>}
    </Section>}
    {ready && run.data && <Report report={run.data} />}
    {ready && !run.data && !run.isPending && !run.isError && <EmptyState>Choose a window and a tolerance, then reconcile to compare recorded cost with the export.</EmptyState>}
  </Page>
}
