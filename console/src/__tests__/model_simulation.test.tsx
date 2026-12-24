import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ModelSimulation from '../components/ModelSimulation'
import { authenticatedRequest } from '../api/client'

vi.mock('../api/client', async (original) => ({ ...(await original<typeof import('../api/client')>()), authenticatedRequest: vi.fn() }))
const request = vi.mocked(authenticatedRequest)
const model = () => screen.getByLabelText('Model to simulate')
const compare = () => fireEvent.click(screen.getByLabelText('Compare a draft policy'))
const run = () => fireEvent.click(screen.getByRole('button', { name: /^(Simulate request|Compare policies)$/ }))

function show(name = 'flash') {
  const client = new QueryClient()
  return render(
    <QueryClientProvider client={client}>
      <ModelSimulation id="team" revision={2} models={[{ name }, { name: 'sonnet' }]} />
    </QueryClientProvider>,
  )
}

function result(outcome: string, alias = 'flash') {
  const checked = outcome === 'eligible'
  return {
    access_point_id: 'team', model: alias, strategy: 'priority', outcome, notes: ['No quota was reserved.'],
    candidates: [{
      surface_ref: 'east', native_model: 'gemini', decision: outcome, operation: 'generateContent',
      explanation: checked ? 'Passed checks.' : 'Cannot dispatch.', breaker: 'closed', reason: checked ? 'priority' : 'policy_denied',
      budget_ids: checked ? ['main'] : [], budget_known: checked, price_known: checked,
      ...(checked && { price_amount: '1.05', price_currency: 'USD' }),
      ...(outcome === 'blocked' && { code: 'ACCESS_POLICY_DENIED', policy_id: 'preview-model-block', rule_id: 'block-model' }),
    }],
  }
}

beforeEach(() => request.mockReset())

describe('model simulation', () => {
  it('reads only on submit, compares both policies and clears results on edit', async () => {
    request.mockResolvedValueOnce(result('eligible')).mockResolvedValueOnce(result('blocked'))
    show()
    compare()
    const draft = screen.getByLabelText('Draft policy JSON')
    expect(request).not.toHaveBeenCalled()
    run()
    expect(await screen.findByText(/Current policy · eligible. With draft · blocked/)).toBeInTheDocument()
    expect(request).toHaveBeenCalledTimes(2)
    expect(request).toHaveBeenCalledWith('/api/v1/access-points/team/simulate', { method: 'POST', body: '{"model":"flash"}' })
    const submitted = JSON.parse(request.mock.calls[1][1]?.body as string)
    expect(submitted.candidate.scope).toEqual({ kind: 'access_point', id: 'team' })
    expect(submitted.candidate.rules[0].targets).toEqual({ models: ['flash'] })
    expect(screen.getByText('block-model')).toBeInTheDocument()
    expect(screen.getByText('ACCESS_POLICY_DENIED')).toBeInTheDocument()
    expect(screen.getByText(/Comparison price unknown · Budgets unknown/)).toBeInTheDocument()
    expect(screen.getByText(/Comparison price USD 1.05 · Budgets main/)).toBeInTheDocument()
    expect(screen.getByText(/--candidate draft.json --expect blocked --expect-rule preview-model-block\/block-model/)).toBeInTheDocument()
    fireEvent.change(draft, { target: { value: '{"id":"another"}' } })
    expect(screen.queryByText('block-model')).toBeNull()
    fireEvent.change(model(), { target: { value: 'sonnet' } })
    expect(draft).toHaveValue('{"id":"another"}')
  })

  it('preserves a custom draft and drops stale results when a new access point revision arrives', async () => {
    const client = new QueryClient()
    const view = (revision: number) => (
      <QueryClientProvider client={client}>
        <ModelSimulation id="team" revision={revision} models={[{ name: 'flash' }]} />
      </QueryClientProvider>
    )
    request.mockResolvedValueOnce(result('eligible')).mockResolvedValueOnce(result('blocked'))
    const { rerender } = render(view(1))
    compare()
    const draft = screen.getByLabelText<HTMLTextAreaElement>('Draft policy JSON')
    const custom = draft.value.replace('preview-model-block', 'my-policy')
    fireEvent.change(draft, { target: { value: custom } })
    run()
    expect(await screen.findByLabelText('Dry run result')).toBeInTheDocument()
    rerender(view(2))
    await waitFor(() => expect(screen.queryByLabelText('Dry run result')).toBeNull())
    expect(screen.getByLabelText('Draft policy JSON')).toHaveValue(custom)
  })

  it('never falls back to current policy on an invalid draft', () => {
    show()
    compare()
    const draft = screen.getByLabelText('Draft policy JSON')
    for (const value of ['[]', 'null', '{}{}', '{"id":"one","id":"two"}', '{"id":"unfinished']) {
      fireEvent.change(draft, { target: { value } })
      run()
      expect(screen.getByRole('alert')).toHaveTextContent('Enter one JSON policy')
    }
    expect(request).not.toHaveBeenCalled()
  })

  it('does not show a stale verdict after a late response or partial failure', async () => {
    let release!: (value: unknown) => void
    const first = new Promise(resolve => { release = resolve })
    request.mockReturnValueOnce(first).mockResolvedValueOnce(result('eligible', 'sonnet')).mockRejectedValueOnce(new Error('Policy unavailable'))
    show()
    run()
    await waitFor(() => expect(request).toHaveBeenCalledTimes(1))
    fireEvent.change(model(), { target: { value: 'sonnet' } })
    compare()
    run()
    expect(await screen.findByRole('alert')).toHaveTextContent('Policy unavailable')
    await act(async () => { release(result('eligible')); await first })
    expect(screen.queryByText('eligible')).toBeNull()
    expect(screen.getByLabelText<HTMLTextAreaElement>('Draft policy JSON').value).toContain('sonnet')
  })

  it('offers a repeatable check without claiming uncertain results can be dispatched', async () => {
    request.mockResolvedValueOnce(result('uncertain'))
    show()
    run()
    expect(await screen.findByText(/could not establish eligibility/)).toBeInTheDocument()
    expect(screen.getByText('aiplex access-points simulate team --model flash --expect uncertain')).toBeInTheDocument()
  })

  it('does not suggest a rule assertion when a denial has no candidates or the rules differ', async () => {
    const denied = result('blocked')
    const other = { ...denied.candidates[0], rule_id: 'other', surface_ref: 'west' }
    request.mockResolvedValueOnce({ ...denied, candidates: [] })
      .mockResolvedValueOnce({ ...denied, candidates: [...denied.candidates, other] })
    show()
    run()
    expect(await screen.findByText(/--expect blocked/)).not.toHaveTextContent('--expect-rule')
    run()
    expect(await screen.findByText('other')).toBeInTheDocument()
    expect(screen.getByText(/--expect blocked/)).not.toHaveTextContent('--expect-rule')
  })

  it('does not place arbitrary model names in a copyable command', async () => {
    request.mockResolvedValueOnce(result('eligible', 'odd model'))
    show('odd model')
    run()
    expect(await screen.findByText(/Current policy · eligible/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Copy simulation command' })).toBeNull()
  })
})
