import type { ReactNode } from 'react'
import QuotaPlex from './QuotaPlex'
import Usage from './Usage'
import Budgets from './Budgets'
import { Page, PageHeader, TabNav } from '../components/ui'

const SECTIONS = [
  { to: '/quotaplex', label: 'Overview', end: true },
  { to: '/quotaplex/budgets', label: 'Budgets' },
  { to: '/quotaplex/usage', label: 'Usage' },
] as const

// QuotaPlex sections share one header and tab strip: allocations, budgets and the usage ledger.
function QuotaTabs({ children }: { children: ReactNode }) {
  return <Page>
    <PageHeader title="QuotaPlex" module="quotaplex" description="Allocations, held exposure and reviewed reconciliation for your tenant." />
    <div>
      <TabNav label="QuotaPlex sections" items={SECTIONS} />
      <div className="pt-6">{children}</div>
    </div>
  </Page>
}

export function QuotaOverview() { return <QuotaTabs><QuotaPlex /></QuotaTabs> }
export function QuotaUsage() { return <QuotaTabs><Usage /></QuotaTabs> }
export function QuotaBudgets() { return <QuotaTabs><Budgets /></QuotaTabs> }
