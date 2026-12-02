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
    <div className="space-y-6">
      <header className="space-y-1">
        <h1 className="text-2xl font-bold tracking-tight">Networking &amp; Deployment Plans</h1>
        <p className="text-sm text-gray-600 dark:text-gray-400">
          Inspect PSC/PrivateLink network profiles, tenant deployment intents, and audited plan → approve → execute → observe workflows.
        </p>
      </header>

      <div className="grid grid-cols-1 lg:grid-cols-2 gap-6">
        <section className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 overflow-hidden">
          <div className="border-b border-gray-200 dark:border-gray-800 px-4 py-3 flex items-center justify-between">
            <h2 className="text-sm font-semibold">Network profiles</h2>
            <span className="text-xs text-gray-500 tabular-nums">{profilesQuery.data?.length ?? 0}</span>
          </div>
          {profilesQuery.isError ? (
            <div className="p-4"><ErrorNotice error={profilesQuery.error} need="operator" what="network profiles" /></div>
          ) : profilesQuery.isLoading ? (
            <p role="status" className="p-4 text-sm text-gray-500">Loading network profiles…</p>
          ) : (profilesQuery.data?.length ?? 0) === 0 ? (
            <p className="p-4 text-sm text-gray-500">No network profiles configured yet. Define profiles via <code className="font-mono text-xs">aiplex infra</code> or API.</p>
          ) : (
            <ul className="divide-y divide-gray-200 dark:divide-gray-800">
              {profilesQuery.data!.map((p) => (
                <li key={p.id} className="px-4 py-3 flex items-center justify-between text-sm">
                  <div>
                    <p className="font-mono text-xs font-medium">{p.id}</p>
                    <p className="text-xs text-gray-500">rev {p.revision}</p>
                  </div>
                  <span className="rounded bg-gray-100 dark:bg-gray-800 px-2 py-0.5 text-xs font-mono">
                    {String((p.spec as { provider?: string }).provider || 'profile')}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </section>

        <section className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 overflow-hidden">
          <div className="border-b border-gray-200 dark:border-gray-800 px-4 py-3 flex items-center justify-between">
            <h2 className="text-sm font-semibold">Deployment intents</h2>
            <span className="text-xs text-gray-500 tabular-nums">{intentsQuery.data?.length ?? 0}</span>
          </div>
          {intentsQuery.isError ? (
            <div className="p-4"><ErrorNotice error={intentsQuery.error} need="operator" what="deployment intents" /></div>
          ) : intentsQuery.isLoading ? (
            <p role="status" className="p-4 text-sm text-gray-500">Loading deployment intents…</p>
          ) : (intentsQuery.data?.length ?? 0) === 0 ? (
            <p className="p-4 text-sm text-gray-500">No deployment intents defined for this tenant.</p>
          ) : (
            <ul className="divide-y divide-gray-200 dark:divide-gray-800">
              {intentsQuery.data!.map((intent) => (
                <li key={intent.id} className="px-4 py-3 flex items-center justify-between gap-3 text-sm">
                  <div>
                    <p className="font-mono text-xs font-medium">{intent.id}</p>
                    <p className="text-xs text-gray-500">rev {intent.revision}</p>
                  </div>
                  <button
                    type="button"
                    disabled={planMut.isPending}
                    onClick={() => planMut.mutate(intent.id)}
                    className="rounded-lg border border-gray-300 dark:border-gray-700 px-2.5 py-1 text-xs font-medium hover:bg-gray-50 dark:hover:bg-gray-800"
                  >
                    Generate plan
                  </button>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>

      <section className="rounded-xl border border-gray-200 dark:border-gray-800 bg-white dark:bg-gray-900 overflow-hidden">
        <div className="border-b border-gray-200 dark:border-gray-800 px-4 py-3 flex items-center justify-between">
          <h2 className="text-sm font-semibold">Execution plans &amp; receipts</h2>
          <span className="text-xs text-gray-500 tabular-nums">{plansQuery.data?.length ?? 0}</span>
        </div>
        {plansQuery.isError ? (
          <div className="p-4"><ErrorNotice error={plansQuery.error} need="operator" what="network plans" /></div>
        ) : plansQuery.isLoading ? (
          <p role="status" className="p-4 text-sm text-gray-500">Loading plans…</p>
        ) : (plansQuery.data?.length ?? 0) === 0 ? (
          <p className="p-4 text-sm text-gray-500">No deployment plans generated yet.</p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-sm">
              <thead className="border-b border-gray-200 dark:border-gray-800 bg-gray-50 dark:bg-gray-950/50 text-xs font-medium text-gray-500">
                <tr>
                  <th className="px-4 py-2.5">Plan ID</th>
                  <th className="px-4 py-2.5">Intent</th>
                  <th className="px-4 py-2.5">State</th>
                  <th className="px-4 py-2.5 text-right">Workflow</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-gray-200 dark:divide-gray-800">
                {plansQuery.data!.map((plan) => (
                  <tr key={plan.id}>
                    <td className="px-4 py-3 font-mono text-xs">{plan.id}</td>
                    <td className="px-4 py-3 font-mono text-xs text-gray-500">{plan.intent_id || '—'}</td>
                    <td className="px-4 py-3">
                      <span className="rounded-full bg-status-unknown-bg text-status-unknown-fg px-2 py-0.5 text-xs font-medium">{plan.state || 'planned'}</span>
                    </td>
                    <td className="px-4 py-3 text-right space-x-2">
                      <button type="button" onClick={() => approveMut.mutate(plan.id)} className="text-xs text-brand-600 hover:underline">Approve</button>
                      <button type="button" onClick={() => execMut.mutate(plan.id)} className="text-xs text-gray-700 dark:text-gray-300 hover:underline">Execute</button>
                      <button type="button" onClick={() => obsMut.mutate(plan.id)} className="text-xs text-gray-500 hover:underline">Observe</button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  )
}
