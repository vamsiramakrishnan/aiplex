import { parseSimulation, type SimulationRequest } from '@aiplex/sdk'
import { encodeResourceId, stringifyJSON } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'

export async function simulateAccessPoint(id: string, request: SimulationRequest) {
  const raw = await authenticatedRequest<unknown>(`/api/v1/access-points/${encodeResourceId(id)}/simulate`, {
    method: 'POST',
    body: stringifyJSON(request),
  })
  return parseSimulation(raw, id, request.model)
}
