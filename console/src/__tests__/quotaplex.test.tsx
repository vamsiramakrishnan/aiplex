import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import QuotaPlex from '../pages/QuotaPlex'
import * as api from '../api/quota'
vi.mock('../hooks/useAuth', () => ({ useAuth: () => ({ user: { sub: 'principal-a', actor_id: 'agent-a' } }) }))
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
