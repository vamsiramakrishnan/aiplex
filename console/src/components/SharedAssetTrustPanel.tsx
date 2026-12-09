import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  attestSharedAsset,
  clearSharedAssetQuarantine,
  getSharedAssetTrust,
  quarantineSharedAsset,
  revokeSharedAssetAttestation,
  type SharedPlane,
  type TrustSummary,
} from '../api/sharedAssets'
import { describeApiError } from '../api/errors'
import { trustTierTone } from '../api/marketplace'
import { formatCount, UNKNOWN } from '../api/usage'
import { useAccess, ADMIN_REASON } from '../hooks/useAccess'
import { useToast } from './Toast'
import { Button, Code, DescriptionList, Field, Loading, Notice, Panel, ReloadButton, Section, StatusBadge, checkboxClass, inputClass } from './ui'

function formatMetric(value: number | null | undefined, digits = 2): string {
  if (typeof value !== 'number' || !Number.isFinite(value)) return UNKNOWN
  return value.toFixed(digits)
}

function formatPct(value: number | null | undefined): string {
  if (typeof value !== 'number' || !Number.isFinite(value)) return UNKNOWN
  return `${(value * 100).toFixed(1)}%`
}

export default function SharedAssetTrustPanel({
  plane,
  assetId,
  assetName,
  version,
  digest,
  revision,
  onClose,
}: {
  plane: SharedPlane
  assetId: string
  assetName?: string
  version?: string
  digest?: string
  revision?: number
  onClose: () => void
}) {
  const access = useAccess()
  const toast = useToast()
  const queryClient = useQueryClient()
  const [notes, setNotes] = useState('')
  const [reason, setReason] = useState('')
  const [allVersions, setAllVersions] = useState(false)

  const trust = useQuery({
    queryKey: ['shared-asset-trust', plane, assetId, version ?? '', digest ?? ''],
    queryFn: () => getSharedAssetTrust(plane, assetId, { version, digest }),
    retry: false,
  })

  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ['shared-asset-trust', plane, assetId] })
    void queryClient.invalidateQueries({ queryKey: [plane === 'skill' ? 'shared-skills' : 'shared-agents'] })
  }

  const attest = useMutation({
    mutationFn: () =>
      attestSharedAsset(plane, assetId, {
        ...(version ? { version } : {}),
        ...(digest ? { digest } : {}),
        ...(notes.trim() ? { notes: notes.trim() } : {}),
      }),
    onSuccess: () => {
      toast.success(`Attested ${plane} ${assetId}.`)
      setNotes('')
      refresh()
    },
  })

  const revokeAttest = useMutation({
    mutationFn: () => revokeSharedAssetAttestation(plane, assetId, { version, digest }),
    onSuccess: () => {
      toast.success(`Revoked attestation for ${plane} ${assetId}.`)
      refresh()
    },
  })

  const quarantine = useMutation({
    mutationFn: () =>
      quarantineSharedAsset(plane, assetId, {
        ...(version && !allVersions ? { version } : {}),
        ...(digest && !allVersions ? { digest } : {}),
        ...(reason.trim() ? { reason: reason.trim() } : {}),
        ...(allVersions ? { all_versions: true } : {}),
      }),
    onSuccess: () => {
      toast.success(`Quarantined ${plane} ${assetId}.`)
      setReason('')
      refresh()
    },
  })

  const clearQuarantine = useMutation({
    mutationFn: () =>
      clearSharedAssetQuarantine(plane, assetId, {
        ...(version && !allVersions ? { version } : {}),
        ...(digest && !allVersions ? { digest } : {}),
        ...(reason.trim() ? { reason: reason.trim() } : {}),
        ...(allVersions ? { all_versions: true } : {}),
      }),
    onSuccess: () => {
      toast.success(`Cleared quarantine on ${plane} ${assetId}.`)
      setReason('')
      refresh()
    },
  })

  const mutationError = attest.error ?? revokeAttest.error ?? quarantine.error ?? clearQuarantine.error
  const summary: TrustSummary | undefined = trust.data
  const anyBusy = attest.isPending || revokeAttest.isPending || quarantine.isPending || clearQuarantine.isPending

  return (
    <Section
      level={3}
      title={`Trust and quarantine: ${assetName || assetId}`}
      actions={
        <>
          <ReloadButton onClick={() => void trust.refetch()} fetching={trust.isFetching} label="Evaluate trust" />
          <Button size="sm" variant="ghost" onClick={onClose}>Close</Button>
        </>
      }
    >
      <Panel className="space-y-4">
        {trust.isPending && <Loading label="Evaluating trust summary…" />}
        {trust.isError && (
          <Notice tone="denied" role="alert">
            Could not evaluate trust: {describeApiError(trust.error).summary}
          </Notice>
        )}
        {summary && (
          <>
            <div className="flex flex-wrap items-center gap-2">
              <StatusBadge status={summary.tier || UNKNOWN} tone={trustTierTone(summary.tier)} />
              {summary.attested && <StatusBadge status="attested" tone="ok" />}
              {summary.quarantined && <StatusBadge status="quarantined" tone="denied" />}
              {revision !== undefined && <span className="text-xs text-muted">Revision {revision}</span>}
            </div>
            {summary.quarantined && summary.quarantine_reason && (
              <Notice tone="denied" role="status">
                Quarantine reason: {summary.quarantine_reason}
              </Notice>
            )}
            <DescriptionList
              items={[
                { term: 'Digest', detail: summary.digest ? <Code>{summary.digest}</Code> : UNKNOWN },
                { term: 'Trust score', detail: formatMetric(summary.trust_score, 3) },
                { term: 'Wilson lower bound', detail: formatMetric(summary.wilson_lower_bound, 3) },
                { term: 'Success rate', detail: formatPct(summary.success_rate) },
                { term: 'Managed uses', detail: formatCount(summary.total_managed_uses) },
                { term: 'Distinct principals', detail: formatCount(summary.distinct_principals) },
                { term: 'Workforce users', detail: formatCount(summary.distinct_workforce_users) },
                { term: 'Distinct groups', detail: formatCount(summary.distinct_groups) },
                { term: 'Errors / denied', detail: `${formatCount(summary.errors)} errors · ${formatCount(summary.denied)} denied` },
                { term: 'Attested by', detail: summary.attested_by ? <Code>{summary.attested_by}</Code> : 'none' },
              ]}
            />
          </>
        )}

        {mutationError && (
          <Notice tone="denied" role="alert">
            Trust action failed: {describeApiError(mutationError).summary}
          </Notice>
        )}

        <div className="grid gap-4 border-t border-line pt-4 sm:grid-cols-2">
          <div className="space-y-2">
            <Field label="Attestation notes (optional)">
              {(c) => (
                <input
                  {...c}
                  className={inputClass}
                  value={notes}
                  onChange={(e) => setNotes(e.target.value)}
                  placeholder="Reviewed digest by security"
                />
              )}
            </Field>
            <div className="flex flex-wrap gap-2">
              <Button
                size="sm"
                variant="primary"
                disabled={anyBusy}
                disabledReason={access.isAdmin ? undefined : ADMIN_REASON}
                onClick={() => attest.mutate()}
              >
                {attest.isPending ? 'Attesting…' : 'Attest version'}
              </Button>
              <Button
                size="sm"
                disabled={anyBusy || !summary?.attested}
                disabledReason={!access.isAdmin ? ADMIN_REASON : !summary?.attested ? 'No active attestation on this version.' : undefined}
                onClick={() => revokeAttest.mutate()}
              >
                {revokeAttest.isPending ? 'Revoking…' : 'Revoke attestation'}
              </Button>
            </div>
          </div>

          <div className="space-y-2">
            <Field label="Quarantine or clear reason">
              {(c) => (
                <input
                  {...c}
                  className={inputClass}
                  value={reason}
                  onChange={(e) => setReason(e.target.value)}
                  placeholder="Reason for quarantine or clearance"
                />
              )}
            </Field>
            <label className="flex items-center gap-2 text-xs text-muted">
              <input
                type="checkbox"
                className={checkboxClass}
                checked={allVersions}
                onChange={(e) => setAllVersions(e.target.checked)}
              />
              Apply across all versions
            </label>
            <div className="flex flex-wrap gap-2">
              <Button
                size="sm"
                variant="danger"
                disabled={anyBusy}
                disabledReason={access.reason('operator')}
                onClick={() => quarantine.mutate()}
              >
                {quarantine.isPending ? 'Quarantining…' : 'Quarantine'}
              </Button>
              <Button
                size="sm"
                disabled={anyBusy}
                disabledReason={access.reason('operator')}
                onClick={() => clearQuarantine.mutate()}
              >
                {clearQuarantine.isPending ? 'Clearing…' : 'Clear quarantine'}
              </Button>
            </div>
          </div>
        </div>
      </Panel>
    </Section>
  )
}
