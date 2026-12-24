import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import QuotaPlex from '../pages/QuotaPlex'
import * as api from '../api/quota'
vi.mock('../hooks/useAuth', () => ({ useAuth: () => ({ user: { sub: 'principal-a', actor_id: 'agent-a', scopes: ['aiplex:quota:*'] } }) }))
vi.mock('../api/quota', () => ({ quotaPolicy: vi.fn(), quotaInventory: vi.fn(), quotaAttempt: vi.fn(), quotaReconciliation: vi.fn(), quotaMutation: vi.fn(), validateQuotaPolicy: vi.fn(), quotaOperationKey: vi.fn(), safeQuotaJSON: (s: string) => JSON.parse(s) }))
const policy = { policy: { tenant_id: 'tenant', id: 'team', revision: 2, sharing: [{ id: 'lending-rule' }] }, reference: { digest: 'current' }, active: { digest: 'current' }, as_of: new Date().toISOString() }
const plan = { id: 'review', digest: 'exact-reviewed-digest', attempt_id: 'attempt', reason: 'native lookup', evidence_ref: 'native-receipt', independent_approval: true, expires_at: new Date(Date.now() + 600000).toISOString(), settlement: {} }
beforeEach(() => { vi.resetAllMocks(); sessionStorage.clear(); vi.mocked(api.quotaPolicy).mockResolvedValue(policy); vi.mocked(api.quotaInventory).mockResolvedValue({ kind: 'budgets', records: [], done: true, as_of: policy.as_of }); vi.mocked(api.quotaReconciliation).mockResolvedValue({ plan }); vi.mocked(api.quotaOperationKey).mockResolvedValue('stable-operation-id') })
it('loads actual sharing rules and retains the same loan ID after a lost response', async () => {
  vi.mocked(api.quotaMutation).mockRejectedValueOnce(new Error('Response lost')).mockResolvedValueOnce({ id: 'stable-operation-id' })
  render(<QuotaPlex />); await screen.findByText('team · revision 2')
  fireEvent.change(screen.getByLabelText('Lending rule'), { target: { value: 'lending-rule' } }); fireEvent.change(screen.getByLabelText('Amount in policy units'), { target: { value: '7' } }); fireEvent.change(screen.getByLabelText('Loan expiry'), { target: { value: '2026-11-10T12:00' } })
  fireEvent.click(screen.getByText('Grant policy-authorized loan')); await screen.findByText('Response lost'); fireEvent.click(screen.getByText('Grant policy-authorized loan'))
  await waitFor(() => expect(api.quotaMutation).toHaveBeenCalledTimes(2))
  expect(vi.mocked(api.quotaMutation).mock.calls[0]).toEqual(vi.mocked(api.quotaMutation).mock.calls[1])
})
it('requires the exact reviewed digest and inspects failed apply once without retry', async () => {
  vi.mocked(api.quotaMutation).mockRejectedValue(new Error('Connection lost'))
  render(<QuotaPlex />); await screen.findByText('team · revision 2'); fireEvent.change(screen.getByLabelText('Reconciliation plan ID'), { target: { value: 'review' } }); fireEvent.click(screen.getByText('Load saved plan')); await screen.findByText('A different authorized principal must approve this plan.')
  expect(screen.getByText('Apply reviewed reconciliation')).toBeDisabled(); fireEvent.change(screen.getByLabelText('Reviewed reconciliation digest'), { target: { value: plan.digest } }); fireEvent.click(screen.getByText('Apply reviewed reconciliation')); await screen.findByText('Connection lost')
  expect(screen.getByText('Apply reviewed reconciliation')).toBeDisabled(); expect(api.quotaMutation).toHaveBeenCalledTimes(1); expect(api.quotaReconciliation).toHaveBeenCalledTimes(2)
})
it('surfaces denied quota administration without inventing inventory', async () => {
  vi.mocked(api.quotaPolicy).mockRejectedValue(new Error('Quota read grant required')); render(<QuotaPlex />); expect(await screen.findByRole('alert')).toHaveTextContent('Quota read grant required')
  expect(screen.getAllByRole('alert').some((a) => /Could not load quota inventory/.test(a.textContent ?? ''))).toBe(true)
  expect(screen.queryByText('No records in this page.')).toBeNull(); expect(screen.queryByRole('table', { name: 'Quota records' })).toBeNull()
})
it('pages the inventory forward and back, and opens a record through its ID', async () => {
  const page = (ids: string[], done: boolean, next?: string) => ({ kind: 'budgets', records: ids.map(id => ({ id, value: { id } })), done, next_after_id: next, as_of: policy.as_of })
  vi.mocked(api.quotaInventory).mockImplementation(async (_kind: string, after: string) => after === '' ? page(['b-1'], false, 'b-1') : page(['b-2'], true))
  render(<QuotaPlex />)
  await screen.findByRole('button', { name: 'Show details of b-1' })
  expect(screen.getByRole('button', { name: 'Previous' })).toBeDisabled()
  fireEvent.click(screen.getByRole('button', { name: 'Next' }))
  await screen.findByRole('button', { name: 'Show details of b-2' })
  expect(api.quotaInventory).toHaveBeenLastCalledWith('budgets', 'b-1')
  expect(screen.getByText('Page 2')).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled()
  fireEvent.click(screen.getByRole('button', { name: 'Previous' }))
  await screen.findByRole('button', { name: 'Show details of b-1' })
  expect(screen.getByText('Page 1')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Show details of b-1' }))
  expect(await screen.findByText(/"id": "b-1"/)).toBeInTheDocument()
})
it('calls its reload action Reload', async () => {
  render(<QuotaPlex />); await screen.findByText('team · revision 2')
  fireEvent.click(screen.getByRole('button', { name: 'Reload' }))
  await waitFor(() => expect(api.quotaInventory).toHaveBeenCalledTimes(2))
})
it('shows the fields that tell budget records apart, and reads a missing one as unknown', async () => {
  vi.mocked(api.quotaInventory).mockResolvedValue({ kind: 'budgets', done: true, as_of: policy.as_of, records: [
    { id: 'key-1', kind: 'budget', value: { rule_id: 'budget:research', meter_id: 'requests', consumed: 0, limit: 50 } },
    { id: 'key-2', kind: 'budget', value: { rule_id: 'budget:bob', meter_id: 'requests' } },
  ] })
  render(<QuotaPlex />)
  await screen.findByRole('button', { name: 'Show details of key-1' })
  expect(screen.getAllByRole('columnheader').map(h => h.textContent)).toEqual(['Record', 'Rule', 'Meter', 'Consumed', 'Limit'])
  const [, first, second] = screen.getAllByRole('row')
  expect(first).toHaveTextContent('budget:research'); expect(first).toHaveTextContent('0'); expect(first).toHaveTextContent('50')
  expect(second.textContent).toContain('unknown'); expect(second.textContent).not.toMatch(/0/)
  fireEvent.click(screen.getByRole('button', { name: 'Show details of key-2' }))
  expect(await screen.findByText('Raw record')).toBeInTheDocument()
  expect(screen.getByText('Window start').nextElementSibling).toHaveTextContent('unknown')
  expect(screen.getByText('Held').nextElementSibling).toHaveTextContent('unknown')
})
it('shows attempt columns and treats a zero time as unknown', async () => {
  vi.mocked(api.quotaInventory).mockResolvedValue({ kind: 'attempts', done: true, as_of: policy.as_of, records: [
    { id: 'attempt-1', kind: 'attempt', value: { demand: { target: { resource_id: 'local-models', operation: 'compat.chat-completions' } }, decision: { state: 'settled' }, admitted_at: '0001-01-01T00:00:00Z' } },
  ] })
  render(<QuotaPlex />)
  await screen.findByRole('button', { name: 'Show details of attempt-1' })
  fireEvent.change(screen.getByLabelText('Inventory'), { target: { value: 'attempts' } })
  await waitFor(() => expect(api.quotaInventory).toHaveBeenLastCalledWith('attempts', ''))
  const row = (await screen.findAllByRole('row'))[1]
  expect(row).toHaveTextContent('local-models'); expect(row).toHaveTextContent('compat.chat-completions'); expect(row).toHaveTextContent('settled'); expect(row).toHaveTextContent('unknown')
})

it('lists the settlements that still wait, with the reason of the last failure', async () => {
  vi.mocked(api.quotaInventory).mockImplementation(async (kind: string) => ({ kind, done: true, as_of: policy.as_of, records: kind === 'terminal-pending' ? [
    { id: 'event-1', kind: 'terminal-pending', value: { event_id: 'event-1', digest: 'sha256:1', attempt_id: 'attempt-1', accepted_at: policy.as_of, last_error_code: 'price_unavailable' } },
    { id: 'event-2', kind: 'terminal-pending', value: { event_id: 'event-2', digest: 'sha256:2' } },
  ] : [] }))
  render(<QuotaPlex />)
  fireEvent.change(await screen.findByLabelText('Inventory'), { target: { value: 'terminal-pending' } })
  await screen.findByRole('button', { name: 'Show details of event-1' })
  const [, first, second] = screen.getAllByRole('row')
  expect(first).toHaveTextContent('attempt-1'); expect(first).toHaveTextContent('price_unavailable')
  expect(second.textContent).toContain('unknown') // a record of release 2.2
})

it('lists open attempts by state and age, and says when the list may be incomplete', async () => {
  vi.mocked(api.quotaInventory).mockResolvedValue({ kind: 'attempts', done: true, as_of: policy.as_of, records: [], unaudited: true })
  render(<QuotaPlex />)
  fireEvent.change(await screen.findByLabelText('Inventory'), { target: { value: 'attempts' } })
  expect(screen.queryByLabelText('Age')).toBeNull()
  fireEvent.change(screen.getByLabelText('State'), { target: { value: 'dispatching' } })
  await waitFor(() => expect(api.quotaInventory).toHaveBeenLastCalledWith('attempts', '', { state: 'dispatching', olderThan: '0s' }))
  fireEvent.change(screen.getByLabelText('Age'), { target: { value: '1h' } })
  await waitFor(() => expect(api.quotaInventory).toHaveBeenLastCalledWith('attempts', '', { state: 'dispatching', olderThan: '1h' }))
  expect(await screen.findByText(/first audit after an upgrade has not finished/)).toBeInTheDocument()
})

it('shows budget amounts in the units of their policy meter, and says when the meter is unknown', async () => {
  vi.mocked(api.quotaPolicy).mockResolvedValue({ ...policy, policy: { ...policy.policy, meters: { usd: { id: 'usd', unit: 'money', currency: 'USD', scale: 6 }, requests: { id: 'requests', unit: 'requests' } }, budgets: [{ id: 'budget:eng', meter_id: 'usd' }] } })
  vi.mocked(api.quotaInventory).mockResolvedValue({ kind: 'budgets', done: true, as_of: policy.as_of, records: [
    { id: 'key-usd', kind: 'budget', value: { rule_id: 'budget:eng', meter_id: 'usd', consumed: 88000, limit: 160000 } },
    { id: 'key-req', kind: 'budget', value: { rule_id: 'budget:bob', meter_id: 'requests', consumed: 1200, limit: 5000 } },
    { id: 'key-gone', kind: 'budget', value: { rule_id: 'budget:old', meter_id: 'retired', consumed: 7, limit: 9 } },
  ] })
  render(<QuotaPlex />)
  await screen.findByRole('button', { name: 'Show details of key-usd' })
  const [, usd, requests, gone] = screen.getAllByRole('row')
  expect(usd).toHaveTextContent('USD 0.088000'); expect(usd).toHaveTextContent('USD 0.160000'); expect(usd.textContent).not.toMatch(/\b88000\b/)
  expect(requests).toHaveTextContent('1,200'); expect(requests).toHaveTextContent('5,000')
  expect(gone).toHaveTextContent('7 unit unknown'); expect(gone).toHaveTextContent('9 unit unknown')
  expect(screen.getByRole('columnheader', { name: 'Limit' })).toHaveClass('text-right')
})

it('reads a loan amount in the meter of the budget rule it lends from', async () => {
  vi.mocked(api.quotaPolicy).mockResolvedValue({ ...policy, policy: { ...policy.policy, meters: { usd: { id: 'usd', unit: 'money', currency: 'USD', scale: 6 } }, budgets: [{ id: 'budget:eng', meter_id: 'usd' }] } })
  vi.mocked(api.quotaInventory).mockImplementation(async (kind: string) => ({ kind, done: true, as_of: policy.as_of, records: kind === 'loans' ? [
    { id: 'loan-1', kind: 'loan', value: { info: { request: { rule_id: 'budget:eng', amount: 2500000 }, outstanding: 500000, state: 'granted' } } },
  ] : [] }))
  render(<QuotaPlex />)
  fireEvent.change(await screen.findByLabelText('Inventory'), { target: { value: 'loans' } })
  await screen.findByRole('button', { name: 'Show details of loan-1' })
  const [, loan] = screen.getAllByRole('row')
  expect(loan).toHaveTextContent('USD 2.500000'); expect(loan).toHaveTextContent('USD 0.500000')
})
