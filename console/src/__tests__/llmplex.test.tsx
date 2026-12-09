import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import LLMPlex from '../pages/LLMPlex'
import { ToastProvider } from '../components/Toast'
import { authenticatedRequest, deleteLLMRoute, getCatalog, listInstances, putLLMRoute } from '../api/client'
import { PROVIDER_IDS, PROVIDER_LABELS } from '../api/modelSurfaces'

vi.mock('../api/client', () => ({ authenticatedRequest: vi.fn(), getCatalog: vi.fn(), listInstances: vi.fn(), putLLMRoute: vi.fn(), deleteLLMRoute: vi.fn() }))
vi.mock('../components/ModelSurfacesPanel', () => ({ default: () => null }))
vi.mock('../components/OpenBatches', () => ({ default: () => null }))
vi.mock('../components/LedgerCosts', () => ({ default: () => null }))

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(<MemoryRouter><QueryClientProvider client={client}><ToastProvider><LLMPlex /></ToastProvider></QueryClientProvider></MemoryRouter>)
}

async function openNewRoute() {
  fireEvent.click(screen.getByRole('tab', { name: 'Routes' }))
  fireEvent.click(await screen.findByRole('button', { name: 'Add route' }))
  fireEvent.change(screen.getByLabelText('Model ID', { selector: 'input[placeholder^="e.g."]' }), { target: { value: 'my-model' } })
  fireEvent.click(screen.getByRole('button', { name: 'Add backend' }))
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(getCatalog).mockResolvedValue({ templates: [], total: 0, page: 0, page_size: 20 } as never)
  vi.mocked(listInstances).mockResolvedValue([{ id: 'llm-1', display_name: 'Chat model', template_id: 'tpl', status: 'running' }] as never)
  vi.mocked(authenticatedRequest).mockResolvedValue([])
  vi.mocked(putLLMRoute).mockResolvedValue({} as never)
})

describe('LLMPlex providers tab', () => {
  it('labels the instance list as instances and links each to its detail page', async () => {
    show()
    expect(await screen.findByRole('heading', { name: 'Deployed LLM instances' })).toBeInTheDocument()
    // The tab counts model templates, so it is named for them.
    expect(screen.getByRole('tab', { name: /^Models/ })).toBeInTheDocument()
    expect(screen.queryByRole('tab', { name: /^Providers/ })).not.toBeInTheDocument()
    expect(screen.queryByText('Active Model Routes')).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Chat model' })).toHaveAttribute('href', '/instances/llm-1')
  })
})

describe('LLMPlex route form placement', () => {
  it('opens inline under the routing rules: focus moves to the first field, Escape closes it, and focus returns to the opener', async () => {
    show()
    fireEvent.click(screen.getByRole('tab', { name: 'Routes' }))
    const opener = await screen.findByRole('button', { name: 'Add route' })
    opener.focus()
    fireEvent.click(opener)
    const form = await screen.findByRole('form', { name: 'Add route' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(form.closest('section, div')).not.toBe(document.body)
    await waitFor(() => expect(form).toContainElement(document.activeElement as HTMLElement))
    fireEvent.keyDown(document.activeElement as HTMLElement, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('form', { name: 'Add route' })).not.toBeInTheDocument())
    await waitFor(() => expect(opener).toHaveFocus())
  })

  it('asks before deleting a route, names it, and deletes nothing on Cancel', async () => {
    vi.mocked(authenticatedRequest).mockResolvedValue([{ model_id: 'gemini-x', revision: 3, backends: [] }])
    show()
    fireEvent.click(screen.getByRole('tab', { name: 'Routes' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete route gemini-x' }))
    const confirm = screen.getByRole('alertdialog')
    expect(confirm).toHaveTextContent('Delete the route for gemini-x?')
    expect(deleteLLMRoute).not.toHaveBeenCalled()
    fireEvent.click(within(confirm).getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(deleteLLMRoute).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Delete route gemini-x' }))
    vi.mocked(deleteLLMRoute).mockResolvedValue(undefined as never)
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    await waitFor(() => expect(deleteLLMRoute).toHaveBeenCalledWith('gemini-x', 3))
    expect(await screen.findByText('Route deleted.')).toBeInTheDocument()
  })
})

describe('LLMPlex route form', () => {
  it('offers exactly the shared provider list', async () => {
    show(); await openNewRoute()
    const options = Array.from((screen.getByLabelText('Provider') as HTMLSelectElement).options).map(o => o.value)
    expect(options).toEqual([...PROVIDER_IDS])
    expect(options).toEqual(expect.arrayContaining(['azure-openai', 'openai-compatible', 'gemini-developer']))
    expect(screen.getByRole('option', { name: PROVIDER_LABELS['azure-openai'] })).toBeInTheDocument()
  })

  it('collects fallbacks in an inline input and never calls window.prompt', async () => {
    const prompt = vi.spyOn(window, 'prompt').mockReturnValue('from-prompt')
    show(); await openNewRoute()
    fireEvent.change(screen.getByLabelText('Fallback model ID'), { target: { value: 'backup-model' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add fallback' }))
    expect(screen.getByText('backup-model')).toBeInTheDocument()
    expect(screen.getByLabelText('Fallback model ID')).toHaveValue('')
    fireEvent.change(screen.getByLabelText('Backend model ID'), { target: { value: 'upstream' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save route' }))
    await waitFor(() => expect(putLLMRoute).toHaveBeenCalled())
    expect(vi.mocked(putLLMRoute).mock.calls[0][1]).toMatchObject({ fallbacks: ['backup-model'] })
    expect(prompt).not.toHaveBeenCalled()
  })

  it('ignores an empty fallback', async () => {
    show(); await openNewRoute()
    fireEvent.click(screen.getByRole('button', { name: 'Add fallback' }))
    fireEvent.change(screen.getByLabelText('Backend model ID'), { target: { value: 'upstream' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save route' }))
    await waitFor(() => expect(putLLMRoute).toHaveBeenCalled())
    expect(vi.mocked(putLLMRoute).mock.calls[0][1].fallbacks).toBeUndefined()
  })

  it('refuses a budget of 0 with a message instead of silently dropping it', async () => {
    show(); await openNewRoute()
    fireEvent.change(screen.getByLabelText('Backend model ID'), { target: { value: 'upstream' } })
    fireEvent.change(screen.getByLabelText('Max daily cost (USD)'), { target: { value: '0' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save route' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Max daily cost must be greater than 0')
    expect(putLLMRoute).not.toHaveBeenCalled()
  })

  it('sends no budget when the cost is left empty', async () => {
    show(); await openNewRoute()
    fireEvent.change(screen.getByLabelText('Backend model ID'), { target: { value: 'upstream' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save route' }))
    await waitFor(() => expect(putLLMRoute).toHaveBeenCalledTimes(1))
    expect(vi.mocked(putLLMRoute).mock.calls[0][1].budget).toBeUndefined()
  })

  it('sends a positive budget', async () => {
    show(); await openNewRoute()
    fireEvent.change(screen.getByLabelText('Backend model ID'), { target: { value: 'upstream' } })
    fireEvent.change(screen.getByLabelText('Max daily cost (USD)'), { target: { value: '12.5' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save route' }))
    await waitFor(() => expect(putLLMRoute).toHaveBeenCalledTimes(1))
    expect(vi.mocked(putLLMRoute).mock.calls[0][1].budget).toEqual({ max_daily_cost_usd: 12.5, alert_threshold_pct: 80 })
  })
})

describe('LLMPlex routing rules and prices: unknown is never zero', () => {
  it('says "no daily threshold" for a budget without a daily cost, and labels thresholds as warning-only', async () => {
    vi.mocked(authenticatedRequest).mockResolvedValue([
      { model_id: 'no-budget', backends: [] },
      { model_id: 'monthly-only', backends: [], budget: { max_monthly_cost_usd: 300 } },
      { model_id: 'daily', backends: [], budget: { max_daily_cost_usd: 5, alert_threshold_pct: 80 } },
    ])
    show()
    fireEvent.click(screen.getByRole('tab', { name: 'Routes' }))
    await screen.findByText('no-budget')
    expect(screen.getAllByText(/Budget:/)).toHaveLength(2)
    expect(screen.getByText(/Budget: no daily threshold, \$300\/month — reporting threshold \(warning only\)/)).toBeInTheDocument()
    expect(screen.getByText(/Budget: \$5\/day \(alert at 80%\) — reporting threshold \(warning only\)/)).toBeInTheDocument()
    expect(screen.queryByText(/\$\/day/)).not.toBeInTheDocument()
  })

  it('shows unknown for a missing backend weight and 0% for a real zero', async () => {
    vi.mocked(authenticatedRequest).mockResolvedValue([
      { model_id: 'm', backends: [{ provider: 'openai', model_id: 'a', enabled: true }, { provider: 'anthropic', model_id: 'b', weight: 0, enabled: true }, { provider: 'bedrock', model_id: 'c', weight: 40, enabled: true }] },
    ])
    show()
    fireEvent.click(screen.getByRole('tab', { name: 'Routes' }))
    const rowOf = async (model: string) => (await screen.findByText(model)).closest('div.flex') as HTMLElement
    expect((await rowOf('a')).textContent).toMatch(/unknown$/)
    expect((await rowOf('b')).textContent).toMatch(/0%$/)
    expect((await rowOf('c')).textContent).toMatch(/40%$/)
  })

  it('shows unknown for a missing model price and $0 for a real zero', async () => {
    vi.mocked(getCatalog).mockResolvedValue({ templates: [
      { id: 'x', name: 'Missing price', provider: 'p', description: 'd', pricing: { output: 3 } },
      { id: 'y', name: 'Free', provider: 'p', description: 'd', pricing: { input: 0, output: 0 } },
    ], total: 2, page: 0, page_size: 20 } as never)
    show()
    expect((await screen.findByText('Missing price')).closest('div.bg-canvas')!.textContent).toContain('unknown/M input · $3/M output')
    expect((await screen.findByText('Free')).closest('div.bg-canvas')!.textContent).toContain('$0/M input · $0/M output')
  })
})
