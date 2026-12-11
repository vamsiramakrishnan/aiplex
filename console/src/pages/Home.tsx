import { Page, PageHeader } from '../components/ui'
import { IdentityCard, YourAccessPoints, YourUsage } from '../components/YourAccess'

/** Home for callers without an operator role: who they are, what admits them, and what they have used. */
export default function Home() {
  return (
    <Page>
      <PageHeader title="Overview" description="Connect a client, check your requests and review the identity AIPlex verified." />
      <YourAccessPoints />
      <YourUsage />
      <IdentityCard />
    </Page>
  )
}
