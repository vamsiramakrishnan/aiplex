import { useState } from 'react'
import { useParams, useNavigate } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { getInstance, undeployInstance, getInstanceHistory } from '../api/client'
import StatusBadge from '../components/StatusBadge'
import { SkeletonCard, SkeletonTable } from '../components/Skeleton'
import { useToast } from '../components/Toast'
import { UNKNOWN } from '../api/usage'

/** A timestamp the server did not send (or sent unparseable) is unknown, never the epoch or "Invalid Date". */
const when = (v: string | null | undefined): string => {
  if (!v) return UNKNOWN
  const d = new Date(v)
  return Number.isNaN(d.getTime()) ? UNKNOWN : d.toLocaleString()
}

export default function InstanceDetail() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const toast = useToast()
  const [confirming, setConfirming] = useState(false)

  const instance = useQuery({
    queryKey: ['instance', id],
    queryFn: () => getInstance(id!),
    enabled: !!id,
  })

  const history = useQuery({
    queryKey: ['instance-history', id],
    queryFn: () => getInstanceHistory(id!),
    enabled: !!id,
  })

  const undeploy = useMutation({
    mutationFn: () => undeployInstance(id!),
    onSuccess: () => {
      toast.success(`Instance ${id} undeployed.`)
      queryClient.invalidateQueries({ queryKey: ['instances'] })
      navigate(-1)
    },
    onError: (err: Error) => {
      toast.error(`Undeploy failed: ${err.message}`)
    },
  })

  if (instance.isLoading) {
    return (
      <div className="space-y-6">
        <SkeletonCard />
        <SkeletonTable />
      </div>
    )
  }

  if (instance.error) {
    return (
      <div className="text-center py-12">
        <p className="text-status-denied-fg">
          Failed to load instance: {(instance.error as Error).message}
        </p>
      </div>
    )
  }

  const inst = instance.data!

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className="flex items-center justify-between">
        <div>
          <h1 className="text-2xl font-bold text-fg">
            {inst.display_name || inst.id}
          </h1>
          <p className="text-sm text-muted mt-1 font-mono">{inst.id}</p>
        </div>
        <div className="flex items-center gap-3">
          <StatusBadge status={inst.status} />
          {confirming ? (
            <span role="group" aria-label="Confirm undeploy" className="flex items-center gap-2 text-sm">
              <span>Undeploy {inst.id}? This cannot be undone.</span>
              <button
                onClick={() => undeploy.mutate(undefined, { onSettled: () => setConfirming(false) })}
                disabled={undeploy.isPending}
                className="px-4 py-2 bg-status-denied-fg hover:bg-status-denied-fg disabled:opacity-50 text-status-denied-bg text-sm rounded-md transition-colors"
              >
                {undeploy.isPending ? 'Undeploying...' : 'Confirm undeploy'}
              </button>
              <button onClick={() => setConfirming(false)} disabled={undeploy.isPending} className="px-3 py-2 text-sm rounded-md bg-surface">Cancel</button>
            </span>
          ) : (
            <button
              onClick={() => setConfirming(true)}
              className="px-4 py-2 bg-status-denied-fg hover:bg-status-denied-fg disabled:opacity-50 text-status-denied-bg text-sm rounded-md transition-colors"
            >
              Undeploy
            </button>
          )}
        </div>
      </div>

      {/* Info grid */}
      <div className="grid grid-cols-2 gap-6">
        <Section title="Instance Info">
          <InfoRow label="Plane" value={inst.plane} />
          <InfoRow label="Template" value={inst.template_id} />
          <InfoRow label="Namespace" value={inst.namespace} />
          <InfoRow label="Owner" value={inst.owner} />
          <InfoRow label="Deployed By" value={inst.deployed_by} />
          <InfoRow label="Deployed At" value={when(inst.deployed_at)} />
          <InfoRow label="Updated At" value={when(inst.updated_at)} />
          <InfoRow label="Replicas" value={inst.replicas === null || inst.replicas === undefined ? UNKNOWN : String(inst.replicas)} />
          {inst.spiffe_id && <InfoRow label="SPIFFE ID" value={inst.spiffe_id} mono />}
        </Section>

        <Section title="Health">
          {inst.health ? (
            <>
              <InfoRow label="Status" value={inst.health.status || UNKNOWN} />
              <InfoRow label="Last Check" value={when(inst.health.last_check)} />
              <InfoRow label="Latency" value={inst.health.latency_ms === null || inst.health.latency_ms === undefined ? UNKNOWN : `${inst.health.latency_ms}ms`} />
            </>
          ) : (
            <p className="text-sm text-muted">No health data available.</p>
          )}
        </Section>
      </div>

      {/* Scopes */}
      <Section title="Scopes">
        {inst.scopes === null || inst.scopes === undefined ? (
          <p className="text-sm text-muted">Scopes not reported.</p>
        ) : inst.scopes.length > 0 ? (
          <div className="flex flex-wrap gap-2">
            {inst.scopes.map((scope) => (
              <span
                key={scope}
                className="px-2 py-1 bg-brand-50 text-brand-700 text-xs rounded-md font-mono"
              >
                {scope}
              </span>
            ))}
          </div>
        ) : (
          <p className="text-sm text-muted">No scopes registered.</p>
        )}
      </Section>

      {/* Config */}
      {inst.config && Object.keys(inst.config).length > 0 && (
        <Section title="Configuration">
          <pre className="text-xs bg-surface rounded-md p-4 overflow-x-auto font-mono text-fg">
            {JSON.stringify(inst.config, null, 2)}
          </pre>
        </Section>
      )}

      {/* Deploy history */}
      <Section title="Deploy History">
        {history.isLoading ? (
          <SkeletonTable />
        ) : history.data && history.data.length > 0 ? (
          <div className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead className="bg-surface">
                <tr>
                  <th className="text-left px-4 py-3 text-muted">Time</th>
                  <th className="text-left px-4 py-3 text-muted">Action</th>
                  <th className="text-left px-4 py-3 text-muted">Actor</th>
                  <th className="text-left px-4 py-3 text-muted">Details</th>
                </tr>
              </thead>
              <tbody>
                {history.data.map((entry, i) => (
                  <tr key={i} className="border-t border-line">
                    <td className="px-4 py-3 text-muted text-xs">
                      {when(entry.timestamp)}
                    </td>
                    <td className="px-4 py-3 font-medium text-fg">{entry.action}</td>
                    <td className="px-4 py-3 font-mono text-xs text-muted">{entry.actor}</td>
                    <td className="px-4 py-3 text-xs text-muted">{entry.details ?? UNKNOWN}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <p className="text-sm text-muted">No history entries.</p>
        )}
      </Section>
    </div>
  )
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="bg-canvas rounded-md p-6 border">
      <h3 className="font-semibold text-lg text-fg mb-4">{title}</h3>
      {children}
    </div>
  )
}

function InfoRow({ label, value, mono }: { label: string; value: string | null | undefined; mono?: boolean }) {
  return (
    <div className="flex items-start py-1.5">
      <span className="text-sm text-muted w-32 shrink-0">{label}</span>
      <span className={`text-sm text-fg break-all ${mono ? 'font-mono text-xs' : ''}`}>
        {value || UNKNOWN}
      </span>
    </div>
  )
}
