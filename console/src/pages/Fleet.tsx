import type { ReactNode } from 'react'
import { Page, PageHeader, TabNav } from '../components/ui'
import Rollouts from './FleetRollouts'
import Rings from './FleetRings'
import Devices from './FleetDevices'

const SECTIONS = [
  { to: '/fleet', label: 'Rollouts', end: true },
  { to: '/fleet/rings', label: 'Rings' },
  { to: '/fleet/devices', label: 'Devices' },
] as const

// The fleet sections share one header and tab strip, one route per tab.
function FleetTabs({ children }: { children: ReactNode }) {
  return <Page>
    <PageHeader title="Fleet" description="Stage enrollment bundles across rings and check the evidence each enrolled device returns." />
    <TabNav label="Fleet sections" items={SECTIONS} />
    {children}
  </Page>
}

export function FleetRollouts() { return <FleetTabs><Rollouts /></FleetTabs> }
export function FleetRings() { return <FleetTabs><Rings /></FleetTabs> }
export function FleetDevices() { return <FleetTabs><Devices /></FleetTabs> }
