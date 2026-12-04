import type { ReactNode } from 'react'
import QuotaPlex from './QuotaPlex'
import Budgets from './Budgets'
import { Page, PageHeader, TabNav } from '../components/ui'

// The usage ledger is the Workspace "Usage" screen (/usage); /quotaplex/usage redirects there.
const SECTIONS = [
  { to: '/quotaplex', label: 'Overview', end: true },
  { to: '/quotaplex/budgets', label: 'Budgets' },
] as const

// QuotaPlex sections share one header and tab strip: allocations and budgets. The tabs are direct children of the page, as on every tabbed screen.
function QuotaTabs({ children }: { children: ReactNode }) {
  return <Page>
    <PageHeader title="QuotaPlex" module="quotaplex" description="Allocations, held exposure and reviewed reconciliation for your tenant." />
    <TabNav label="QuotaPlex sections" items={SECTIONS} />
    {children}
  </Page>
}

export function QuotaOverview() { return <QuotaTabs><QuotaPlex /></QuotaTabs> }
export function QuotaBudgets() { return <QuotaTabs><Budgets /></QuotaTabs> }
