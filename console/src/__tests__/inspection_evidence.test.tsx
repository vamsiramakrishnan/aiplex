import { fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import InspectionPlex from '../pages/InspectionPlex'
import { RequestExplanation } from '../components/RequestExplanation'
import * as api from '../api/client'

function show(view: React.ReactNode) {
  return render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}>{view}</QueryClientProvider>)
}
afterEach(() => vi.restoreAllMocks())
it('looks up a request on submit and preserves unknown and truncated evidence', async () => {
  const call = vi.spyOn(api,'authenticatedRequest').mockResolvedValue({request_id:'req-1',truncated:true,exchanges:[{record_id:'u1',request_id:'req-1',operation:'models.generate',dispatch:'responded',provider_status:503,usage_bound:'lower_bound',delivery:'unknown',quota_state:'unknown'}]})
  show(<RequestExplanation />)
  expect(call).not.toHaveBeenCalled()
  fireEvent.change(screen.getByLabelText('Request ID'),{target:{value:'req-1'}})
  fireEvent.click(screen.getByRole('button',{name:'Explain request'}))
  expect(await screen.findByText('responded (HTTP 503)')).toBeVisible()
  expect(screen.getByText('lower_bound')).toBeVisible()
  expect(screen.getByText(/Partial results/)).toBeVisible()
  expect(call.mock.calls[0][0]).toBe('/api/v1/usage/requests/req-1/explanation')
})
it('keeps access-point model policy separate from catalog coverage', async () => {
  const call = vi.spyOn(api,'authenticatedRequest').mockResolvedValueOnce({wires:[{wire:'gemini',request:'sanitizeUserPrompt',response:'sanitizeModelResponse',stream:'buffered'}]})
    .mockResolvedValueOnce({plane:'models',access_point:'ide',access_point_revision:4,surfaces:['east','west'],streaming:'deny',non_text:'deny',hooks:[]})
  show(<InspectionPlex />)
  expect(await screen.findByText('gemini')).toBeVisible()
  fireEvent.change(screen.getByLabelText('Route'), {target:{value:'model'}})
  fireEvent.change(screen.getByLabelText('Exposed model'),{target:{value:'chat'}})
  fireEvent.change(screen.getByLabelText('Access point ID'),{target:{value:'ide'}})
  fireEvent.click(screen.getByRole('button',{name:'Preview policy'}))
  expect(await screen.findByText(/No configured hook matches/)).toBeVisible()
  expect(screen.getByText(/east, west via ide/)).toBeVisible()
  expect(call.mock.calls[1][0]).toBe('/api/v1/inspection/preview?model=chat&access_point=ide')
})
