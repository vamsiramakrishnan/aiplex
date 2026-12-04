import { useState } from 'react'
import { RequestExplanation } from '../components/RequestExplanation'
import { Button, Code, StatusBadge, Table, Td, Th, Time } from '../components/ui'
import { EVIDENCE_KINDS, type DeviceReport } from '../api/fleet'
import { KIND_LABEL, establishedBy, evidenceOf, osLabel } from './FleetCommon'

/**
 * One device's evidence, kind by kind: state, outcome, reason, when it was observed and who established it. A kind the
 * report does not carry reads "unknown", never as passed. The request ID of a verified exchange can be traced with the
 * request explainer.
 */
export default function DeviceEvidence({ report }: { report: DeviceReport }) {
  const [explain, setExplain] = useState(false)
  const requestIds = (report.evidence ?? []).flatMap((e) => (e.request_id ? [e.request_id] : []))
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
          <Td>{e.reason ? <Code nowrap>{e.reason}</Code> : <span className="text-muted">none</span>}</Td>
          <Td><Time value={e.observed_at} /></Td>
          <Td>{establishedBy(e)}</Td>
          <Td>
            {e.digest && <div>Digest <Code>{e.digest}</Code></div>}
            {e.provider && <div>Provider {e.provider}</div>}
            {e.harness && <div>Harness {e.harness} (as the reporter states)</div>}
            {e.request_id && <div>Request <Code copyText={e.request_id} copyLabel="request ID">{e.request_id}</Code></div>}
            {!e.digest && !e.provider && !e.harness && !e.request_id && <span className="text-muted">none</span>}
          </Td>
        </tr>)
      })}</tbody>
    </Table>
    {requestIds.length > 0 && <div className="space-y-2">
      <Button size="sm" aria-expanded={explain} onClick={() => setExplain(!explain)}>{explain ? 'Hide request explainer' : 'Explain a request'}</Button>
      {explain && <RequestExplanation />}
    </div>}
  </div>
}
