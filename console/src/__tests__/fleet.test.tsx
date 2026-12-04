import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { FleetDevices, FleetRings, FleetRollouts } from '../pages/Fleet'
import { accessFrom } from '../hooks/useAccess'
import * as api from '../api/fleet'
import StatusBadge, { statusPresentation, statusTone } from '../components/StatusBadge'
import * as client from '../api/client'

vi.mock('../api/client', async (orig) => ({ ...(await orig<typeof import('../api/client')>()), authenticatedRequest: vi.fn() }))
vi.mock('../hooks/useAuth', () => ({ useAuth: () => ({ user: null }), useOptionalAuth: () => null }))
let access = accessFrom(['admin'])
vi.mock('../hooks/useAccess', async (orig) => ({ ...(await orig<typeof import('../hooks/useAccess')>()), useAccess: () => access }))
vi.mock('../api/fleet', async (orig) => {
  const real = await orig<typeof import('../api/fleet')>()
  return {
    ...real, listRings: vi.fn(), getRing: vi.fn(), putRing: vi.fn(), deleteRing: vi.fn(),
    listRollouts: vi.fn(), getRollout: vi.fn(), putRollout: vi.fn(), deleteRollout: vi.fn(), rolloutStatus: vi.fn(), decide: vi.fn(),
    listDevices: vi.fn(), getDevice: vi.fn(), enrollDevice: vi.fn(), updateDevice: vi.fn(), deleteDevice: vi.fn(),
  }
})

const err = (status: number, code: string, message: string, details?: unknown) => Object.assign(new Error(message), { status, code, details })
const counts = (o: Partial<api.Counts> = {}): api.Counts => ({ devices: 4, verified: 3, pending: 1, conflict: 0, failed: 0, stale: 0, offline: 0, unknown: 0, files_reported: 4, ...o })
const gate: api.Gate = { min_verified_percent: 100, min_verified_devices: 1, max_failed_devices: 0 }
const rollout = (over: Partial<api.Rollout> = {}, revision: number | undefined = 4): api.FleetRecord<api.Rollout> => ({
  id: 'claude-2026-12', revision,
  spec: {
    id: 'claude-2026-12', access_point: 'eng', bundles: [{ os: 'macos', digest: 'a'.repeat(64), previous_digest: 'b'.repeat(64) }, { os: 'linux', digest: 'c'.repeat(64), previous_digest: 'd'.repeat(64) }],
    rings: ['canary', 'early', 'broad'], required_evidence: ['files', 'sign_in', 'inference'], freshness: { stale_after_seconds: 86400, offline_after_seconds: 259200 },
    status: { state: 'active', stage: 1, decisions: [] }, ...over,
  },
})
const ev = (over: Partial<api.EvidenceStatus> & { kind: api.EvidenceKind }): api.EvidenceStatus => ({ required: true, state: 'verified', ...over })
const device = (over: Partial<api.DeviceReport> = {}): api.DeviceReport => ({
  device_id: 'dev-aaaa', ring: 'canary', os: 'macos', targeted: true, expected_digest: 'a'.repeat(64), state: 'pending', reason: 'DIGEST_PENDING',
  last_seen_at: '2026-12-03T10:00:00Z',
  evidence: [
    ev({ kind: 'files', state: 'reported', outcome: 'converged', verification: 'reporter', observed_at: '2026-12-03T10:00:00Z', digest: 'a'.repeat(64) }),
    ev({ kind: 'sign_in', state: 'verified', outcome: 'signed_in', verification: 'aiplex', observed_at: '2026-12-03T10:01:00Z' }),
    ev({ kind: 'inference', state: 'failed', outcome: 'unverified', reason: 'WRONG_ACCESS_POINT', verification: 'aiplex', request_id: 'req-123', harness: 'claude-code' }),
    ev({ kind: 'network', required: false, state: 'reported', outcome: 'blocked', verification: 'reporter', provider: 'openai' }),
  ], ...over,
})
const report = (over: Partial<api.RolloutReport> = {}): api.RolloutReport => ({
  rollout_id: 'claude-2026-12', revision: 4, state: 'active', stage: 1, access_point: 'eng', generated_at: '2026-12-03T10:05:00Z',
  rings: [
    { ring: 'canary', targeted: true, gate, gate_met: true, counts: counts() },
    { ring: 'early', targeted: true, gate, gate_met: false, counts: counts({ devices: 10, verified: 5, pending: 5, files_reported: 9 }) },
    { ring: 'broad', targeted: false, counts: counts({ devices: 7, verified: 0, pending: 0, unknown: 7, files_reported: 0 }) },
  ],
  devices: [device(), device({ device_id: 'dev-bbbb', last_seen_at: undefined, state: 'unknown', reason: 'NO_DEVICE_RECEIPT', evidence: [] })], truncated: false, ...over,
})
const decision = (action: string, to_state: string): api.Decision => ({ action, to_state, from_stage: 1, to_stage: 2, from_revision: 4, principal_id: 'p', at: '2026-12-03T10:10:00Z', reason: 'ok' })

function show(ui = <FleetRollouts />) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(<QueryClientProvider client={client}><MemoryRouter>{ui}</MemoryRouter></QueryClientProvider>)
}
async function openRollout(loaded = true) {
  show()
  fireEvent.click(await screen.findByRole('button', { name: /Show details of claude-2026-12/ }))
  await screen.findByText('Ring progress')
  if (loaded) await screen.findByRole('table', { name: /Ring progress/ })
}
beforeEach(() => {
  access = accessFrom(['admin'])
  vi.resetAllMocks()
  vi.mocked(api.listRollouts).mockResolvedValue([rollout()])
  vi.mocked(api.rolloutStatus).mockResolvedValue(report())
  vi.mocked(api.listRings).mockResolvedValue([{ id: 'canary', revision: 1, spec: { id: 'canary', gate } }, { id: 'early', revision: 2, spec: { id: 'early', display_name: 'Early adopters', gate: { min_verified_percent: 90, min_verified_devices: 3, max_failed_devices: 2 } } }])
  vi.mocked(api.listDevices).mockResolvedValue([])
})

describe('Fleet rollouts', () => {
  it('lists rollouts with state, stage, access point, bundles and revision', async () => {
    vi.mocked(api.listRollouts).mockResolvedValue([rollout(), { ...rollout({ status: { state: 'rolling_back', stage: 0, decisions: [] } }), id: 'y', revision: undefined }, { ...rollout(), id: 'z', revision: 1, spec: { ...rollout().spec, id: 'z', status: undefined } }])
    show()
    const first = (await screen.findByRole('button', { name: /Show details of claude-2026-12/ })).closest('tr')!
    expect(within(first).getByText('active')).toHaveAttribute('data-status-domain', 'fleet')
    for (const t of ['early · 2 of 3', 'eng', 'macOS, Linux', '4']) expect(within(first).getByText(t)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Show details of claude-2026-12/ })).toHaveAttribute('aria-expanded', 'false')
    // The rollout with no revision, and the one with no status, read unknown rather than 0 or blank.
    expect(within(screen.getByRole('button', { name: /Show details of y/ }).closest('tr')!).getByText('unknown', { selector: 'td' })).toBeInTheDocument()
    expect(within(screen.getByRole('button', { name: /Show details of z/ }).closest('tr')!).getByText('unknown', { selector: '[data-status-domain="fleet"]' })).toBeInTheDocument()
    expect(screen.getByText('rolling back')).toBeInTheDocument()
    expect(screen.getByText('Fleet')).toBeInTheDocument()
  })

  it('shows the expanded status counts per ring, with "–" for an unknown gate', async () => {
    await openRollout()
    const early = screen.getByRole('table', { name: /Ring progress/ })
    const row = within(early).getByText('early').closest('tr')!
    expect(within(row).getByText('not met')).toBeInTheDocument()
    expect(within(row).getByText('10')).toBeInTheDocument()
    expect(within(row).getByText('9')).toBeInTheDocument()
    const broad = within(early).getByText('broad').closest('tr')!
    expect(within(broad).getByText('–')).toBeInTheDocument()
  })

  it('says counts are unknown when the status did not load, never 0', async () => {
    vi.mocked(api.rolloutStatus).mockRejectedValue(err(503, 'FLEET_UNAVAILABLE', 'store failed'))
    await openRollout(false)
    expect(await screen.findByText(/Could not load rollout status: store failed/)).toBeInTheDocument()
    expect(screen.getByText(/device counts are unknown/)).toBeInTheDocument()
    expect(screen.queryByRole('table', { name: /Ring progress/ })).not.toBeInTheDocument()
  })

  it('notes a truncated report and shows its notices', async () => {
    vi.mocked(api.rolloutStatus).mockResolvedValue(report({ truncated: true, notices: ['Rollback restores the previous approved endpoint policy files.'] }))
    show()
    fireEvent.click(await screen.findByRole('button', { name: /Show details of/ }))
    expect(await screen.findByText('Only the first 2 devices are shown; counts cover those devices.')).toBeInTheDocument()
    expect(screen.getByText('Rollback restores the previous approved endpoint policy files.')).toBeInTheDocument()
  })

  it('disables decisions for an operator with the admin reason', async () => {
    access = accessFrom(['deployer'])
    await openRollout()
    for (const name of ['Promote', 'Pause', 'Resume', 'Roll back', 'Complete']) {
      const b = screen.getByRole('button', { name })
      expect(b).toBeDisabled()
      expect(b).toHaveAttribute('title', 'You need the admin role for this.')
    }
    expect(screen.getByRole('button', { name: 'Add rollout' })).toBeDisabled()
  })

  it('enables only the actions the state allows, and says why for the rest', async () => {
    await openRollout()
    expect(screen.getByRole('button', { name: 'Promote' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Pause' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Roll back' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Resume' })).toHaveAttribute('title', 'Only a paused rollout can be resumed.')
    expect(screen.getByRole('button', { name: 'Complete' })).toHaveAttribute('title', 'Complete needs the rollout on its last ring. Promote it first.')
  })

  it('promotes with the current revision and the reason, then reports the result', async () => {
    const next = rollout({ status: { state: 'active', stage: 2, decisions: [] } }, 5)
    vi.mocked(api.decide).mockResolvedValue({ decision: decision('promote', 'active'), revision: 5, rollout: next.spec, notices: ['Devices in broad now receive the bundle.'] })
    await openRollout()
    fireEvent.click(screen.getByRole('button', { name: 'Promote' }))
    expect(screen.getByRole('button', { name: 'Confirm promote' })).toBeDisabled()
    fireEvent.change(screen.getByLabelText('Reason'), { target: { value: 'canary healthy' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm promote' }))
    await waitFor(() => expect(api.decide).toHaveBeenCalledWith('claude-2026-12', 4, { action: 'promote', reason: 'canary healthy' }))
    expect(await screen.findByText('Promoted to broad. Revision 5.')).toBeInTheDocument()
    expect(screen.getByText('Devices in broad now receive the bundle.')).toBeInTheDocument()
  })

  it('offers the override after FLEET_GATE_UNMET and sends override_gate on the second call', async () => {
    const unmet = report().rings
    vi.mocked(api.decide).mockRejectedValueOnce(err(409, 'FLEET_GATE_UNMET', 'gate not met', { gate: { met: false, rings: unmet } }))
    vi.mocked(api.decide).mockResolvedValueOnce({ decision: decision('promote', 'active'), revision: 5, rollout: rollout().spec })
    await openRollout()
    fireEvent.click(screen.getByRole('button', { name: 'Promote' }))
    fireEvent.change(screen.getByLabelText('Reason'), { target: { value: 'urgent' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm promote' }))
    const alert = await screen.findByText(/The gate is not met/)
    expect(alert.closest('[role="alert"]')).toHaveTextContent('Ring early does not meet its gate: 5 of 10 devices verified')
    expect(screen.getByText(/The override and these counts are recorded with the decision/)).toBeInTheDocument()
    const box = screen.getByRole('checkbox', { name: /Override the gate/ })
    expect(screen.getByRole('button', { name: 'Confirm promote' })).toBeDisabled()
    fireEvent.click(box)
    fireEvent.click(screen.getByRole('button', { name: 'Confirm promote' }))
    await waitFor(() => expect(api.decide).toHaveBeenLastCalledWith('claude-2026-12', 4, { action: 'promote', reason: 'urgent', override_gate: true }))
    expect(vi.mocked(api.decide).mock.calls[0][2]).not.toHaveProperty('override_gate')
  })

  async function refuseGate(action = 'Promote') {
    vi.mocked(api.decide).mockRejectedValueOnce(err(409, 'FLEET_GATE_UNMET', 'gate not met', { gate: { met: false, rings: report().rings } }))
    await openRollout()
    fireEvent.click(screen.getByRole('button', { name: action }))
    fireEvent.change(screen.getByLabelText('Reason'), { target: { value: 'urgent' } })
    fireEvent.click(screen.getByRole('button', { name: `Confirm ${action.toLowerCase()}` }))
    await screen.findByRole('checkbox', { name: /Override the gate/ })
  }

  it('does not send override_gate after the reason is edited, even if the override was ticked', async () => {
    await refuseGate()
    vi.mocked(api.decide).mockResolvedValueOnce({ decision: decision('promote', 'active'), revision: 5, rollout: rollout().spec })
    fireEvent.click(screen.getByRole('checkbox', { name: /Override the gate/ }))
    fireEvent.change(screen.getByLabelText('Reason'), { target: { value: 'urgent now' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm promote' }))
    await waitFor(() => expect(api.decide).toHaveBeenCalledTimes(2))
    expect(vi.mocked(api.decide).mock.calls[1][2]).toEqual({ action: 'promote', reason: 'urgent now' })
  })

  it('does not send override_gate when a 503 follows a ticked override and the decision is retried', async () => {
    await refuseGate()
    vi.mocked(api.decide).mockRejectedValueOnce(err(503, 'UNAVAILABLE', 'try later'))
    vi.mocked(api.decide).mockResolvedValueOnce({ decision: decision('promote', 'active'), revision: 5, rollout: rollout().spec })
    fireEvent.click(screen.getByRole('checkbox', { name: /Override the gate/ }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm promote' }))
    await screen.findByText(/Could not decide/)
    expect(vi.mocked(api.decide).mock.calls[1][2]).toHaveProperty('override_gate', true)
    fireEvent.click(screen.getByRole('button', { name: 'Confirm promote' }))
    await waitFor(() => expect(api.decide).toHaveBeenCalledTimes(3))
    expect(vi.mocked(api.decide).mock.calls[2][2]).toEqual({ action: 'promote', reason: 'urgent' })
  })

  it('explains an unmet gate on a rolling back rollout by files reported, not verified percent', async () => {
    vi.mocked(api.listRollouts).mockResolvedValue([rollout({ status: { state: 'rolling_back', stage: 1, decisions: [] } })])
    const rings = [
      { ring: 'canary', targeted: true, gate, gate_met: true, counts: counts({ devices: 5, files_reported: 3 }) },
      { ring: 'early', targeted: true, gate, gate_met: true, counts: counts({ devices: 4, files_reported: 4 }) },
    ]
    vi.mocked(api.decide).mockRejectedValueOnce(err(409, 'FLEET_GATE_UNMET', 'gate not met', { gate: { met: false, rings } }))
    await openRollout()
    fireEvent.click(screen.getByRole('button', { name: 'Complete' }))
    fireEvent.change(screen.getByLabelText('Reason'), { target: { value: 'done' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm complete' }))
    const alert = (await screen.findByText(/The gate is not met/)).closest('[role="alert"]')!
    expect(alert).toHaveTextContent('Ring canary: 3 of 5 devices report the previous bundle')
    expect(alert).not.toHaveTextContent('Ring early')
    expect(alert).not.toHaveTextContent('verified')
  })

  it('gives a fallback line when an unmet gate names no ring', async () => {
    vi.mocked(api.listRollouts).mockResolvedValue([rollout({ status: { state: 'rolling_back', stage: 1, decisions: [] } })])
    vi.mocked(api.decide).mockRejectedValueOnce(err(409, 'FLEET_GATE_UNMET', 'gate not met', { gate: { met: false, rings: [{ ring: 'canary', targeted: false, counts: counts() }] } }))
    await openRollout()
    fireEvent.click(screen.getByRole('button', { name: 'Complete' }))
    fireEvent.change(screen.getByLabelText('Reason'), { target: { value: 'done' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm complete' }))
    const alert = (await screen.findByText(/FLEET_GATE_UNMET/)).closest('[role="alert"]')!
    expect(alert).toHaveTextContent('No targeted ring holds a device, so no device has reported the previous bundle.')
    expect(alert).toHaveTextContent('The gate is not met, for example because the report was truncated or a ring is missing from it.')
  })

  it('shows State unknown with disabled decisions for a rollout without status', async () => {
    vi.mocked(api.listRollouts).mockResolvedValue([rollout({ status: undefined })])
    await openRollout()
    expect(screen.getByText('State unknown')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Promote' })).toBeDisabled()
  })

  it('shows the full rollback notice in the confirmation', async () => {
    await openRollout()
    fireEvent.click(screen.getByRole('button', { name: 'Roll back' }))
    expect(screen.getByRole('alertdialog')).toHaveTextContent(api.ROLLBACK_NOTICE)
    expect(api.ROLLBACK_NOTICE).toMatch(/^Rollback restores the previous approved endpoint policy files/)
  })

  it('reports a revision conflict and reloads the latest version', async () => {
    vi.mocked(api.decide).mockRejectedValue(err(409, 'REVISION_CONFLICT', 'stale'))
    await openRollout()
    fireEvent.click(screen.getByRole('button', { name: 'Pause' }))
    fireEvent.change(screen.getByLabelText('Reason'), { target: { value: 'hold' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm pause' }))
    expect(await screen.findByText(/This record changed since this page read it/)).toBeInTheDocument()
    vi.mocked(api.listRollouts).mockClear()
    fireEvent.click(screen.getByRole('button', { name: 'Reload latest version' }))
    await waitFor(() => expect(api.listRollouts).toHaveBeenCalled())
    expect(screen.queryByText(/This record changed since/)).not.toBeInTheDocument()
  })

  it('keeps a FLEET_ROLLOUT_ACTIVE delete refusal in the confirmation', async () => {
    vi.mocked(api.deleteRollout).mockRejectedValue(err(409, 'FLEET_ROLLOUT_ACTIVE', 'rollout is not completed'))
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete claude-2026-12' }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    await waitFor(() => expect(api.deleteRollout).toHaveBeenCalledWith('claude-2026-12', 4))
    expect(await screen.findByRole('alertdialog')).toHaveTextContent('FLEET_ROLLOUT_ACTIVE')
  })

  it('shows evidence badges with reasons, and who established each kind', async () => {
    await openRollout()
    const table = screen.getByRole('table', { name: /Devices of rollout/ })
    const row = within(table).getByRole('button', { name: /Show evidence of dev-aaaa/ }).closest('tr')!
    expect(within(row).getByText('reason WRONG_ACCESS_POINT')).toBeInTheDocument()
    expect(within(row).getAllByText('reported').length).toBe(2)
    expect(within(row).getByText('failed')).toHaveAttribute('data-status-outcome', 'failure')
    fireEvent.click(within(row).getByRole('button', { name: /Show evidence of dev-aaaa/ }))
    const evidence = await screen.findByRole('table', { name: 'Evidence from device dev-aaaa' })
    expect(within(evidence).getAllByText('Checked by AIPlex').length).toBe(2)
    expect(within(evidence).getAllByText('Reported by the device').length).toBe(2)
    expect(within(evidence).getByText('req-123')).toBeInTheDocument()
    expect(within(evidence).getAllByText('a'.repeat(64)).length).toBeGreaterThan(0)
    // A content policy kind the device never reported is unknown, not passed.
    const cp = within(evidence).getByText('Content policy').closest('tr')!
    expect(within(cp).getByText('unknown', { selector: '[data-status-domain="fleet"]' })).toBeInTheDocument()
    // The reported request ID opens the request explainer already looked up.
    vi.mocked(client.authenticatedRequest).mockResolvedValue({ request_id: 'req-123', truncated: false, exchanges: [] })
    fireEvent.click(within(evidence).getByRole('button', { name: 'Explain request req-123' }))
    expect(screen.getByText('Explain a request', { selector: 'h2' })).toBeInTheDocument()
    expect(screen.getByLabelText('Request ID')).toHaveValue('req-123')
    await waitFor(() => expect(client.authenticatedRequest).toHaveBeenCalledWith('/api/v1/usage/requests/req-123/explanation', expect.anything()))
  })

  it('shows an absent last seen as unknown', async () => {
    await openRollout()
    const row = screen.getByRole('button', { name: /Show evidence of dev-bbbb/ }).closest('tr')!
    expect(within(row).getAllByText('unknown').length).toBeGreaterThan(1)
    expect(within(row).getByText('unknown', { selector: 'span:not([data-status-domain])' })).toBeInTheDocument()
  })

  it('shows a field error beside its field on the add rollout form and sends hours as seconds', async () => {
    vi.mocked(api.putRollout).mockRejectedValueOnce(err(400, 'INVALID_SPEC', 'access point is required', { field: 'access_point' }))
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Add rollout' }))
    fireEvent.change(screen.getByLabelText('Rollout ID'), { target: { value: 'r1' } })
    fireEvent.change(screen.getByLabelText('Access point'), { target: { value: 'eng' } })
    fireEvent.change(screen.getByLabelText('Bundle 1 digest'), { target: { value: 'f'.repeat(64) } })
    fireEvent.change(screen.getByLabelText('Rings'), { target: { value: 'canary, early' } })
    fireEvent.change(screen.getByLabelText('Stale after, hours'), { target: { value: '12' } })
    expect(screen.getByRole('checkbox', { name: /Files/ })).toBeDisabled()
    expect(screen.getByRole('checkbox', { name: /Files/ })).toBeChecked()
    fireEvent.click(screen.getByRole('checkbox', { name: 'Sign-in' }))
    fireEvent.click(screen.getByRole('button', { name: 'Create rollout' }))
    const msgEl = await screen.findByText('access point is required')
    expect(screen.getByLabelText('Access point')).toHaveAccessibleDescription(/access point is required/)
    expect(msgEl.id).toBeTruthy()
    expect(api.putRollout).toHaveBeenCalledWith({
      id: 'r1', access_point: 'eng', bundles: [{ os: 'macos', digest: 'f'.repeat(64) }], rings: ['canary', 'early'], required_evidence: ['files', 'sign_in'],
      freshness: { stale_after_seconds: 43200, offline_after_seconds: 259200 },
    }, 0)
  })
})

describe('Fleet rings', () => {
  it('lists rings with their gate text and revision', async () => {
    show(<FleetRings />)
    expect(await screen.findByText('100% verified, at least 1, at most 0 failed')).toBeInTheDocument()
    expect(screen.getByText('90% verified, at least 3, at most 2 failed')).toBeInTheDocument()
    expect(screen.getByText('Early adopters')).toBeInTheDocument()
  })

  it('shows a field error beside the gate field when a ring is refused', async () => {
    vi.mocked(api.putRing).mockRejectedValue(err(400, 'INVALID_SPEC', 'must be 1 to 100', { field: 'gate.min_verified_percent' }))
    show(<FleetRings />)
    fireEvent.click(await screen.findByRole('button', { name: 'Add ring' }))
    fireEvent.change(screen.getByLabelText('Ring ID'), { target: { value: 'broad' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create ring' }))
    expect(await screen.findByText('must be 1 to 100')).toBeInTheDocument()
    expect(screen.getByLabelText('Verified percent')).toHaveAccessibleDescription(/must be 1 to 100/)
    expect(api.putRing).toHaveBeenCalledWith({ id: 'broad', gate }, 0)
  })

  it('edits a ring with its revision and keeps FLEET_RING_IN_USE in the confirmation', async () => {
    vi.mocked(api.putRing).mockResolvedValue({ id: 'canary', revision: 2, spec: { id: 'canary', gate } })
    vi.mocked(api.deleteRing).mockRejectedValue(err(409, 'FLEET_RING_IN_USE', 'a rollout lists this ring'))
    show(<FleetRings />)
    fireEvent.click(await screen.findByRole('button', { name: 'Edit canary' }))
    fireEvent.change(screen.getByLabelText('Display name, optional'), { target: { value: 'Canary' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(api.putRing).toHaveBeenCalledWith({ id: 'canary', display_name: 'Canary', gate }, 1))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete canary' }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    expect(await screen.findByRole('alertdialog')).toHaveTextContent('FLEET_RING_IN_USE')
  })
})

describe('Fleet devices', () => {
  const rec: api.FleetRecord<api.Device> = { id: 'dev-aaaa', revision: 7, spec: { id: 'dev-aaaa', principal_id: 'principal-' + '1'.repeat(64), ring: 'canary', os: 'macos', enrolled_at: '2026-12-01T09:00:00Z', enrolled_by: 'admin' } }
  beforeEach(() => { vi.mocked(api.listDevices).mockResolvedValue([rec]) })

  it('lists devices and opens the evidence with the rollout ID', async () => {
    vi.mocked(api.getDevice).mockResolvedValue({ device: rec, rollout_id: 'claude-2026-12', report: device() })
    show(<FleetDevices />)
    fireEvent.click(await screen.findByRole('button', { name: /Show details of dev-aaaa/ }))
    expect(await screen.findByText('claude-2026-12')).toBeInTheDocument()
    expect(await screen.findByRole('table', { name: 'Evidence from device dev-aaaa' })).toBeInTheDocument()
    expect(screen.getByText('7')).toBeInTheDocument()
  })

  it('says a device is not in a rollout', async () => {
    vi.mocked(api.getDevice).mockResolvedValue({ device: rec, report: device({ expected_digest: undefined, evidence: [] }) })
    show(<FleetDevices />)
    fireEvent.click(await screen.findByRole('button', { name: /Show details of dev-aaaa/ }))
    expect(await screen.findByText(/Not in a rollout/)).toBeInTheDocument()
  })

  it('enrolls a device and shows a field error beside its field', async () => {
    vi.mocked(api.enrollDevice).mockRejectedValue(err(400, 'INVALID_SPEC', 'principal must start with principal-', { field: 'principal_id' }))
    show(<FleetDevices />)
    fireEvent.click(await screen.findByRole('button', { name: 'Enroll device' }))
    fireEvent.change(screen.getByLabelText('Principal ID'), { target: { value: 'bad' } })
    await waitFor(() => expect((screen.getByLabelText('Ring') as HTMLSelectElement).options.length).toBeGreaterThan(1))
    fireEvent.change(screen.getByLabelText('Ring'), { target: { value: 'canary' } })
    fireEvent.click(screen.getAllByRole('button', { name: 'Enroll device' }).at(-1)!)
    expect(await screen.findByText('principal must start with principal-')).toBeInTheDocument()
    expect(screen.getByLabelText('Principal ID')).toHaveAccessibleDescription(/principal must start with/)
    expect(api.enrollDevice).toHaveBeenCalledWith({ principal_id: 'bad', ring: 'canary', os: 'macos' })
  })

  it('takes a typed ring when the rings did not load', async () => {
    vi.mocked(api.listRings).mockRejectedValue(err(503, 'FLEET_UNAVAILABLE', 'down'))
    show(<FleetDevices />)
    fireEvent.click(await screen.findByRole('button', { name: 'Enroll device' }))
    await waitFor(() => expect(screen.getByLabelText('Ring').tagName).toBe('INPUT'))
  })

  it('changes the ring with the revision', async () => {
    vi.mocked(api.updateDevice).mockResolvedValue({ ...rec, revision: 8 })
    show(<FleetDevices />)
    fireEvent.click(await screen.findByRole('button', { name: 'Change ring of dev-aaaa' }))
    await waitFor(() => expect((screen.getByLabelText('New ring for dev-aaaa') as HTMLSelectElement).options.length).toBeGreaterThan(1))
    fireEvent.change(screen.getByLabelText('New ring for dev-aaaa'), { target: { value: 'early' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save ring' }))
    await waitFor(() => expect(api.updateDevice).toHaveBeenCalledWith('dev-aaaa', 7, { ring: 'early', os: 'macos' }))
  })

  it('disables enrolling and deleting for an operator with the admin reason', async () => {
    access = accessFrom(['deployer'])
    show(<FleetDevices />)
    expect(await screen.findByRole('button', { name: 'Delete dev-aaaa' })).toHaveAttribute('title', 'You need the admin role for this.')
    expect(screen.getByRole('button', { name: 'Enroll device' })).toBeDisabled()
  })
})

describe('fleet status domain', () => {
  it('maps the fleet states to tones', () => {
    const tones: Record<string, string> = {
      verified: 'ok', reported: 'ok', active: 'ok', completed: 'ok', pending: 'warning', stale: 'warning', paused: 'warning', rolling_back: 'warning',
      conflict: 'denied', failed: 'denied', offline: 'unknown', unknown: 'unknown', rolled_back: 'unknown',
    }
    for (const [s, t] of Object.entries(tones)) expect(statusTone(s, 'fleet'), s).toBe(t)
  })
  it('renders an unlisted state as unknown, never ok, and words as sentence case', () => {
    expect(statusPresentation('quarantined', 'fleet').tone).toBe('unknown')
    expect(statusPresentation('constructor', 'fleet').tone).toBe('unknown')
    expect(statusTone('verified')).toBe('unknown')
    render(<><StatusBadge domain="fleet" status="rolling_back" /><StatusBadge domain="fleet" status="mystery" /></>)
    expect(screen.getByText('rolling back')).toHaveAttribute('data-status-phase', 'active')
    expect(screen.getByText('mystery').className).toContain('status-unknown')
  })
})
