import { Fragment, useState } from 'react'
import { EVIDENCE_KINDS, FLEET_OSES, type DeviceReport, type Rollout, type RolloutReport } from '../api/fleet'
import ShortId from '../components/ShortId'
import {
  Button, Code, EmptyState, Field, LinkButton, Pager, SearchField, Section, StatusBadge, Table, Tabs, Td, Th, Time, selectClass,
} from '../components/ui'
import { KIND_LABEL, KindBadge, evidenceOf, osLabel, reasonText } from './FleetCommon'
import DeviceEvidence from './FleetEvidence'

const PAGE_SIZE = 25
const STEPS = {
  resolve_conflict: ['Resolve file conflict', 'Review the diff with the file owner before changing the managed path. Then run the file check again.'],
  review_files: ['Inspect files', 'Check the bundle, OS and managed paths on this device. Correct the reported failure before trying again.'],
  deploy_bundle: ['Preview bundle', 'Preview the approved bundle on the device. Review the diff before delivery through MDM, then report the files again.'],
  refresh_files: ['Refresh file report', 'Run the file check on this device and submit a fresh receipt.'],
  reconnect: ['Restore reporting', 'Check MDM connectivity, the device binding and the reporting job. Request a new file receipt.'],
  check_sign_in: ['Check sign-in', 'Ask the developer to run aiplex config check in their usual shell, confirm the managed context and report sign-in.'],
  verify_inference: ['Verify inference', 'After files converge, make a managed model request through this access point and report its request ID.'],
  rehearse_policy: ['Rehearse policy', 'Repeat the content-policy rehearsal for this rollout and report the new request ID.'],
  check_network: ['Check network policy', 'Review the provider egress rules and request a new network probe from this device.'],
  investigate: ['Inspect evidence', 'Review missing or conflicting evidence with the device owner.'],
  hold: ['Hold changes', 'Confirm the rollout stage, ring gate and approved file digests in a complete report before changing files.'],
  unknown: ['Review evidence', 'No next step is available. Inspect the latest device evidence before making changes.'],
  verified: ['No action', 'The required checks passed.'],
  untargeted: ['Outside target', 'This rollout has not targeted this ring.'],
}

type Step = keyof typeof STEPS
function stepFor(report: RolloutReport, spec: Rollout, d: DeviceReport): Step {
  if (!d.targeted) return 'untargeted'
  if (d.state === 'verified') return 'verified'
  if (report.truncated !== false || !['active', 'rolling_back'].includes(report.state) ||
    !report.rings.some(r => r.ring === d.ring && r.targeted && r.gate && r.gate.min_verified_devices >= 1)) return 'hold'
  const step = d.next_action
  if (!step || step === 'verified' || step === 'untargeted' || !Object.hasOwn(STEPS, step)) return 'unknown'
  if (step === 'deploy_bundle' && !previewCommand(report, spec, d)) return 'hold'
  return step as Step
}

// A new inference or policy exchange can only verify after the approved files converge.
function pendingDeliveryState(d: DeviceReport): boolean {
  if (d.state !== 'pending' && d.state !== 'stale') return false
  let staleExchange = false
  for (const e of d.evidence) {
    if (!e.required) continue
    if (['verified', 'reported', 'pending', 'unknown'].includes(e.state)) continue
    if (e.state !== 'stale' || (e.kind !== 'inference' && e.kind !== 'content_policy')) return false
    staleExchange = true
  }
  return staleExchange === (d.state === 'stale')
}

// Only the two approved SHA-256 pins are interpolated. During rollback their roles are reversed.
function previewCommand(report: RolloutReport, spec: Rollout, d: DeviceReport): string | undefined {
  const bundle = spec.bundles.find(b => b.os === d.os)
  const stage = spec.rings.indexOf(d.ring)
  if (!bundle || !FLEET_OSES.some(os => os === d.os) || !pendingDeliveryState(d) ||
    !Number.isInteger(report.stage) || report.stage >= spec.rings.length || stage < 0 || stage > report.stage || spec.status?.state !== report.state ||
    spec.status.stage !== report.stage || spec.id !== report.rollout_id || spec.access_point !== report.access_point) return
  const [target, prior] = report.state === 'rolling_back'
    ? [bundle.previous_digest, bundle.digest] : [bundle.digest, bundle.previous_digest]
  const valid = (s: string) => typeof s === 'string' && /^[a-f0-9]{64}$/.test(s)
  if (!target || !valid(target) || target === prior || (report.state === 'rolling_back' && !prior) ||
    d.expected_digest !== target || d.baseline_digest !== prior || (prior !== undefined && !valid(prior))) return
  const files = evidenceOf(d, 'files')
  if (files.length !== 1 || !files[0].required || files[0].state !== 'pending' || !files[0].digest ||
    (files[0].digest !== target && files[0].digest !== prior) || (files[0].reason !== 'DIGEST_PENDING' && files[0].outcome !== 'pending')) return
  const input = prior ? 'transition.json' : 'enrollment.json'
  return `aiplex mdm plan --bundle ${input} --expect-digest ${target}` + (prior ? ` --expect-previous-digest ${prior}` : '')
}

function NextStep({ step, device, spec, report }: { step: Step; device: DeviceReport; spec: Rollout; report: RolloutReport }) {
  const command = step === 'deploy_bundle' && previewCommand(report, spec, device)
  return <div className="space-y-2">
    <div className="flex flex-wrap items-center gap-2 text-xs text-muted">
      <Code copyText={device.device_id} copyLabel="device ID">{device.device_id}</Code>
      <LinkButton variant="link" to={`/fleet/devices?device=${encodeURIComponent(device.device_id)}`}>View enrollment</LinkButton>
      <span>Last seen <Time value={device.last_seen_at} /></span>
    </div>
    <p>{device.reason && <span className="sm:hidden"><Code>{device.reason}</Code> </span>}{STEPS[step][1]}</p>
    {command && <Code copyText={command} copyLabel="bundle preview command">{command}</Code>}
    <DeviceEvidence report={device} contentPolicy={spec.content_policy} rolloutId={report.rollout_id} />
  </div>
}

const initial = { ring: '', os: '', search: '', step: '' }

export default function FleetDrift({ report, spec }: { report: RolloutReport; spec: Rollout }) {
  const [tab, setTab] = useState<'attention' | 'all'>('attention')
  const [filters, setFilters] = useState(initial)
  const [page, setPage] = useState(1)
  const [open, setOpen] = useState<string>()
  if (!report.devices.length) return <EmptyState>{report.truncated
    ? 'The report stopped before it returned any devices. Coverage is unknown.'
    : 'No enrolled device is in this rollout’s rings yet.'}</EmptyState>

  const attention = tab === 'attention'
  const needsReview = report.devices.filter(d => d.targeted && d.state !== 'verified')
  const rows = attention ? needsReview : report.devices
  const { ring, os, search, step } = filters
  const query = search.trim().toLowerCase()
  const counts = new Map<Step, number>()
  const matching = rows.filter(d => {
    if ((ring && d.ring !== ring) || (os && d.os !== os)) return false
    if (query && !d.device_id.toLowerCase().includes(query) && !d.reason?.toLowerCase().includes(query)) return false
    const key = stepFor(report, spec, d)
    counts.set(key, (counts.get(key) ?? 0) + 1)
    return !step || key === step
  })
  const end = Math.max(1, Math.ceil(matching.length / PAGE_SIZE))
  const current = Math.min(page, end)
  const start = (current - 1) * PAGE_SIZE
  const move = (p: number) => { setPage(p); setOpen(undefined) }
  const change = (next: typeof initial) => { setFilters(next); move(1) }
  const filtered = !!(query || ring || os || step)
  const empty = filtered ? 'No devices match these filters.'
    : report.truncated ? 'No unresolved targets appear in this partial report. Fleet coverage is unknown.'
      : report.devices.some(d => d.targeted) ? 'Every targeted device in this report is verified. Check the ring gates before promotion.'
        : 'This report has no targeted devices. Check the rollout stage and ring membership.'

  return <Section level={3} title="Device drift" description={<>Open an unverified target to see how to resolve it. Snapshot from <Time value={report.generated_at} />.</>}>
    <Tabs<'attention' | 'all'> label="Rollout devices" value={tab} onChange={t => { setTab(t); change(initial) }} items={[
      { id: 'attention', label: 'Needs attention', count: needsReview.length },
      { id: 'all', label: report.truncated ? 'Visible devices' : 'All devices', count: report.devices.length },
    ]}>
      <div className="space-y-3">
        {rows.length > 0 && <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
          <SearchField label="Device ID or reason" value={search} onChange={v => change({ ...filters, search: v })} />
          <Field label="Ring">{c => <select {...c} className={selectClass} value={ring} onChange={e => change({ ...filters, ring: e.target.value })}>
            <option value="">All rings</option>
            {spec.rings.map(id => <option key={id}>{id}</option>)}
          </select>}</Field>
          <Field label="Operating system">{c => <select {...c} className={selectClass} value={os} onChange={e => change({ ...filters, os: e.target.value })}>
            <option value="">All systems</option>
            {FLEET_OSES.map(id => <option key={id} value={id}>{osLabel(id)}</option>)}
          </select>}</Field>
          <Field label="Next step">{c => <select {...c} className={selectClass} value={step} onChange={e => change({ ...filters, step: e.target.value })}>
            <option value="">All steps</option>
            {Object.entries(STEPS).map(([key, [label]]) => {
              const n = counts.get(key as Step)
              return n || key === step ? <option key={key} value={key}>{label} ({n ?? 0})</option> : null
            })}
          </select>}</Field>
        </div>}
        {rows.length > 0 && <div className="flex flex-wrap items-center gap-3">
          <span role="status" className="text-xs text-muted">{end > 1 ? `${start + 1}–${Math.min(start + PAGE_SIZE, matching.length)} of ` : ''}{matching.length} matching {matching.length === 1 ? 'device' : 'devices'}{report.truncated && ' in this partial report'}</span>
          {filtered && <Button variant="link" onClick={() => change(initial)}>Clear filters</Button>}
        </div>}
        {!matching.length ? <EmptyState>{empty}</EmptyState>
          : <Table compact caption={`Devices of rollout ${report.rollout_id}`}>
            <thead><tr><Th>Device</Th><Th>State</Th><Th>Next step</Th>
              {!attention && EVIDENCE_KINDS.map(k => <Th key={k} className="hidden lg:table-cell">{KIND_LABEL[k]}</Th>)}
              <Th className="hidden sm:table-cell">Last seen</Th></tr></thead>
            <tbody>{matching.slice(start, start + PAGE_SIZE).map(d => {
              const expanded = open === d.device_id
              const action = stepFor(report, spec, d)
              return <Fragment key={d.device_id}>
                <tr>
                  <Td><Button variant="link" aria-expanded={expanded} aria-label={`${expanded ? 'Hide' : 'Show'} evidence of ${d.device_id}`} onClick={() => setOpen(expanded ? undefined : d.device_id)}>
                    <ShortId value={d.device_id} head={8} tail={4} /></Button>
                    <div className="text-xs text-muted"><ShortId value={d.ring} head={8} tail={4} /> · {osLabel(d.os)}</div>
                  </Td>
                  <Td><StatusBadge domain="fleet" status={d.state} />{d.reason && <div className="hidden sm:block" title={reasonText(d.reason)}><Code nowrap>{d.reason}</Code></div>}</Td>
                  <Td>{STEPS[action][0]}</Td>
                  {!attention && EVIDENCE_KINDS.map(k => {
                    const statuses = evidenceOf(d, k)
                    return <Td key={k} className="hidden lg:table-cell">{statuses.length ? statuses.map((s, i) => <KindBadge key={i} status={s} />) : <KindBadge status={undefined} />}</Td>
                  })}
                  <Td className="hidden sm:table-cell"><Time value={d.last_seen_at} /></Td>
                </tr>
                {expanded && <tr><Td colSpan={attention ? 4 : 4 + EVIDENCE_KINDS.length} className="max-w-0">
                  <NextStep step={action} device={d} spec={spec} report={report} />
                </Td></tr>}
              </Fragment>
            })}</tbody>
          </Table>}
        <Pager page={current} hasPrevious={current > 1} hasNext={current < end} onPrevious={() => move(current - 1)} onNext={() => move(current + 1)} />
      </div>
    </Tabs>
  </Section>
}
