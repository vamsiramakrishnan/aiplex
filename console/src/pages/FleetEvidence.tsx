import { useState } from 'react'
import { RequestExplanation } from '../components/RequestExplanation'
import { Button, Code, StatusBadge, Table, Td, Th, Time } from '../components/ui'
import { EVIDENCE_KINDS, HOOK_DENIED_LABEL, type ContentPolicy, type DeviceReport, type EvidenceStatus } from '../api/fleet'
import { KIND_LABEL, ReasonCell, establishedBy, evidenceOf, osLabel } from './FleetCommon'

/**
 * One device's evidence, kind by kind: state, outcome, reason, when it was observed and who established it. A kind the
 * report does not carry reads "unknown", never as passed. Each reported request ID opens the request explainer for it.
 */
/**
 * What an enforced content-policy observation claims. A hook_denied claim says only that a managed hook denied the exchange;
 * it names no policy, rule or reason. A rule_matched claim names the rule, which comes from the rollout.
 */
export function ClaimText({ e, rule, rolloutId }: { e: EvidenceStatus; rule?: ContentPolicy; rolloutId?: string }) {
  if (e.kind !== 'content_policy' || !e.claim) return null
  if (e.claim === 'hook_denied') return <div>Claim: {HOOK_DENIED_LABEL}{e.hook && <> (hook <Code>{e.hook}</Code>)</>}</div>
  if (e.claim === 'rule_matched') {
    return rule
      ? <div>Claim: the named rule <Code>{rule.rule}</Code> matched on hook <Code>{e.hook || rule.hook}</Code>, {rule.phase} phase, policy revision {rule.policy_revision}</div>
      : <div>Claim: the rule the rollout{rolloutId ? <> <Code>{rolloutId}</Code></> : ''} names matched{e.hook && <> on hook <Code>{e.hook}</Code></>}</div>
  }
  return <div>Claim: unknown</div>
}

export default function DeviceEvidence({ report, contentPolicy, rolloutId }: { report: DeviceReport; contentPolicy?: ContentPolicy; rolloutId?: string }) {
  const [explainId, setExplainId] = useState('')
  return <div className="space-y-3">
    <p className="text-sm text-muted">
      {osLabel(report.os)} device in ring {report.ring}.
      {report.expected_digest ? <> Expected bundle <Code>{report.expected_digest}</Code>.</> : ' No bundle is expected: no rollout targets this device yet.'}
    </p>
    <Table caption={`Evidence from device ${report.device_id}`}>
      <thead><tr><Th>Kind</Th><Th>Required</Th><Th>State</Th><Th>Outcome</Th><Th>Reason</Th><Th>Observed</Th><Th>Established by</Th><Th>Detail</Th></tr></thead>
      <tbody>{EVIDENCE_KINDS.flatMap((kind) => {
        const rows = evidenceOf(report, kind)
        if (rows.length === 0) return [<tr key={kind}>
          <Td>{KIND_LABEL[kind]}</Td><Td muted>unknown</Td><Td><StatusBadge domain="fleet" status="unknown" /></Td>
          <Td muted>unknown</Td><Td muted>unknown</Td><Td muted>unknown</Td><Td muted>unknown</Td><Td muted>none</Td></tr>]
        return rows.map((e, i) => <tr key={`${kind}-${i}`}>
          <Td>{KIND_LABEL[kind]}</Td>
          <Td>{e.required ? 'Yes' : 'No'}</Td>
          <Td><StatusBadge domain="fleet" status={e.state} /></Td>
          <Td>{e.outcome ? <Code nowrap>{e.outcome}</Code> : <span className="text-muted">unknown</span>}</Td>
          <Td><ReasonCell code={e.reason} /></Td>
          <Td><Time value={e.observed_at} /></Td>
          <Td>{establishedBy(e)}</Td>
          <Td>
            <ClaimText e={e} rule={contentPolicy} rolloutId={rolloutId} />
            {e.digest && <div>Digest <Code>{e.digest}</Code></div>}
            {e.provider && <div>Provider {e.provider}</div>}
            {e.harness && <div>Harness {e.harness} (as the reporter states)</div>}
            {e.request_id && <div className="flex flex-wrap items-center gap-2">Request <Code copyText={e.request_id} copyLabel="request ID">{e.request_id}</Code>
              <Button size="sm" aria-label={`Explain request ${e.request_id}`} aria-pressed={explainId === e.request_id} onClick={() => setExplainId(explainId === e.request_id ? '' : e.request_id!)}>{explainId === e.request_id ? 'Hide explanation' : 'Explain'}</Button></div>}
            {!e.digest && !e.provider && !e.harness && !e.request_id && !(e.kind === 'content_policy' && e.claim) && <span className="text-muted">none</span>}
          </Td>
        </tr>)
      })}</tbody>
    </Table>
    {explainId && <RequestExplanation key={explainId} requestId={explainId} />}
  </div>
}
